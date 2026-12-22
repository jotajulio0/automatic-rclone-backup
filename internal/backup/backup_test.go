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
	remotes           []string
	remotesErr        error
	copyErr           error
	listFilesErr      error
	failListFilesFrom int // 0 fails every ListFiles call; N fails from the Nth call on
	deleteErr         map[string]error
	files             map[string]struct{}
	copies            []copyCall
	deleted           []string
	listFilesCalls    int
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
	f.listFilesCalls++
	if f.listFilesErr != nil && (f.failListFilesFrom == 0 || f.listFilesCalls >= f.failListFilesFrom) {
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
			Destination:     testDest,
			Keep:            2,
			IntervalDays:    1,
			ExcludeDefaults: true,
			Sources:         sources,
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
	remote.failListFilesFrom = 2 // The due check succeeds; retention listing fails.

	err := Run(context.Background(), testOptions(base, []string{docs}, remote))
	if err == nil || !strings.Contains(err.Error(), "list remote backups for retention") || !strings.Contains(err.Error(), "lsf failed") {
		t.Fatalf("Run() error = %v, want retention list failure", err)
	}
	if len(remote.copies) != 1 {
		t.Errorf("copy calls = %d, want 1", len(remote.copies))
	}
	if remote.listFilesCalls != 2 {
		t.Errorf("ListFiles calls = %d, want 2", remote.listFilesCalls)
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

func TestRunSkipsWhenNotDue(t *testing.T) {
	root := t.TempDir()
	_, docs, pics, base := setupSources(t, root)
	last := "backup-testhost-20261220-120000.tar.gz"
	remote := newFakeRemote([]string{"fake"}, last, "unrelated.txt")

	var logs bytes.Buffer
	opts := testOptions(base, []string{docs, pics}, remote)
	opts.Config.IntervalDays = 3
	opts.Log = slog.New(slog.NewTextHandler(&logs, nil))

	if err := Run(context.Background(), opts); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if len(remote.copies) != 0 || len(remote.deleted) != 0 {
		t.Errorf("not-due run touched remote: copies=%v deleted=%v", remote.copies, remote.deleted)
	}
	if remote.listFilesCalls != 1 {
		t.Errorf("ListFiles calls = %d, want 1", remote.listFilesCalls)
	}
	wantFiles := sortedCopy([]string{last, "unrelated.txt"})
	if got := remoteFiles(remote); strings.Join(got, ",") != strings.Join(wantFiles, ",") {
		t.Errorf("remote files = %v, want %v", got, wantFiles)
	}
	if got := baseNames(t, base); len(got) != 1 || got[0] != ".lock" {
		t.Errorf("work directory contents = %v, want only .lock", got)
	}
	for _, want := range []string{"not due", "last_backup=2026-12-20T12:00:00Z", "next_due=2026-12-23", "interval_days=3"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("logs missing %q: %s", want, logs.String())
		}
	}
}

func TestRunRunsWhenIntervalElapsed(t *testing.T) {
	root := t.TempDir()
	_, docs, _, base := setupSources(t, root)
	last := "backup-testhost-20261219-235959.tar.gz"
	remote := newFakeRemote([]string{"fake"}, last)

	opts := testOptions(base, []string{docs}, remote)
	opts.Config.IntervalDays = 3
	opts.Config.Keep = 1

	if err := Run(context.Background(), opts); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if len(remote.copies) != 1 {
		t.Fatalf("copy calls = %d, want 1", len(remote.copies))
	}
	wantFiles := []string{currentName}
	if got := remoteFiles(remote); strings.Join(got, ",") != strings.Join(wantFiles, ",") {
		t.Errorf("remote files = %v, want %v", got, wantFiles)
	}
	if len(remote.deleted) != 1 || remote.deleted[0] != rclone.JoinRemote(testDest, last) {
		t.Errorf("deleted = %v, want [%s]", remote.deleted, rclone.JoinRemote(testDest, last))
	}
}

func TestRunIntervalUsesCalendarDays(t *testing.T) {
	root := t.TempDir()
	_, docs, _, base := setupSources(t, root)
	last := "backup-testhost-20261221-235900.tar.gz"
	remote := newFakeRemote([]string{"fake"}, last)

	opts := testOptions(base, []string{docs}, remote)
	opts.Now = func() time.Time {
		// Only two minutes after the previous archive, but on the next UTC day.
		return time.Date(2026, 12, 22, 0, 1, 0, 0, time.UTC)
	}

	if err := Run(context.Background(), opts); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if len(remote.copies) != 1 {
		t.Fatalf("copy calls = %d, want 1", len(remote.copies))
	}
	if want := "backup-testhost-20261222-000100.tar.gz"; filepath.Base(remote.copies[0].localPath) != want {
		t.Errorf("archive = %q, want %q", filepath.Base(remote.copies[0].localPath), want)
	}
}

func TestRunAppliesDefaultAndCustomExcludes(t *testing.T) {
	root := t.TempDir()
	_, docs, pics, base := setupSources(t, root)
	writeFile(t, filepath.Join(docs, ".env"), "SECRET=1")
	writeFile(t, filepath.Join(docs, ".env.local"), "SECRET=2")
	writeFile(t, filepath.Join(docs, "keep.env"), "not hidden")
	writeFile(t, filepath.Join(docs, "node_modules", "pkg", "index.js"), "js")
	writeFile(t, filepath.Join(pics, ".env.production"), "SECRET=3")
	remote := newFakeRemote([]string{"fake"})

	var logs bytes.Buffer
	opts := testOptions(base, []string{docs, pics}, remote)
	opts.Config.Excludes = []string{"node_modules"}
	opts.Log = slog.New(slog.NewTextHandler(&logs, nil))

	if err := Run(context.Background(), opts); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if len(remote.copies) != 1 {
		t.Fatalf("copy calls = %d, want 1", len(remote.copies))
	}
	entries := remote.copies[0].entries
	for _, want := range []string{
		"docs/",
		"docs/a.txt",
		"docs/sub/b.txt",
		"docs/keep.env",
		"docs/.env.local", // only .env is a built-in default
		"pics/",
		"pics/c.jpg",
		"pics/.env.production", // only .env is a built-in default
	} {
		if !containsAll(entries, want) {
			t.Errorf("archive entries %v missing %q", entries, want)
		}
	}
	for _, unwanted := range []string{
		"docs/.env",
		"docs/node_modules/",
		"docs/node_modules/pkg/index.js",
	} {
		if containsAll(entries, unwanted) {
			t.Errorf("archive entries %v should not contain %q", entries, unwanted)
		}
	}
	if !strings.Contains(logs.String(), "excluded_entries=2") {
		t.Errorf("logs should report 2 excluded entries: %s", logs.String())
	}
}

func TestRunCanDisableDefaultExcludes(t *testing.T) {
	root := t.TempDir()
	_, docs, _, base := setupSources(t, root)
	writeFile(t, filepath.Join(docs, ".env"), "SECRET=1")
	writeFile(t, filepath.Join(docs, "debug.log"), "log")
	remote := newFakeRemote([]string{"fake"})

	opts := testOptions(base, []string{docs}, remote)
	opts.Config.ExcludeDefaults = false
	opts.Config.Excludes = []string{"*.log"}

	if err := Run(context.Background(), opts); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if len(remote.copies) != 1 {
		t.Fatalf("copy calls = %d, want 1", len(remote.copies))
	}
	entries := remote.copies[0].entries
	if !containsAll(entries, "docs/.env") {
		t.Errorf("archive entries %v should contain docs/.env when defaults are disabled", entries)
	}
	if containsAll(entries, "docs/debug.log") {
		t.Errorf("archive entries %v should not contain docs/debug.log", entries)
	}
}

func TestRunRejectsInvalidExcludeBeforeTouchingRemote(t *testing.T) {
	root := t.TempDir()
	_, docs, _, base := setupSources(t, root)
	remote := newFakeRemote([]string{"fake"})

	opts := testOptions(base, []string{docs}, remote)
	opts.Config.Excludes = []string{"[abc"}

	err := Run(context.Background(), opts)
	if err == nil || !strings.Contains(err.Error(), "invalid configuration") || !strings.Contains(err.Error(), "invalid exclude pattern") {
		t.Fatalf("Run() error = %v, want invalid exclude configuration", err)
	}
	if _, statErr := os.Stat(base); !os.IsNotExist(statErr) {
		t.Errorf("work directory should not be created, Stat err = %v", statErr)
	}
	if len(remote.copies) != 0 || remote.listFilesCalls != 0 {
		t.Errorf("remote should not be touched: copies=%v listFilesCalls=%d", remote.copies, remote.listFilesCalls)
	}
}

func TestRunForceBypassesInterval(t *testing.T) {
	root := t.TempDir()
	_, docs, _, base := setupSources(t, root)
	recent := "backup-testhost-20261220-120000.tar.gz"
	older1 := "backup-testhost-20261210-120000.tar.gz"
	older2 := "backup-testhost-20261209-120000.tar.gz"
	remote := newFakeRemote([]string{"fake"}, recent, older1, older2)

	var logs bytes.Buffer
	opts := testOptions(base, []string{docs}, remote)
	opts.Config.IntervalDays = 3
	opts.Config.Keep = 2
	opts.Force = true
	opts.Log = slog.New(slog.NewTextHandler(&logs, nil))

	if err := Run(context.Background(), opts); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if len(remote.copies) != 1 {
		t.Fatalf("copy calls = %d, want 1", len(remote.copies))
	}
	if want := filepath.Join(base, currentName); remote.copies[0].localPath != want {
		t.Errorf("uploaded path = %q, want %q", remote.copies[0].localPath, want)
	}
	wantFiles := sortedCopy([]string{currentName, recent})
	if got := remoteFiles(remote); strings.Join(got, ",") != strings.Join(wantFiles, ",") {
		t.Errorf("remote files = %v, want %v", got, wantFiles)
	}
	wantDeleted := []string{
		rclone.JoinRemote(testDest, older1),
		rclone.JoinRemote(testDest, older2),
	}
	if len(remote.deleted) != len(wantDeleted) {
		t.Fatalf("deleted = %v, want %v", remote.deleted, wantDeleted)
	}
	for i := range wantDeleted {
		if remote.deleted[i] != wantDeleted[i] {
			t.Errorf("deleted[%d] = %q, want %q", i, remote.deleted[i], wantDeleted[i])
		}
	}
	for _, want := range []string{
		"backup forced; ignoring interval",
		"last_backup=2026-12-20T12:00:00Z",
		"next_due=2026-12-23", // old due date reported before forcing
		"next_due=2026-12-25", // new due date after the forced backup
		"forced=true",
	} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("logs missing %q: %s", want, logs.String())
		}
	}
	if got := baseNames(t, base); len(got) != 1 || got[0] != ".lock" {
		t.Errorf("work directory contents = %v, want only .lock", got)
	}
}

