package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func writeConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "backup.conf")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestParse(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	path := writeConfig(t, `
# Daily backups
destination = gdrive:backups/notebook
keep = 5
interval_days = 7
exclude_defaults = false
exclude = node_modules
exclude = *.log

~/Documents
  /var/data/projects
relative-dir
`)
	cfg, err := Parse(path)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if cfg.Destination != "gdrive:backups/notebook" {
		t.Errorf("Destination = %q", cfg.Destination)
	}
	if cfg.Keep != 5 {
		t.Errorf("Keep = %d, want 5", cfg.Keep)
	}
	if cfg.IntervalDays != 7 {
		t.Errorf("IntervalDays = %d, want 7", cfg.IntervalDays)
	}
	if cfg.ExcludeDefaults {
		t.Error("ExcludeDefaults = true, want false")
	}
	if want := []string{"node_modules", "*.log"}; !slices.Equal(cfg.Excludes, want) {
		t.Errorf("Excludes = %v, want %v", cfg.Excludes, want)
	}
	want := []string{
		filepath.Join(home, "Documents"),
		"/var/data/projects",
		filepath.Join(mustGetwd(t), "relative-dir"),
	}
	if len(cfg.Sources) != len(want) {
		t.Fatalf("Sources = %v, want %v", cfg.Sources, want)
	}
	for i := range want {
		if cfg.Sources[i] != want[i] {
			t.Errorf("Sources[%d] = %q, want %q", i, cfg.Sources[i], want[i])
		}
	}
}

func TestParseDefaults(t *testing.T) {
	path := writeConfig(t, "destination = local:backups\n/home/jota/docs\n")
	cfg, err := Parse(path)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if cfg.Keep != DefaultKeep {
		t.Errorf("Keep = %d, want %d", cfg.Keep, DefaultKeep)
	}
	if cfg.IntervalDays != DefaultIntervalDays {
		t.Errorf("IntervalDays = %d, want %d", cfg.IntervalDays, DefaultIntervalDays)
	}
	if !cfg.ExcludeDefaults {
		t.Error("ExcludeDefaults = false, want true by default")
	}
	if len(cfg.Excludes) != 0 {
		t.Errorf("Excludes = %v, want none", cfg.Excludes)
	}
	if want := DefaultExcludes(); !slices.Equal(cfg.EffectiveExcludes(), want) {
		t.Errorf("EffectiveExcludes() = %v, want defaults %v", cfg.EffectiveExcludes(), want)
	}
	if want := []string{".env", ".env.*"}; !slices.Equal(DefaultExcludes(), want) {
		t.Errorf("DefaultExcludes() = %v, want %v", DefaultExcludes(), want)
	}
}

