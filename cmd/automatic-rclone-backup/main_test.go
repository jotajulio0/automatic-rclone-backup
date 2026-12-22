package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jotajulio0/automatic-rclone-backup/internal/archive"
)

func TestStringList(t *testing.T) {
	var list stringList
	if err := list.Set("node_modules"); err != nil {
		t.Fatalf("Set() error = %v", err)
	}
	if err := list.Set("*.log"); err != nil {
		t.Fatalf("Set() error = %v", err)
	}
	want := []string{"node_modules", "*.log"}
	if !slices.Equal([]string(list), want) {
		t.Errorf("list = %v, want %v", []string(list), want)
	}
	if got := list.String(); got != "node_modules,*.log" {
		t.Errorf("String() = %q, want %q", got, "node_modules,*.log")
	}
}

func TestRunRejectsInvalidExcludeFlag(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "docs")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(root, "backup.conf")
	content := "destination = fake:backups\n" + src + "\n"
	if err := os.WriteFile(configPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	if code := run([]string{"--config", configPath, "--exclude", "[abc"}); code != 2 {
		t.Errorf("run() exit code = %d, want 2", code)
	}
}

func TestRunForceFlagBypassesSchedule(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "docs")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("alpha"), 0o600); err != nil {
		t.Fatal(err)
	}

	hostname, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	// A future-dated archive keeps the normal schedule from being due.
	recent := archive.Name(hostname, time.Now().UTC().AddDate(0, 0, 1))

	argsFile := filepath.Join(root, "rclone.args")
	script := `#!/bin/sh
printf '%s\n' "$*" >> "$ARGS_FILE"
case "$1" in
listremotes)
	printf 'fake:\n'
	;;
lsf)
	printf '%s\n' "$RECENT_ARCHIVE"
	;;
copy|deletefile)
	;;
*)
	printf 'unexpected command\n' >&2
	exit 2
	;;
esac
`
	fakeRclone := filepath.Join(root, "fake-rclone")
	if err := os.WriteFile(fakeRclone, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARGS_FILE", argsFile)
	t.Setenv("RECENT_ARCHIVE", recent)

	configPath := filepath.Join(root, "backup.conf")
	content := "destination = fake:backups/notebook\ninterval_days = 1\n\n" + src + "\n"
	if err := os.WriteFile(configPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	workDir := filepath.Join(root, "work")
	baseArgs := []string{"--config", configPath, "--work-dir", workDir, "--rclone", fakeRclone}

	copyCalled := func() bool {
		data, err := os.ReadFile(argsFile)
		if err != nil {
			t.Fatalf("read rclone args: %v", err)
		}
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			if line == "copy" || strings.HasPrefix(line, "copy ") {
				return true
			}
		}
		return false
	}

	if code := run(baseArgs); code != 0 {
		t.Fatalf("run() without force exit code = %d, want 0", code)
	}
	if copyCalled() {
		t.Fatal("run() without force uploaded despite not being due")
	}

	if err := os.Remove(argsFile); err != nil {
		t.Fatal(err)
	}
	if code := run(append(append([]string{}, baseArgs...), "--force")); code != 0 {
		t.Fatalf("run() with force exit code = %d, want 0", code)
	}
	if !copyCalled() {
		t.Fatal("run() with --force did not upload the archive")
	}

	entries, err := os.ReadDir(workDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != ".lock" {
		var names []string
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		t.Errorf("work directory contents = %v, want only .lock", names)
	}
}
