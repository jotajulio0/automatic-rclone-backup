package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jotajulio0/automatic-rclone-backup/internal/archive"
	"github.com/jotajulio0/automatic-rclone-backup/internal/config"
	"github.com/jotajulio0/automatic-rclone-backup/internal/lock"
	"github.com/jotajulio0/automatic-rclone-backup/internal/rclone"
	"github.com/jotajulio0/automatic-rclone-backup/internal/staging"
)

var (
	fixedNow    = time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	fixedHost   = "testhost"
	currentName = "backup-testhost-20261222-120000.tar.gz"
	testDest    = "fake:backups/notebook"
)

type copyCall struct {
	localPath string
	remoteDir string
	size      int64
	missing   bool
	entries   []string
}

type fakeRemote struct {
	remotes      []string
	remotesErr   error
	copyErr      error
	listFilesErr error
	deleteErr    map[string]error
	files        map[string]struct{}
	copies       []copyCall
	deleted      []string
}

func newFakeRemote(remotes []string, files ...string) *fakeRemote {
	f := &fakeRemote{
		remotes:   remotes,
		deleteErr: make(map[string]error),
		files:     make(map[string]struct{}, len(files)),
	}
	for _, name := range files {
		f.files[name] = struct{}{}
	}
	return f
}

func (f *fakeRemote) ListRemotes(context.Context) ([]string, error) {
	if f.remotesErr != nil {
		return nil, f.remotesErr
	}
	return f.remotes, nil
}

func (f *fakeRemote) Copy(_ context.Context, localPath, remoteDir string) error {
	call := copyCall{localPath: localPath, remoteDir: remoteDir}
	info, err := os.Stat(localPath)
	if err != nil {
		call.missing = true
	} else {
		call.size = info.Size()
		if entries, listErr := listArchiveEntries(localPath); listErr == nil {
			call.entries = entries
		}
	}
	f.copies = append(f.copies, call)
	if f.copyErr != nil {
		return f.copyErr
	}
	if call.missing {
		return err
	}
	f.files[filepath.Base(localPath)] = struct{}{}
	return nil
}

func (f *fakeRemote) ListFiles(context.Context, string) ([]string, error) {
	if f.listFilesErr != nil {
		return nil, f.listFilesErr
	}
	files := make([]string, 0, len(f.files))
	for name := range f.files {
		files = append(files, name)
	}
	sort.Strings(files)
	return files, nil
}

func (f *fakeRemote) DeleteFile(_ context.Context, remotePath string) error {
	if err := f.deleteErr[remotePath]; err != nil {
		return err
	}
	delete(f.files, filepath.Base(remotePath))
	f.deleted = append(f.deleted, remotePath)
	return nil
}

func listArchiveEntries(path string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(gz)
	var entries []string
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return entries, nil
		}
		if err != nil {
			return nil, err
		}
		entries = append(entries, hdr.Name)
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func setupSources(t *testing.T, root string) (home, docs, pics, base string) {
	t.Helper()
	home = filepath.Join(root, "home")
	docs = filepath.Join(home, "docs")
	pics = filepath.Join(home, "pics")
	base = filepath.Join(home, ".automatic-backup")
	writeFile(t, filepath.Join(docs, "a.txt"), "alpha")
	writeFile(t, filepath.Join(docs, "sub", "b.txt"), "beta")
	writeFile(t, filepath.Join(pics, "c.jpg"), "gamma")
	return home, docs, pics, base
}

func testOptions(base string, sources []string, remote Remote) Options {
	return Options{
		Config: config.Config{
			Destination: testDest,
			Keep:        2,
			Sources:     sources,
		},
		BaseDir:  base,
		Hostname: fixedHost,
		Symlinks: staging.SymlinkSkip,
		Rclone:   remote,
		Now:      func() time.Time { return fixedNow },
	}
}