func TestEffectiveExcludes(t *testing.T) {
	tests := []struct {
		name string
		cfg  Config
		want []string
	}{
		{
			name: "defaults plus custom patterns",
			cfg:  Config{ExcludeDefaults: true, Excludes: []string{"node_modules", "*.log"}},
			want: []string{".env", ".env.*", "node_modules", "*.log"},
		},
		{
			name: "custom patterns without defaults",
			cfg:  Config{ExcludeDefaults: false, Excludes: []string{"node_modules"}},
			want: []string{"node_modules"},
		},
		{
			name: "defaults only",
			cfg:  Config{ExcludeDefaults: true},
			want: []string{".env", ".env.*"},
		},
		{
			name: "nothing",
			cfg:  Config{},
			want: []string{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.cfg.EffectiveExcludes(); !slices.Equal(got, tt.want) {
				t.Errorf("EffectiveExcludes() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestDefaultExcludesReturnsCopy(t *testing.T) {
	got := DefaultExcludes()
	got[0] = "changed"
	if next := DefaultExcludes(); next[0] == "changed" {
		t.Error("DefaultExcludes() returned a slice sharing its backing array")
	}
}

func TestParseErrors(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    string
	}{
		{"invalid keep", "destination = x:y\nkeep = zero\n", "keep must be a positive integer"},
		{"zero keep", "destination = x:y\nkeep = 0\n", "keep must be a positive integer"},
		{"invalid interval", "destination = x:y\ninterval_days = weekly\n", "interval_days must be a positive integer"},
		{"zero interval", "destination = x:y\ninterval_days = 0\n", "interval_days must be a positive integer"},
		{"invalid exclude_defaults", "destination = x:y\nexclude_defaults = maybe\n", "exclude_defaults must be true or false"},
		{"empty exclude", "destination = x:y\nexclude =\n", "invalid exclude pattern"},
		{"invalid exclude", "destination = x:y\nexclude = [abc\n", "invalid exclude pattern"},
		{"unknown option", "destination = x:y\ndestinaton = x:y\n", "unknown option"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse(writeConfig(t, tt.content))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Parse() error = %v, want substring %q", err, tt.want)
			}
		})
	}
}

func TestValidate(t *testing.T) {
	valid := Config{Destination: "gdrive:backups", Keep: 3, IntervalDays: 1, Sources: []string{"/tmp/a"}}
	if err := valid.Validate(); err != nil {
		t.Fatalf("Validate() error = %v", err)
	}

	tests := []struct {
		name string
		cfg  Config
		want string
	}{
		{"missing destination", Config{Keep: 3, IntervalDays: 1, Sources: []string{"/tmp/a"}}, "destination is required"},
		{"destination without remote", Config{Destination: "backups", Keep: 3, IntervalDays: 1, Sources: []string{"/tmp/a"}}, "remote:path"},
		{"destination with empty remote", Config{Destination: ":backups", Keep: 3, IntervalDays: 1, Sources: []string{"/tmp/a"}}, "remote:path"},
		{"destination with space", Config{Destination: "my drive:backups", Keep: 3, IntervalDays: 1, Sources: []string{"/tmp/a"}}, "remote:path"},
		{"no sources", Config{Destination: "gdrive:backups", Keep: 3, IntervalDays: 1}, "no source folders"},
		{"invalid keep", Config{Destination: "gdrive:backups", Keep: 0, IntervalDays: 1, Sources: []string{"/tmp/a"}}, "keep must be a positive integer"},
		{"invalid interval", Config{Destination: "gdrive:backups", Keep: 3, IntervalDays: 0, Sources: []string{"/tmp/a"}}, "interval_days must be a positive integer"},
		{"invalid exclude", Config{Destination: "gdrive:backups", Keep: 3, IntervalDays: 1, Excludes: []string{"[abc"}, Sources: []string{"/tmp/a"}}, "invalid exclude pattern"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.cfg.Validate()
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Validate() error = %v, want substring %q", err, tt.want)
			}
		})
	}
}

func TestValidateSources(t *testing.T) {
	root := t.TempDir()
	docs := filepath.Join(root, "docs")
	pics := filepath.Join(root, "pics")
	otherDocs := filepath.Join(root, "other", "docs")
	nested := filepath.Join(docs, "nested")
	file := filepath.Join(root, "file.txt")
	for _, dir := range []string{docs, pics, otherDocs, nested} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	valid := Config{Destination: "gdrive:backups", Keep: 3, Sources: []string{docs, pics}}
	if err := valid.ValidateSources(); err != nil {
		t.Fatalf("ValidateSources() error = %v", err)
	}

	tests := []struct {
		name    string
		sources []string
		want    []string
	}{
		{"missing source", []string{filepath.Join(root, "missing")}, []string{"does not exist"}},
		{"file source", []string{file}, []string{"is not a directory"}},
		{"same basename", []string{docs, otherDocs}, []string{"both use folder name"}},
		{"nested source", []string{docs, nested}, []string{"is inside source"}},
		{"duplicate source", []string{docs, docs}, []string{"listed more than once"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := (Config{Sources: tt.sources}).ValidateSources()
			if err == nil {
				t.Fatal("ValidateSources() error = nil")
			}
			for _, want := range tt.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error = %v, want substring %q", err, want)
				}
			}
		})
	}
}

func TestValidateSourcesReportsAllErrors(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	err := (Config{Sources: []string{filepath.Join(root, "missing"), file}}).ValidateSources()
	if err == nil {
		t.Fatal("ValidateSources() error = nil")
	}
	for _, want := range []string{"does not exist", "is not a directory"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %v, want substring %q", err, want)
		}
	}
}

func mustGetwd(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return wd
}
