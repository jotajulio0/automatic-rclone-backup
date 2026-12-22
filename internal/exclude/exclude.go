// Package exclude matches entry paths against configured exclusion patterns.
package exclude

import (
	"fmt"
	"path"
	"path/filepath"
	"strings"
)

type pattern struct {
	raw      string
	anchored bool
	segments []string
}

// Matcher holds compiled exclusion patterns. A nil Matcher matches nothing.
type Matcher struct {
	basename []pattern
	anchored []pattern
}

// Validate checks that raw is a valid exclusion pattern.
func Validate(raw string) error {
	_, err := parse(raw)
	return err
}

// Compile validates and compiles patterns. Duplicate patterns are ignored.
//
// Patterns without a slash match the base name of an entry at any depth, for
// example "node_modules" or "*.log". Patterns with a slash are anchored to the
// source folder and match a relative path, for example "docs/private" or
// "**/generated". Within path patterns, "*" and "?" match within one segment
// and "**" matches zero or more segments.
func Compile(patterns []string) (*Matcher, error) {
	m := &Matcher{}
	seen := make(map[string]struct{}, len(patterns))
	for _, raw := range patterns {
		p, err := parse(raw)
		if err != nil {
			return nil, err
		}
		key := p.raw
		if p.anchored {
			key = "/" + key
		}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		if p.anchored {
			m.anchored = append(m.anchored, p)
		} else {
			m.basename = append(m.basename, p)
		}
	}
	return m, nil
}

func parse(raw string) (pattern, error) {
	p := strings.TrimSpace(raw)
	if p == "" {
		return pattern{}, fmt.Errorf("invalid exclude pattern %q: pattern is empty", raw)
	}

	// Trailing slashes are ignored, so "node_modules/" is still a basename
	// pattern. A slash elsewhere (including a leading slash or "./") makes the
	// pattern anchored to the source folder.
	p = strings.TrimRight(p, "/")
	if p == "" {
		return pattern{}, fmt.Errorf("invalid exclude pattern %q: pattern is empty", raw)
	}
	anchored := strings.Contains(p, "/")
	for {
		switch {
		case strings.HasPrefix(p, "./"):
			p = p[2:]
		case strings.HasPrefix(p, "/"):
			p = p[1:]
		default:
			goto prefixesStripped
		}
	}
prefixesStripped:
	p = strings.TrimRight(p, "/")
	if p == "" {
		return pattern{}, fmt.Errorf("invalid exclude pattern %q: pattern is empty", raw)
	}

	var segments []string
	for _, segment := range strings.Split(p, "/") {
		if segment == "" {
			continue
		}
		if segment != "**" {
			if _, err := path.Match(segment, ""); err != nil {
				return pattern{}, fmt.Errorf("invalid exclude pattern %q: %w", raw, err)
			}
		}
		segments = append(segments, segment)
	}
	if len(segments) == 0 {
		return pattern{}, fmt.Errorf("invalid exclude pattern %q: pattern is empty", raw)
	}

	return pattern{
		raw:      strings.Join(segments, "/"),
		anchored: anchored,
		segments: segments,
	}, nil
}

// Match reports whether the entry at relPath, given relative to a source
// folder, matches any pattern. It matches the entry itself; callers that walk
// directories skip a matched directory together with its subtree.
func (m *Matcher) Match(relPath string) bool {
	if m == nil {
		return false
	}
	rel := filepath.ToSlash(relPath)
	rel = strings.Trim(rel, "/")
	if rel == "" || rel == "." {
		return false
	}

	base := path.Base(rel)
	for _, p := range m.basename {
		if ok, _ := path.Match(p.segments[0], base); ok {
			return true
		}
	}

	parts := strings.Split(rel, "/")
	for _, p := range m.anchored {
		if matchSegments(p.segments, parts) {
			return true
		}
	}
	return false
}

func matchSegments(pattern, name []string) bool {
	type state struct{ pi, ni int }
	memo := make(map[state]bool)
	var match func(pi, ni int) bool
	match = func(pi, ni int) bool {
		key := state{pi, ni}
		if result, ok := memo[key]; ok {
			return result
		}

		var result bool
		switch {
		case pi == len(pattern):
			result = ni == len(name)
		case pattern[pi] == "**":
			result = match(pi+1, ni) || (ni < len(name) && match(pi, ni+1))
		case ni == len(name):
			result = false
		default:
			ok, _ := path.Match(pattern[pi], name[ni])
			result = ok && match(pi+1, ni+1)
		}

		memo[key] = result
		return result
	}
	return match(0, 0)
}
