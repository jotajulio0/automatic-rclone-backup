// Package config parses and validates the backup configuration file.
package config

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/jotajulio0/automatic-rclone-backup/internal/exclude"
)

// DefaultKeep is the number of remote backups kept when the configuration
// file does not set a "keep" option.
const DefaultKeep = 3

// DefaultIntervalDays is the minimum number of days between backups when the
// configuration file does not set an "interval_days" option.
const DefaultIntervalDays = 1

// defaultExcludes are ignored while copying sources unless exclude_defaults is
// set to false. Only environment files are excluded by default.
var defaultExcludes = []string{".env", ".env.*"}

// DefaultExcludes returns a copy of the built-in exclusion patterns.
func DefaultExcludes() []string {
	return append([]string(nil), defaultExcludes...)
}

// Config is the parsed backup configuration.
type Config struct {
	// Destination is the rclone remote and folder, for example
	// "gdrive:backups/notebook".
	Destination string
	// Keep is how many of the newest archives are kept on the remote.
	Keep int
	// IntervalDays is the minimum number of calendar days between backups.
	IntervalDays int
	// ExcludeDefaults enables the built-in exclusion patterns.
	ExcludeDefaults bool
	// Excludes holds additional patterns ignored while copying sources.
	Excludes []string
	// Sources are absolute paths to the folders to back up.
	Sources []string
}

// EffectiveExcludes returns the patterns to apply during a run: the built-in
// defaults when enabled, followed by the configured patterns.
func (c Config) EffectiveExcludes() []string {
	patterns := make([]string, 0, len(c.Excludes)+len(defaultExcludes))
	if c.ExcludeDefaults {
		patterns = append(patterns, defaultExcludes...)
	}
	patterns = append(patterns, c.Excludes...)
	return patterns
}

