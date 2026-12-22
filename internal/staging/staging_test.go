package staging

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

func TestCopyPreservesStructureContentAndMetadata(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "docs")
	writeFile(t, filepath.Join(src, "a.txt"), "alpha", 0o640)
	writeFile(t, filepath.Join(src, "sub", "b.txt"), "beta", 0o600)
	if err := os.Chmod(filepath.Join(src, "sub"), 0o750); err != nil {
		t.Fatal(err)
	}
	old := time.Date(2024, 5, 6, 7, 8, 9, 0, time.UTC)
	if err := os.Chtimes(filepath.Join(src, "a.txt"), old, old); err != nil {
		t.Fatal(err)
	}

	runDir, err := NewRunDir(filepath.Join(root, "work"))
	if err != nil {
		t.Fatal(err)
	}
	err = Copy(context.Background(), runDir, Options{
		Sources:   []string{src},
		SkipPaths: []string{filepath.Join(root, "work")},
	})
	if err != nil {
		t.Fatalf("Copy() error = %v", err)
	}

	if got := readFile(t, filepath.Join(runDir, "docs", "a.txt")); got != "alpha" {
		t.Errorf("a.txt = %q, want alpha", got)
	}
	if got := readFile(t, filepath.Join(runDir, "docs", "sub", "b.txt")); got != "beta" {
		t.Errorf("b.txt = %q, want beta", got)
	}
	info, err := os.Stat(filepath.Join(runDir, "docs", "a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o640 {
		t.Errorf("a.txt mode = %o, want 640", info.Mode().Perm())
	}
	if !info.ModTime().Equal(old) {
		t.Errorf("a.txt mtime = %v, want %v", info.ModTime(), old)
	}
	subInfo, err := os.Stat(filepath.Join(runDir, "docs", "sub"))
	if err != nil {
		t.Fatal(err)
	}
	if subInfo.Mode().Perm() != 0o750 {
		t.Errorf("sub mode = %o, want 750", subInfo.Mode().Perm())
	}
}

func TestCopySymlinkPolicies(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "data")
	writeFile(t, filepath.Join(root, "target.txt"), "linked content", 0o600)
	writeFile(t, filepath.Join(src, "real.txt"), "real", 0o600)
	if err := os.Symlink(filepath.Join(root, "target.txt"), filepath.Join(src, "file-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "target-dir"), filepath.Join(src, "dir-link")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(root, "target-dir", "nested.txt"), "nested", 0o600)
	if err := os.Symlink(filepath.Join(root, "missing"), filepath.Join(src, "broken-link")); err != nil {
		t.Fatal(err)
	}

	t.Run("skip", func(t *testing.T) {
		var logs bytes.Buffer
		runDir, err := NewRunDir(filepath.Join(root, "work-skip"))
		if err != nil {
			t.Fatal(err)
		}
		err = Copy(context.Background(), runDir, Options{
			Sources:  []string{src},
			Symlinks: SymlinkSkip,
			Log:      slog.New(slog.NewTextHandler(&logs, nil)),
		})
		if err != nil {
			t.Fatalf("Copy() error = %v", err)
		}
		for _, name := range []string{"file-link", "dir-link", "broken-link"} {
			if _, err := os.Lstat(filepath.Join(runDir, "data", name)); !os.IsNotExist(err) {
				t.Errorf("%s should have been skipped, Lstat err = %v", name, err)
			}
		}
		if !strings.Contains(logs.String(), "skipping symbolic link") {
			t.Errorf("expected a warning in logs, got %q", logs.String())
		}
		if got := readFile(t, filepath.Join(runDir, "data", "real.txt")); got != "real" {
			t.Errorf("real.txt = %q", got)
		}
	})

	t.Run("preserve", func(t *testing.T) {
		runDir, err := NewRunDir(filepath.Join(root, "work-preserve"))
		if err != nil {
			t.Fatal(err)
		}
		err = Copy(context.Background(), runDir, Options{Sources: []string{src}, Symlinks: SymlinkPreserve})
		if err != nil {
			t.Fatalf("Copy() error = %v", err)
		}
		link := filepath.Join(runDir, "data", "file-link")
		info, err := os.Lstat(link)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("%s is not a symlink (mode %v)", link, info.Mode())
		}
		target, err := os.Readlink(link)
		if err != nil {
			t.Fatal(err)
		}
		if want := filepath.Join(root, "target.txt"); target != want {
			t.Errorf("link target = %q, want %q", target, want)
		}
	})

	t.Run("follow", func(t *testing.T) {
		runDir, err := NewRunDir(filepath.Join(root, "work-follow"))
		if err != nil {
			t.Fatal(err)
		}
		err = Copy(context.Background(), runDir, Options{Sources: []string{src}, Symlinks: SymlinkFollow})
		if err != nil {
			t.Fatalf("Copy() error = %v", err)
		}
		link := filepath.Join(runDir, "data", "file-link")
		if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink != 0 {
			t.Errorf("file-link should be a regular copy, info=%v err=%v", info, err)
		}
		if got := readFile(t, link); got != "linked content" {
			t.Errorf("file-link content = %q", got)
		}
		if got := readFile(t, filepath.Join(runDir, "data", "dir-link", "nested.txt")); got != "nested" {
			t.Errorf("dir-link/nested.txt = %q", got)
		}
		if _, err := os.Lstat(filepath.Join(runDir, "data", "broken-link")); !os.IsNotExist(err) {
			t.Errorf("broken link should be skipped, Lstat err = %v", err)
		}
	})
}