func TestRunForceWhenAlreadyDue(t *testing.T) {
	root := t.TempDir()
	_, docs, _, base := setupSources(t, root)
	remote := newFakeRemote([]string{"fake"}, "backup-testhost-20260101-000000.tar.gz")

	var logs bytes.Buffer
	opts := testOptions(base, []string{docs}, remote)
	opts.Force = true
	opts.Log = slog.New(slog.NewTextHandler(&logs, nil))

	if err := Run(context.Background(), opts); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if len(remote.copies) != 1 {
		t.Fatalf("copy calls = %d, want 1", len(remote.copies))
	}
	if !strings.Contains(logs.String(), "msg=\"backup forced\"") {
		t.Errorf("logs should report forced run: %s", logs.String())
	}
	if strings.Contains(logs.String(), "ignoring interval") {
		t.Errorf("logs should not say it ignored an interval when already due: %s", logs.String())
	}
	if !strings.Contains(logs.String(), "next_due=2026-12-23") || !strings.Contains(logs.String(), "forced=true") {
		t.Errorf("logs should report the new due date and forced flag: %s", logs.String())
	}
}

func TestRunForceUploadFailureDoesNotShiftSchedule(t *testing.T) {
	root := t.TempDir()
	_, docs, _, base := setupSources(t, root)
	recent := "backup-testhost-20261220-120000.tar.gz"
	remote := newFakeRemote([]string{"fake"}, recent)
	remote.copyErr = errors.New("network down")

	opts := testOptions(base, []string{docs}, remote)
	opts.Config.IntervalDays = 3
	opts.Force = true

	err := Run(context.Background(), opts)
	if err == nil || !strings.Contains(err.Error(), "upload archive") {
		t.Fatalf("Run() error = %v, want upload failure", err)
	}
	if len(remote.copies) != 1 {
		t.Fatalf("copy calls = %d, want 1", len(remote.copies))
	}
	if got := remoteFiles(remote); len(got) != 1 || got[0] != recent {
		t.Fatalf("remote files = %v, want unchanged [%s]", got, recent)
	}
	wantBase := sortedCopy([]string{".lock", currentName})
	if got := baseNames(t, base); strings.Join(got, ",") != strings.Join(wantBase, ",") {
		t.Errorf("work directory contents = %v, want %v", got, wantBase)
	}

	// A later normal run must still respect the old schedule because the
	// forced upload failed.
	remote.copyErr = nil
	opts.Force = false
	var logs bytes.Buffer
	opts.Log = slog.New(slog.NewTextHandler(&logs, nil))
	if err := Run(context.Background(), opts); err != nil {
		t.Fatalf("Run() after failed force error = %v", err)
	}
	if len(remote.copies) != 1 {
		t.Errorf("copy calls after failed force = %d, want 1", len(remote.copies))
	}
	if len(remote.deleted) != 0 {
		t.Errorf("deleted = %v, want none", remote.deleted)
	}
	for _, want := range []string{"backup is not due yet; skipping", "last_backup=2026-12-20T12:00:00Z", "next_due=2026-12-23"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("logs missing %q: %s", want, logs.String())
		}
	}
}