var optionKey = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]*$`)

// Parse reads the configuration file without checking that the sources exist.
// Blank lines and lines starting with "#" are ignored. Recognized directives
// are "destination = remote:path", "keep = N", "interval_days = N",
// "exclude_defaults = true|false" and repeatable "exclude = pattern" lines;
// every other line is a folder path.
func Parse(path string) (Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return Config{}, fmt.Errorf("open config: %w", err)
	}
	defer f.Close()

	cfg := Config{Keep: DefaultKeep, IntervalDays: DefaultIntervalDays, ExcludeDefaults: true}
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	lineNo := 0
	for scanner.Scan() {
		lineNo++
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		if key, value, ok := splitOption(line); ok {
			switch strings.ToLower(key) {
			case "destination":
				cfg.Destination = value
			case "keep":
				n, err := strconv.Atoi(value)
				if err != nil || n < 1 {
					return Config{}, fmt.Errorf("%s:%d: keep must be a positive integer", path, lineNo)
				}
				cfg.Keep = n
			case "interval_days":
				n, err := strconv.Atoi(value)
				if err != nil || n < 1 {
					return Config{}, fmt.Errorf("%s:%d: interval_days must be a positive integer", path, lineNo)
				}
				cfg.IntervalDays = n
			case "exclude_defaults":
				enabled, err := strconv.ParseBool(value)
				if err != nil {
					return Config{}, fmt.Errorf("%s:%d: exclude_defaults must be true or false", path, lineNo)
				}
				cfg.ExcludeDefaults = enabled
			case "exclude":
				if err := exclude.Validate(value); err != nil {
					return Config{}, fmt.Errorf("%s:%d: %w", path, lineNo, err)
				}
				cfg.Excludes = append(cfg.Excludes, value)
			default:
				return Config{}, fmt.Errorf("%s:%d: unknown option %q", path, lineNo, key)
			}
			continue
		}

		src, err := expandPath(line)
		if err != nil {
			return Config{}, fmt.Errorf("%s:%d: %w", path, lineNo, err)
		}
		cfg.Sources = append(cfg.Sources, src)
	}
	if err := scanner.Err(); err != nil {
		return Config{}, fmt.Errorf("read config %s: %w", path, err)
	}
	return cfg, nil
}

func splitOption(line string) (key, value string, ok bool) {
	idx := strings.IndexByte(line, '=')
	if idx < 0 {
		return "", "", false
	}
	key = strings.TrimSpace(line[:idx])
	if !optionKey.MatchString(key) {
		return "", "", false
	}
	return key, strings.TrimSpace(line[idx+1:]), true
}

func expandPath(p string) (string, error) {
	if p == "~" || strings.HasPrefix(p, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve home directory: %w", err)
		}
		if p == "~" {
			p = home
		} else {
			p = filepath.Join(home, p[2:])
		}
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", fmt.Errorf("resolve path %q: %w", p, err)
	}
	return filepath.Clean(abs), nil
}

// Validate checks the configuration values without touching the filesystem.
func (c Config) Validate() error {
	var errs []error

	dest := strings.TrimSpace(c.Destination)
	if dest == "" {
		errs = append(errs, errors.New("destination is required (set 'destination = remote:path')"))
	} else if remote, _, ok := strings.Cut(dest, ":"); !ok || remote == "" || strings.ContainsAny(remote, " \t") {
		errs = append(errs, fmt.Errorf("destination %q must have the form remote:path", dest))
	}

	if c.Keep < 1 {
		errs = append(errs, fmt.Errorf("keep must be a positive integer, got %d", c.Keep))
	}
	if c.IntervalDays < 1 {
		errs = append(errs, fmt.Errorf("interval_days must be a positive integer, got %d", c.IntervalDays))
	}
	for _, pattern := range c.Excludes {
		if err := exclude.Validate(pattern); err != nil {
			errs = append(errs, err)
		}
	}
	if len(c.Sources) == 0 {
		errs = append(errs, errors.New("no source folders configured"))
	}

	return errors.Join(errs...)
}

type resolvedSource struct {
	original string
	real     string
}

// ValidateSources checks that every source exists, is a directory, and that
// the sources can be placed side by side in the staging area without name
// collisions or nested folders. All problems are reported together.
func (c Config) ValidateSources() error {
	var errs []error
	var sources []resolvedSource

	for _, src := range c.Sources {
		info, err := os.Stat(src)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				errs = append(errs, fmt.Errorf("source %q does not exist", src))
			} else {
				errs = append(errs, fmt.Errorf("source %q: %w", src, err))
			}
			continue
		}
		if !info.IsDir() {
			errs = append(errs, fmt.Errorf("source %q is not a directory", src))
			continue
		}
		real, err := filepath.EvalSymlinks(src)
		if err != nil {
			errs = append(errs, fmt.Errorf("source %q: resolve path: %w", src, err))
			continue
		}
		sources = append(sources, resolvedSource{original: src, real: real})
	}

	seenName := make(map[string]string, len(sources))
	for _, src := range sources {
		name := filepath.Base(src.original)
		if prev, ok := seenName[name]; ok {
			errs = append(errs, fmt.Errorf("sources %q and %q both use folder name %q in the staging area", prev, src.original, name))
			continue
		}
		seenName[name] = src.original
	}

	for i := 0; i < len(sources); i++ {
		for j := i + 1; j < len(sources); j++ {
			a, b := sources[i], sources[j]
			switch {
			case a.real == b.real:
				errs = append(errs, fmt.Errorf("source %q is listed more than once", b.original))
			case isWithin(b.real, a.real):
				errs = append(errs, fmt.Errorf("source %q is inside source %q", b.original, a.original))
			case isWithin(a.real, b.real):
				errs = append(errs, fmt.Errorf("source %q is inside source %q", a.original, b.original))
			}
		}
	}

	return errors.Join(errs...)
}

func isWithin(child, parent string) bool {
	rel, err := filepath.Rel(parent, child)
	if err != nil || rel == "." || rel == ".." {
		return false
	}
	return !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}