func TestCopyFollowSkipsCycles(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "src")
	writeFile(t, filepath.Join(src, "a.txt"), "a", 0o600)
	if err := os.Symlink(src, filepath.Join(src, "loop")); err != nil {
		t.Fatal(err)
	}

	var logs bytes.Buffer
	runDir, err := NewRunDir(filepath.Join(root, "work"))
	if err != nil {
		t.Fatal(err)
	}
	err = Copy(context.Background(), runDir, Options{
		Sources:  []string{src},
		Symlinks: SymlinkFollow,
		Log:      slog.New(slog.NewTextHandler(&logs, nil)),
	})
	if err != nil {
		t.Fatalf("Copy() error = %v", err)
	}
	if _, err := os.Lstat(filepath.Join(runDir, "src", "loop")); !os.IsNotExist(err) {
		t.Errorf("cycle should not be copied, Lstat err = %v", err)
	}
	if !strings.Contains(logs.String(), "skipping symbolic link cycle") {
		t.Errorf("expected cycle warning, got %q", logs.String())
	}
	if got := readFile(t, filepath.Join(runDir, "src", "a.txt")); got != "a" {
		t.Errorf("a.txt = %q", got)
	}
}

func TestCopySkipsWorkDirectoryInsideSource(t *testing.T) {
	home := t.TempDir()
	src := filepath.Join(home, "docs")
	work := filepath.Join(home, ".automatic-backup")
	writeFile(t, filepath.Join(src, "a.txt"), "a", 0o600)
	writeFile(t, filepath.Join(work, "run-old", "junk.txt"), "old", 0o600)

	runDir, err := NewRunDir(work)
	if err != nil {
		t.Fatal(err)
	}
	err = Copy(context.Background(), runDir, Options{
		Sources:   []string{home},
		SkipPaths: []string{work},
	})
	if err != nil {
		t.Fatalf("Copy() error = %v", err)
	}
	if got := readFile(t, filepath.Join(runDir, filepath.Base(home), "docs", "a.txt")); got != "a" {
		t.Errorf("docs/a.txt = %q", got)
	}
	if _, err := os.Lstat(filepath.Join(runDir, filepath.Base(home), ".automatic-backup")); !os.IsNotExist(err) {
		t.Errorf("work directory should have been skipped, Lstat err = %v", err)
	}
}

func TestCopyRejectsSourceInsideWorkDirectory(t *testing.T) {
	work := filepath.Join(t.TempDir(), "work")
	src := filepath.Join(work, "docs")
	writeFile(t, filepath.Join(src, "a.txt"), "a", 0o600)
	runDir, err := NewRunDir(work)
	if err != nil {
		t.Fatal(err)
	}
	err = Copy(context.Background(), runDir, Options{
		Sources:   []string{src},
		SkipPaths: []string{work},
	})
	if err == nil || !strings.Contains(err.Error(), "inside the work directory") {
		t.Fatalf("Copy() error = %v, want inside the work directory", err)
	}
}

func TestCopyRejectsNameCollision(t *testing.T) {
	root := t.TempDir()
	a := filepath.Join(root, "a", "docs")
	b := filepath.Join(root, "b", "docs")
	writeFile(t, filepath.Join(a, "one.txt"), "1", 0o600)
	writeFile(t, filepath.Join(b, "two.txt"), "2", 0o600)
	runDir, err := NewRunDir(filepath.Join(root, "work"))
	if err != nil {
		t.Fatal(err)
	}
	err = Copy(context.Background(), runDir, Options{Sources: []string{a, b}})
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("Copy() error = %v, want collision error", err)
	}
}

func TestCopyHonorsCancelledContext(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "src")
	writeFile(t, filepath.Join(src, "a.txt"), "a", 0o600)
	runDir, err := NewRunDir(filepath.Join(root, "work"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err = Copy(ctx, runDir, Options{Sources: []string{src}})
	if err == nil {
		t.Fatal("Copy() error = nil, want context error")
	}
}
