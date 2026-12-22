package archive

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCreate(t *testing.T) {
	root := t.TempDir()
	staging := filepath.Join(root, "run-123")
	writeFile(t, filepath.Join(staging, "docs", "a.txt"), "alpha")
	writeFile(t, filepath.Join(staging, "docs", "sub", "b.txt"), "beta")
	writeFile(t, filepath.Join(staging, "pics", "c.txt"), "gamma")
	if err := os.Symlink("a.txt", filepath.Join(staging, "docs", "link")); err != nil {
		t.Fatal(err)
	}

	out := filepath.Join(root, "backup-test.tar.gz")
	if err := Create(context.Background(), staging, out); err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if _, err := os.Stat(out + ".tmp"); !os.IsNotExist(err) {
		t.Errorf("temporary archive should be gone, Stat err = %v", err)
	}

	f, err := os.Open(out)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)

	got := make(map[string]string)
	var symlinkTarget string
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("read tar: %v", err)
		}
		if hdr.Typeflag == tar.TypeSymlink {
			symlinkTarget = hdr.Linkname
			got[hdr.Name] = "symlink"
			continue
		}
		if hdr.Typeflag != tar.TypeReg {
			got[hdr.Name] = "non-regular"
			continue
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		got[hdr.Name] = string(data)
	}

	want := map[string]string{
		"docs/":          "non-regular",
		"docs/a.txt":     "alpha",
		"docs/link":      "symlink",
		"docs/sub/":      "non-regular",
		"docs/sub/b.txt": "beta",
		"pics/":          "non-regular",
		"pics/c.txt":     "gamma",
	}
	for name, content := range want {
		if got[name] != content {
			t.Errorf("archive entry %q = %q, want %q", name, got[name], content)
		}
	}
	if len(got) != len(want) {
		t.Errorf("archive has %d entries (%v), want %d", len(got), got, len(want))
	}
	if symlinkTarget != "a.txt" {
		t.Errorf("symlink target = %q, want a.txt", symlinkTarget)
	}
}

func TestCreateCleansUpOnError(t *testing.T) {
	root := t.TempDir()
	out := filepath.Join(root, "backup.tar.gz")
	err := Create(context.Background(), filepath.Join(root, "missing"), out)
	if err == nil {
		t.Fatal("Create() error = nil")
	}
	for _, path := range []string{out, out + ".tmp"} {
		if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
			t.Errorf("%s should not exist after error, Stat err = %v", path, statErr)
		}
	}
}

func TestCreateHonorsCancelledContext(t *testing.T) {
	root := t.TempDir()
	staging := filepath.Join(root, "run")
	writeFile(t, filepath.Join(staging, "a.txt"), "a")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	out := filepath.Join(root, "backup.tar.gz")
	if err := Create(ctx, staging, out); err == nil {
		t.Fatal("Create() error = nil")
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Errorf("archive should not exist after cancellation, Stat err = %v", err)
	}
}

func TestNameAndPattern(t *testing.T) {
	now := time.Date(2026, 12, 22, 15, 4, 5, 0, time.FixedZone("BRT", -3*3600))
	name := Name("My-Laptop", now)
	if want := "backup-my-laptop-20261222-180405.tar.gz"; name != want {
		t.Errorf("Name() = %q, want %q", name, want)
	}
	pattern := Pattern("My-Laptop")
	if !pattern.MatchString(name) {
		t.Errorf("Pattern() does not match %q", name)
	}
	for _, other := range []string{
		"backup-my-laptop-20261222-180405.tar.gz.tmp",
		"backup-other-20261222-180405.tar.gz",
		"backup-my-laptop-20261222-180405.tar",
		"notes.txt",
	} {
		if pattern.MatchString(other) {
			t.Errorf("Pattern() should not match %q", other)
		}
	}
}

func TestLatest(t *testing.T) {
	files := []string{
		"backup-laptop-20260103-080000.tar.gz",
		"backup-laptop-20260101-230000.tar.gz",
		"/some/path/backup-laptop-20260102-120000.tar.gz",
		"backup-other-20270101-000000.tar.gz",
		"backup-laptop-20260104-000000.tar.gz.tmp",
		"backup-laptop-20261399-000000.tar.gz",
		"notes.txt",
	}

	got, ok := Latest(files, "Laptop")
	if !ok {
		t.Fatal("Latest() found = false, want true")
	}
	want := time.Date(2026, 1, 3, 8, 0, 0, 0, time.UTC)
	if !got.Equal(want) {
		t.Errorf("Latest() = %v, want %v", got, want)
	}

	if _, ok := Latest([]string{"backup-other-20270101-000000.tar.gz", "notes.txt"}, "laptop"); ok {
		t.Error("Latest() found = true for unrelated files, want false")
	}
	if _, ok := Latest(nil, "laptop"); ok {
		t.Error("Latest() found = true for empty list, want false")
	}
}

func TestSanitizeHostname(t *testing.T) {
	tests := map[string]string{
		"laptop":         "laptop",
		"  Jota-PC  ":    "jota-pc",
		"host with/sl/a": "host-with-sl-a",
		"":               "host",
		"***":            "---",
	}
	for in, want := range tests {
		if got := SanitizeHostname(in); got != want {
			t.Errorf("SanitizeHostname(%q) = %q, want %q", in, got, want)
		}
	}
}