func TestRunForceRetentionFailureStillResetsSchedule(t *testing.T) {
	root := t.TempDir()
	_, docs, _, base := setupSources(t, root)
	recent := "backup-testhost-20261220-120000.tar.gz"
	older := "backup-testhost-20261210-120000.tar.gz"
	remote := newFakeRemote([]string{"fake"}, recent, older)
	remote.listFilesErr = errors.New("lsf failed")
	remote.failListFilesFrom = 2 // due check succeeds; retention listing fails

	opts := testOptions(base, []string{docs}, remote)
	opts.Config.IntervalDays = 3
	opts.Config.Keep = 1
	opts.Force = true

	err := Run(context.Background(), opts)
	if err == nil || !strings.Contains(err.Error(), "list remote backups for retention") {
		t.Fatalf("Run() error = %v, want retention list failure", err)
	}
	if len(remote.copies) != 1 {
		t.Fatalf("copy calls = %d, want 1", len(remote.copies))
	}
	if got := baseNames(t, base); len(got) != 1 || got[0] != ".lock" {
		t.Errorf("work directory contents = %v, want only .lock", got)
	}
	wantRemote := sortedCopy([]string{recent, older, currentName})
	if got := remoteFiles(remote); strings.Join(got, ",") != strings.Join(wantRemote, ",") {
		t.Fatalf("remote files = %v, want %v", got, wantRemote)
	}

	// The new archive is already on the remote, so the next normal run must
	// use it as the most recent backup even though retention failed.
	remote.listFilesErr = nil
	remote.failListFilesFrom = 0
	opts.Force = false
	var logs bytes.Buffer
	opts.Log = slog.New(slog.NewTextHandler(&logs, nil))
	if err := Run(context.Background(), opts); err != nil {
		t.Fatalf("Run() after retention failure error = %v", err)
	}
	if len(remote.copies) != 1 {
		t.Errorf("copy calls after retention failure = %d, want 1", len(remote.copies))
	}
	if len(remote.deleted) != 0 {
		t.Errorf("deleted = %v, want none", remote.deleted)
	}
	for _, want := range []string{"backup is not due yet; skipping", "last_backup=2026-12-22T12:00:00Z", "next_due=2026-12-25"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("logs missing %q: %s", want, logs.String())
		}
	}
}

