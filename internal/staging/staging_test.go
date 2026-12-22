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

	"github.com/jotajulio0/automatic-rclone-backup/internal/exclude"
)

func writeFile(t *testing.T, path, content string, modes ...os.FileMode) {
	t.Helper()
	mode := os.FileMode(0o600)
	if len(modes) > 0 {
		mode = modes[0]
	}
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

func mustCompileExclude(t *testing.T, patterns ...string) *exclude.Matcher {
	t.Helper()
	matcher, err := exclude.Compile(patterns)
	if err != nil {
		t.Fatalf("exclude.Compile(%v) error = %v", patterns, err)
	}
	return matcher
}

func TestCopyAppliesExcludePatterns(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "projects")
	writeFile(t, filepath.Join(src, "keep.txt"), "keep")
	writeFile(t, filepath.Join(src, "app", "main.go"), "package main")
	writeFile(t, filepath.Join(src, "app", "sub", "keep.txt"), "keep sub")
	writeFile(t, filepath.Join(src, "app", ".env"), "SECRET=1")
	writeFile(t, filepath.Join(src, "app", "sub", ".env.local"), "SECRET=2")
	writeFile(t, filepath.Join(src, "app", "node_modules", "pkg", "index.js"), "js")
	writeFile(t, filepath.Join(src, "app", "sub", "node_modules", "x.js"), "js")
	writeFile(t, filepath.Join(src, "app", "debug.log"), "log")
	writeFile(t, filepath.Join(src, "app", "src", "private", "secret.txt"), "secret")
	writeFile(t, filepath.Join(src, "app", "src", "private", "nested", "deep.txt"), "secret")

	runDir, err := NewRunDir(filepath.Join(root, "work"))
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	err = Copy(context.Background(), runDir, Options{
		Sources: []string{src},
		Exclude: mustCompileExclude(t, "node_modules", "*.log", "app/src/private", ".env", ".env.*"),
		Log:     slog.New(slog.NewTextHandler(&logs, nil)),
	})
	if err != nil {
		t.Fatalf("Copy() error = %v", err)
	}

	for _, rel := range []string{"keep.txt", "app/main.go", "app/sub/keep.txt"} {
		if _, err := os.Stat(filepath.Join(runDir, "projects", rel)); err != nil {
			t.Errorf("%s should have been copied: %v", rel, err)
		}
	}
	for _, rel := range []string{
		"app/.env",
		"app/sub/.env.local",
		"app/node_modules",
		"app/sub/node_modules",
		"app/debug.log",
		"app/src/private",
	} {
		if _, err := os.Lstat(filepath.Join(runDir, "projects", rel)); !os.IsNotExist(err) {
			t.Errorf("%s should have been excluded, Lstat err = %v", rel, err)
		}
	}
	if !strings.Contains(logs.String(), "excluded_entries=6") {
		t.Errorf("logs should report 6 excluded entries, got %q", logs.String())
	}
}

func TestCopyExcludePatternsAreRelativeToEachSource(t *testing.T) {
	root := t.TempDir()
	srcA := filepath.Join(root, "a")
	srcB := filepath.Join(root, "b")
	writeFile(t, filepath.Join(srcA, "private", "keepA.txt"), "a")
	writeFile(t, filepath.Join(srcA, "sub", "private", "dropA.txt"), "drop")
	writeFile(t, filepath.Join(srcA, "x", "sub", "private", "keepNested.txt"), "keep")
	writeFile(t, filepath.Join(srcB, "private", "keepB.txt"), "b")
	writeFile(t, filepath.Join(srcB, "sub", "private", "dropB.txt"), "drop")

	runDir, err := NewRunDir(filepath.Join(root, "work"))
	if err != nil {
		t.Fatal(err)
	}
	err = Copy(context.Background(), runDir, Options{
		Sources: []string{srcA, srcB},
		Exclude: mustCompileExclude(t, "sub/private"),
	})
	if err != nil {
		t.Fatalf("Copy() error = %v", err)
	}

	for _, rel := range []string{
		"a/private/keepA.txt",
		"a/x/sub/private/keepNested.txt",
		"b/private/keepB.txt",
	} {
		if _, err := os.Stat(filepath.Join(runDir, rel)); err != nil {
			t.Errorf("%s should have been copied: %v", rel, err)
		}
	}
	for _, rel := range []string{"a/sub/private", "b/sub/private"} {
		if _, err := os.Lstat(filepath.Join(runDir, rel)); !os.IsNotExist(err) {
			t.Errorf("%s should have been excluded, Lstat err = %v", rel, err)
		}
	}
}

func TestCopyDoesNotExcludeSourceRootByName(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "Projects")
	writeFile(t, filepath.Join(src, "keep.txt"), "keep")
	runDir, err := NewRunDir(filepath.Join(root, "work"))
	if err != nil {
		t.Fatal(err)
	}
	err = Copy(context.Background(), runDir, Options{
		Sources: []string{src},
		Exclude: mustCompileExclude(t, "Projects"),
	})
	if err != nil {
		t.Fatalf("Copy() error = %v", err)
	}
	if got := readFile(t, filepath.Join(runDir, "Projects", "keep.txt")); got != "keep" {
		t.Errorf("Projects/keep.txt = %q, want keep", got)
	}
}

func TestCopyExcludeWithFollowedSymlinks(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "target")
	writeFile(t, filepath.Join(target, "keep.txt"), "keep")
	writeFile(t, filepath.Join(target, ".env"), "SECRET=1")
	src := filepath.Join(root, "src")
	writeFile(t, filepath.Join(src, "real.txt"), "real")
	if err := os.Symlink(target, filepath.Join(src, "linked")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(src, "ignored-link")); err != nil {
		t.Fatal(err)
	}

	runDir, err := NewRunDir(filepath.Join(root, "work"))
	if err != nil {
		t.Fatal(err)
	}
	err = Copy(context.Background(), runDir, Options{
		Sources:  []string{src},
		Symlinks: SymlinkFollow,
		Exclude:  mustCompileExclude(t, "ignored-link", ".env"),
	})
	if err != nil {
		t.Fatalf("Copy() error = %v", err)
	}
	if got := readFile(t, filepath.Join(runDir, "src", "linked", "keep.txt")); got != "keep" {
		t.Errorf("linked/keep.txt = %q, want keep", got)
	}
	if _, err := os.Lstat(filepath.Join(runDir, "src", "linked", ".env")); !os.IsNotExist(err) {
		t.Errorf("linked/.env should have been excluded, Lstat err = %v", err)
	}
	if _, err := os.Lstat(filepath.Join(runDir, "src", "ignored-link")); !os.IsNotExist(err) {
		t.Errorf("ignored-link should have been excluded, Lstat err = %v", err)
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
