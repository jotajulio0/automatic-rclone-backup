package exclude

import (
	"testing"
)

func TestMatch(t *testing.T) {
	matcher, err := Compile([]string{
		"node_modules",
		"*.log",
		".env",
		".env.*",
		"docs/private",
		"build/*/tmp",
		"**/generated",
		"/root-only",
		"./anchored",
		"docs//double-slash",
		"node_modules", // duplicate is ignored
	})
	if err != nil {
		t.Fatalf("Compile() error = %v", err)
	}

	tests := []struct {
		path string
		want bool
	}{
		// Basename patterns match at any depth.
		{"node_modules", true},
		{"a/b/node_modules", true},
		{"xnode_modules", false},
		{"node_modules_backup", false},
		{"app.log", true},
		{"a/b/error.log", true},
		{"log", false},
		{".env", true},
		{"sub/.env", true},
		{".env.local", true},
		{"sub/.env.production", true},
		{".envrc", false},
		{"env", false},

		// Patterns with a slash are anchored to the source folder.
		{"docs/private", true},
		{"x/docs/private", false},
		{"docs/private/nested.txt", false},
		{"build/debug/tmp", true},
		{"build/debug/tmp/file.txt", false},
		{"build/tmp", false},
		{"build/a/b/tmp", false},
		{"generated", true},
		{"a/b/generated", true},
		{"a/b/generated/file.txt", false},
		{"root-only", true},
		{"sub/root-only", false},
		{"anchored", true},
		{"sub/anchored", false},
		{"docs/double-slash", true},
		{"", false},
		{".", false},
	}
	for _, tt := range tests {
		if got := matcher.Match(tt.path); got != tt.want {
			t.Errorf("Match(%q) = %v, want %v", tt.path, got, tt.want)
		}
	}
}

func TestDoubleStarMiddleAndMultiple(t *testing.T) {
	matcher, err := Compile([]string{"docs/**/tmp", "a/**/b", "**/start"})
	if err != nil {
		t.Fatalf("Compile() error = %v", err)
	}
	tests := []struct {
		path string
		want bool
	}{
		{"docs/tmp", true},
		{"docs/x/tmp", true},
		{"docs/x/y/tmp", true},
		{"docs/x/y/tmp/more", false},
		{"a/b", true},
		{"a/x/b", true},
		{"a/x/y/b", true},
		{"a/x/y/c", false},
		{"x/a/y/b", false},
		{"start", true},
		{"x/y/start", true},
		{"x/start/more", false},
	}
	for _, tt := range tests {
		if got := matcher.Match(tt.path); got != tt.want {
			t.Errorf("Match(%q) = %v, want %v", tt.path, got, tt.want)
		}
	}
}

func TestCompileEmptyAndNilMatcher(t *testing.T) {
	matcher, err := Compile(nil)
	if err != nil {
		t.Fatalf("Compile(nil) error = %v", err)
	}
	if matcher.Match("anything") {
		t.Error("empty matcher should not match")
	}
	var nilMatcher *Matcher
	if nilMatcher.Match("anything") {
		t.Error("nil matcher should not match")
	}
}

func TestCompileNormalizesPatterns(t *testing.T) {
	matcher, err := Compile([]string{"  node_modules/  ", "/root/only/", "./docs//private"})
	if err != nil {
		t.Fatalf("Compile() error = %v", err)
	}
	for _, p := range []string{"node_modules", "a/node_modules", "root/only", "docs/private"} {
		if !matcher.Match(p) {
			t.Errorf("Match(%q) = false, want true", p)
		}
	}
	if matcher.Match("sub/root/only") {
		t.Error("Match(sub/root/only) = true, want false for anchored pattern")
	}
	if len(matcher.basename) != 1 || len(matcher.anchored) != 2 {
		t.Errorf("compiled patterns: basename=%d anchored=%d, want 1 and 2", len(matcher.basename), len(matcher.anchored))
	}
}

func TestInvalidPatterns(t *testing.T) {
	for _, raw := range []string{"", "   ", "/", "///", "[abc", "docs/[abc", "a/**/["} {
		if err := Validate(raw); err == nil {
			t.Errorf("Validate(%q) error = nil, want error", raw)
		}
		if _, err := Compile([]string{raw}); err == nil {
			t.Errorf("Compile(%q) error = nil, want error", raw)
		}
	}

	if err := Validate("foo/"); err != nil {
		t.Errorf("Validate(%q) error = %v, want nil", "foo/", err)
	}
	if err := Validate("**/generated"); err != nil {
		t.Errorf("Validate(%q) error = %v, want nil", "**/generated", err)
	}
}