func TestRunDryRunForce(t *testing.T) {
	root := t.TempDir()
	_, docs, _, base := setupSources(t, root)
	recent := "backup-testhost-20261220-120000.tar.gz"
	remote := newFakeRemote([]string{"fake"}, recent)

	var logs bytes.Buffer
	opts := testOptions(base, []string{docs}, remote)
	opts.Config.IntervalDays = 3
	opts.Force = true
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
	for _, want := range []string{
		"dry run: backup would be forced; ignoring interval",
		"force=true",
		"archive=backup-testhost-20261222-120000.tar.gz",
		"next_due=2026-12-25",
	} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("logs missing %q: %s", want, logs.String())
		}
	}
}

func TestRunDryRunForceWhenAlreadyDue(t *testing.T) {
	root := t.TempDir()
	_, docs, _, base := setupSources(t, root)
	remote := newFakeRemote([]string{"fake"}, "backup-testhost-20260101-000000.tar.gz")

	var logs bytes.Buffer
	opts := testOptions(base, []string{docs}, remote)
	opts.Force = true
	opts.DryRun = true
	opts.Log = slog.New(slog.NewTextHandler(&logs, nil))

	if err := Run(context.Background(), opts); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	for _, want := range []string{"dry run: backup would be forced", "force=true", "next_due=2026-12-23"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("logs missing %q: %s", want, logs.String())
		}
	}
	if strings.Contains(logs.String(), "ignoring interval") {
		t.Errorf("logs should not say it ignored an interval when already due: %s", logs.String())
	}
}