func baseNames(t *testing.T, base string) []string {
	t.Helper()
	entries, err := os.ReadDir(base)
	if err != nil {
		t.Fatalf("read base dir: %v", err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	return names
}

func remoteFiles(f *fakeRemote) []string {
	files := make([]string, 0, len(f.files))
	for name := range f.files {
		files = append(files, name)
	}
	sort.Strings(files)
	return files
}

func containsAll(haystack []string, needles ...string) bool {
	set := make(map[string]struct{}, len(haystack))
	for _, item := range haystack {
		set[item] = struct{}{}
	}
	for _, needle := range needles {
		if _, ok := set[needle]; !ok {
			return false
		}
	}
	return true
}

func TestRunSuccess(t *testing.T) {
	root := t.TempDir()
	_, docs, pics, base := setupSources(t, root)
	old1 := "backup-testhost-20260101-000000.tar.gz"
	old2 := "backup-testhost-20260102-000000.tar.gz"
	old3 := "backup-testhost-20260103-000000.tar.gz"
	remote := newFakeRemote([]string{"fake"}, old1, old2, old3, "unrelated.tar.gz", "backup-otherhost-20250101-000000.tar.gz")

	var logs bytes.Buffer
	opts := testOptions(base, []string{docs, pics}, remote)
	opts.Log = slog.New(slog.NewTextHandler(&logs, nil))

	if err := Run(context.Background(), opts); err != nil {
		t.Fatalf("Run() error = %v", err)
	}

	if len(remote.copies) != 1 {
		t.Fatalf("copy calls = %d, want 1", len(remote.copies))
	}
	call := remote.copies[0]
	wantArchive := filepath.Join(base, currentName)
	if call.localPath != wantArchive {
		t.Errorf("uploaded path = %q, want %q", call.localPath, wantArchive)
	}
	if call.remoteDir != testDest {
		t.Errorf("upload destination = %q, want %q", call.remoteDir, testDest)
	}
	if call.missing || call.size == 0 {
		t.Errorf("archive missing or empty at upload time: %+v", call)
	}
	for _, want := range []string{"docs/", "docs/a.txt", "docs/sub/b.txt", "pics/", "pics/c.jpg"} {
		if !containsAll(call.entries, want) {
			t.Errorf("archive entries %v missing %q", call.entries, want)
		}
	}
	for _, entry := range call.entries {
		if strings.Contains(entry, ".automatic-backup") {
			t.Errorf("archive must not contain the work directory, found %q", entry)
		}
	}

	wantFiles := []string{
		currentName,
		old3,
		"unrelated.tar.gz",
		"backup-otherhost-20250101-000000.tar.gz",
	}
	gotFiles := remoteFiles(remote)
	if strings.Join(gotFiles, ",") != strings.Join(sortedCopy(wantFiles), ",") {
		t.Errorf("remote files = %v, want %v", gotFiles, wantFiles)
	}
	wantDeleted := []string{
		rclone.JoinRemote(testDest, old2),
		rclone.JoinRemote(testDest, old1),
	}
	if len(remote.deleted) != len(wantDeleted) {
		t.Fatalf("deleted = %v, want %v", remote.deleted, wantDeleted)
	}
	for i := range wantDeleted {
		if remote.deleted[i] != wantDeleted[i] {
			t.Errorf("deleted[%d] = %q, want %q", i, remote.deleted[i], wantDeleted[i])
		}
	}

	if names := baseNames(t, base); len(names) != 1 || names[0] != ".lock" {
		t.Errorf("work directory contents after success = %v, want only .lock", names)
	}
	if !strings.Contains(logs.String(), "backup complete") {
		t.Errorf("logs missing completion message: %s", logs.String())
	}
}

func TestRunKeepsOnlyRequestedNumber(t *testing.T) {
	root := t.TempDir()
	_, docs, _, base := setupSources(t, root)
	remote := newFakeRemote([]string{"fake"},
		"backup-testhost-20260101-000000.tar.gz",
		"backup-testhost-20260102-000000.tar.gz",
		"backup-testhost-20260103-000000.tar.gz",
		"backup-testhost-20260104-000000.tar.gz",
	)
	opts := testOptions(base, []string{docs}, remote)
	opts.Config.Keep = 3

	if err := Run(context.Background(), opts); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	want := []string{
		"backup-testhost-20260103-000000.tar.gz",
		"backup-testhost-20260104-000000.tar.gz",
		currentName,
	}
	if got := remoteFiles(remote); strings.Join(got, ",") != strings.Join(sortedCopy(want), ",") {
		t.Errorf("remote files = %v, want %v", got, want)
	}
}

func TestRunUploadFailureKeepsLocalArchive(t *testing.T) {
	root := t.TempDir()
	_, docs, _, base := setupSources(t, root)
	old1 := "backup-testhost-20260101-000000.tar.gz"
	old2 := "backup-testhost-20260102-000000.tar.gz"
	old3 := "backup-testhost-20260103-000000.tar.gz"
	remote := newFakeRemote([]string{"fake"}, old1, old2, old3)
	remote.copyErr = errors.New("network down")

	err := Run(context.Background(), testOptions(base, []string{docs}, remote))
	if err == nil || !strings.Contains(err.Error(), "upload archive") || !strings.Contains(err.Error(), "network down") {
		t.Fatalf("Run() error = %v, want upload failure", err)
	}
	if len(remote.deleted) != 0 {
		t.Errorf("retention should not run after upload failure, deleted = %v", remote.deleted)
	}
	if got := remoteFiles(remote); strings.Join(got, ",") != strings.Join(sortedCopy([]string{old1, old2, old3}), ",") {
		t.Errorf("remote files changed: %v", got)
	}

	wantBase := sortedCopy([]string{".lock", currentName})
	if got := baseNames(t, base); strings.Join(got, ",") != strings.Join(wantBase, ",") {
		t.Errorf("work directory contents = %v, want %v", got, wantBase)
	}
	archivePath := filepath.Join(base, currentName)
	entries, err := listArchiveEntries(archivePath)
	if err != nil {
		t.Fatalf("local archive should be kept after upload failure: %v", err)
	}
	if !containsAll(entries, "docs/a.txt") {
		t.Errorf("kept archive entries = %v, missing docs/a.txt", entries)
	}
}

func TestRunRetentionListFailureStillRemovesLocalArchive(t *testing.T) {
	root := t.TempDir()
	_, docs, _, base := setupSources(t, root)
	remote := newFakeRemote([]string{"fake"},
		"backup-testhost-20260101-000000.tar.gz",
		"backup-testhost-20260102-000000.tar.gz",
		"backup-testhost-20260103-000000.tar.gz",
	)
	remote.listFilesErr = errors.New("lsf failed")

	err := Run(context.Background(), testOptions(base, []string{docs}, remote))
	if err == nil || !strings.Contains(err.Error(), "list remote backups") || !strings.Contains(err.Error(), "lsf failed") {
		t.Fatalf("Run() error = %v, want retention list failure", err)
	}
	if len(remote.copies) != 1 {
		t.Errorf("copy calls = %d, want 1", len(remote.copies))
	}
	if got := baseNames(t, base); len(got) != 1 || got[0] != ".lock" {
		t.Errorf("work directory contents = %v, want only .lock", got)
	}
}

func TestRunRetentionDeleteFailure(t *testing.T) {
	root := t.TempDir()
	_, docs, _, base := setupSources(t, root)
	old1 := "backup-testhost-20260101-000000.tar.gz"
	old2 := "backup-testhost-20260102-000000.tar.gz"
	old3 := "backup-testhost-20260103-000000.tar.gz"
	remote := newFakeRemote([]string{"fake"}, old1, old2, old3)
	remote.deleteErr[rclone.JoinRemote(testDest, old1)] = errors.New("permission denied")

	err := Run(context.Background(), testOptions(base, []string{docs}, remote))
	if err == nil || !strings.Contains(err.Error(), "permission denied") || !strings.Contains(err.Error(), old1) {
		t.Fatalf("Run() error = %v, want delete failure for %s", err, old1)
	}
	// old2 is still deleted even though old1 failed.
	wantFiles := sortedCopy([]string{currentName, old3, old1})
	if got := remoteFiles(remote); strings.Join(got, ",") != strings.Join(wantFiles, ",") {
		t.Errorf("remote files = %v, want %v", got, wantFiles)
	}
	if got := baseNames(t, base); len(got) != 1 || got[0] != ".lock" {
		t.Errorf("work directory contents = %v, want only .lock", got)
	}
}

func TestRunDryRunDoesNotWriteAnything(t *testing.T) {
	root := t.TempDir()
	_, docs, pics, base := setupSources(t, root)
	old1 := "backup-testhost-20260101-000000.tar.gz"
	old2 := "backup-testhost-20260102-000000.tar.gz"
	old3 := "backup-testhost-20260103-000000.tar.gz"
	remote := newFakeRemote([]string{"fake"}, old1, old2, old3)

	var logs bytes.Buffer
	opts := testOptions(base, []string{docs, pics}, remote)
	opts.DryRun = true
	opts.Log = slog.New(slog.NewTextHandler(&logs, nil))

	if err := Run(context.Background(), opts); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if len(remote.copies) != 0 || len(remote.deleted) != 0 {
		t.Errorf("dry run touched remote: copies=%v deleted=%v", remote.copies, remote.deleted)
	}
	if _, err := os.Stat(base); !os.IsNotExist(err) {
		t.Errorf("dry run should not create the work directory, Stat err = %v", err)
	}
	if !strings.Contains(logs.String(), "dry run") || !strings.Contains(logs.String(), docs) || !strings.Contains(logs.String(), pics) {
		t.Errorf("dry run logs incomplete: %s", logs.String())
	}
	if got := remoteFiles(remote); len(got) != 3 {
		t.Errorf("remote files = %v, want unchanged", got)
	}
}

func TestRunRemoteNotConfigured(t *testing.T) {
	root := t.TempDir()
	_, docs, _, base := setupSources(t, root)
	remote := newFakeRemote([]string{"other"})

	err := Run(context.Background(), testOptions(base, []string{docs}, remote))
	if err == nil || !strings.Contains(err.Error(), `rclone remote "fake" is not configured`) {
		t.Fatalf("Run() error = %v, want remote not configured", err)
	}
	if _, statErr := os.Stat(base); !os.IsNotExist(statErr) {
		t.Errorf("work directory should not be created, Stat err = %v", statErr)
	}
	if len(remote.copies) != 0 {
		t.Errorf("copies = %v, want none", remote.copies)
	}
}

func TestRunInvalidSource(t *testing.T) {
	root := t.TempDir()
	_, docs, _, base := setupSources(t, root)
	remote := newFakeRemote([]string{"fake"})

	err := Run(context.Background(), testOptions(base, []string{docs, filepath.Join(root, "missing")}, remote))
	if err == nil || !strings.Contains(err.Error(), "invalid sources") || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("Run() error = %v, want invalid sources", err)
	}
	if _, statErr := os.Stat(base); !os.IsNotExist(statErr) {
		t.Errorf("work directory should not be created, Stat err = %v", statErr)
	}
}

func TestRunRefusesConcurrentRun(t *testing.T) {
	root := t.TempDir()
	_, docs, _, base := setupSources(t, root)
	if err := os.MkdirAll(base, 0o700); err != nil {
		t.Fatal(err)
	}
	held, err := lock.Acquire(filepath.Join(base, ".lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()

	remote := newFakeRemote([]string{"fake"})
	err = Run(context.Background(), testOptions(base, []string{docs}, remote))
	if !errors.Is(err, lock.ErrLocked) {
		t.Fatalf("Run() error = %v, want lock.ErrLocked", err)
	}
	if len(remote.copies) != 0 {
		t.Errorf("copies = %v, want none", remote.copies)
	}
	if got := baseNames(t, base); len(got) != 1 || got[0] != ".lock" {
		t.Errorf("work directory contents = %v, want only .lock", got)
	}
}

func TestRunBacksUpHomeWithoutRecursion(t *testing.T) {
	root := t.TempDir()
	home, _, _, base := setupSources(t, root)
	// A leftover work directory with a huge/old file must be skipped.
	writeFile(t, filepath.Join(base, "run-old", "stale.txt"), "stale")
	remote := newFakeRemote([]string{"fake"})

	opts := testOptions(base, []string{home}, remote)
	opts.Config.Keep = 3
	if err := Run(context.Background(), opts); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if len(remote.copies) != 1 {
		t.Fatalf("copy calls = %d, want 1", len(remote.copies))
	}
	entries := remote.copies[0].entries
	homeName := filepath.Base(home)
	for _, want := range []string{homeName + "/docs/a.txt", homeName + "/pics/c.jpg"} {
		if !containsAll(entries, want) {
			t.Errorf("archive entries %v missing %q", entries, want)
		}
	}
	for _, entry := range entries {
		if strings.Contains(entry, ".automatic-backup") {
			t.Errorf("archive must not contain work directory, found %q", entry)
		}
	}
}

func TestRunDoesNotDeleteUnrelatedRemoteFiles(t *testing.T) {
	root := t.TempDir()
	_, docs, _, base := setupSources(t, root)
	unrelated := []string{
		"backup-testhost-20250101-000000.tar.gz.tmp",
		"backup-testhost-latest.tar.gz",
		"backup-other-20250101-000000.tar.gz",
		"manual-backup.tar.gz",
	}
	remote := newFakeRemote([]string{"fake"}, unrelated...)
	opts := testOptions(base, []string{docs}, remote)
	opts.Config.Keep = 1

	if err := Run(context.Background(), opts); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	got := remoteFiles(remote)
	want := sortedCopy(append(append([]string{}, unrelated...), currentName))
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("remote files = %v, want %v", got, want)
	}
}

func sortedCopy(items []string) []string {
	out := append([]string(nil), items...)
	sort.Strings(out)
	return out
}

func TestFilesToDelete(t *testing.T) {
	pattern := archive.Pattern(fixedHost)
	old1 := "backup-testhost-20260101-000000.tar.gz"
	old2 := "backup-testhost-20260102-000000.tar.gz"
	old3 := "backup-testhost-20260103-000000.tar.gz"
	current := archive.Name(fixedHost, fixedNow)

	tests := []struct {
		name    string
		files   []string
		current string
		keep    int
		want    []string
	}{
		{
			name:    "fewer than keep",
			files:   []string{old1, old2},
			current: current,
			keep:    3,
			want:    nil,
		},
		{
			name:    "keeps newest including current",
			files:   []string{old1, old2, old3, current, "unrelated.tar.gz", "backup-other-20260101-000000.tar.gz"},
			current: current,
			keep:    2,
			want:    []string{old2, old1},
		},
		{
			name:    "ignores files not matching pattern",
			files:   []string{old1 + ".tmp", "backup-testhost-20260102-000000.tar.gz.bak"},
			current: current,
			keep:    1,
			want:    nil,
		},
		{
			name:    "deduplicates current",
			files:   []string{current, current, old2, old1},
			current: current,
			keep:    2,
			want:    []string{old1},
		},
		{
			name:    "never deletes current even if an archive is newer",
			files:   []string{"backup-testhost-20270101-000000.tar.gz", old1},
			current: old2,
			keep:    1,
			// The future-dated archive and current are both kept; only old1 goes.
			want: []string{old1},
		},
		{
			name:    "keep zero deletes all matching except current",
			files:   []string{old1, old2},
			current: current,
			keep:    0,
			want:    []string{old2, old1},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := filesToDelete(tt.files, tt.current, pattern, tt.keep)
			if strings.Join(got, ",") != strings.Join(tt.want, ",") {
				t.Errorf("filesToDelete() = %v, want %v", got, tt.want)
			}
		})
	}
}