func TestRunScheduleListFailure(t *testing.T) {
	root := t.TempDir()
	_, docs, _, base := setupSources(t, root)
	remote := newFakeRemote([]string{"fake"}, "backup-testhost-20260101-000000.tar.gz")
	remote.listFilesErr = errors.New("lsf failed")

	err := Run(context.Background(), testOptions(base, []string{docs}, remote))
	if err == nil || !strings.Contains(err.Error(), "list remote backups to check schedule") || !strings.Contains(err.Error(), "lsf failed") {
		t.Fatalf("Run() error = %v, want schedule check failure", err)
	}
	if len(remote.copies) != 0 || len(remote.deleted) != 0 {
		t.Errorf("run touched remote after schedule failure: copies=%v deleted=%v", remote.copies, remote.deleted)
	}
	if got := baseNames(t, base); len(got) != 1 || got[0] != ".lock" {
		t.Errorf("work directory contents = %v, want only .lock", got)
	}
}

func TestRunDryRunNotDue(t *testing.T) {
	root := t.TempDir()
	_, docs, _, base := setupSources(t, root)
	last := "backup-testhost-20261221-000000.tar.gz"
	remote := newFakeRemote([]string{"fake"}, last)

	var logs bytes.Buffer
	opts := testOptions(base, []string{docs}, remote)
	opts.DryRun = true
	opts.Config.IntervalDays = 5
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
	for _, want := range []string{"dry run: backup is not due yet", "next_due=2026-12-26", "interval_days=5"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("logs missing %q: %s", want, logs.String())
		}
	}
}

func TestScheduleStatusFromFiles(t *testing.T) {
	last := "backup-testhost-20261220-150000.tar.gz"
	otherHost := "backup-other-20270101-000000.tar.gz"
	unrelated := "backup-testhost-20261221-000000.tar.gz.tmp"

	tests := []struct {
		name         string
		files        []string
		now          time.Time
		intervalDays int
		wantDue      bool
		wantHasLast  bool
		wantNextDue  time.Time
	}{
		{
			name:         "no matching archives is always due",
			files:        []string{otherHost, unrelated},
			now:          time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC),
			intervalDays: 30,
			wantDue:      true,
		},
		{
			name:         "not due before next UTC day",
			files:        []string{last, otherHost},
			now:          time.Date(2026, 12, 21, 23, 59, 59, 0, time.UTC),
			intervalDays: 2,
			wantDue:      false,
			wantHasLast:  true,
			wantNextDue:  time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC),
		},
		{
			name:         "due at start of the next due UTC day",
			files:        []string{last},
			now:          time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC),
			intervalDays: 2,
			wantDue:      true,
			wantHasLast:  true,
			wantNextDue:  time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC),
		},
		{
			name:         "not due on the day before next due date",
			files:        []string{last},
			now:          time.Date(2026, 12, 25, 23, 59, 59, 0, time.UTC),
			intervalDays: 7,
			wantDue:      false,
			wantHasLast:  true,
			wantNextDue:  time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC),
		},
		{
			name:         "due on next due date",
			files:        []string{last},
			now:          time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC),
			intervalDays: 7,
			wantDue:      true,
			wantHasLast:  true,
			wantNextDue:  time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC),
		},
		{
			name:         "future archive is not due",
			files:        []string{"backup-testhost-20270101-120000.tar.gz"},
			now:          time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC),
			intervalDays: 1,
			wantDue:      false,
			wantHasLast:  true,
			wantNextDue:  time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC),
		},
		{
			name:         "due across year boundary",
			files:        []string{"backup-testhost-20261231-233000.tar.gz"},
			now:          time.Date(2027, 1, 1, 0, 10, 0, 0, time.UTC),
			intervalDays: 1,
			wantDue:      true,
			wantHasLast:  true,
			wantNextDue:  time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := scheduleStatusFromFiles(tt.files, fixedHost, tt.now, tt.intervalDays)
			if got.Due != tt.wantDue {
				t.Errorf("Due = %v, want %v", got.Due, tt.wantDue)
			}
			if got.HasLast != tt.wantHasLast {
				t.Errorf("HasLast = %v, want %v", got.HasLast, tt.wantHasLast)
			}
			if tt.wantHasLast && !got.NextDue.Equal(tt.wantNextDue) {
				t.Errorf("NextDue = %v, want %v", got.NextDue, tt.wantNextDue)
			}
		})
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
