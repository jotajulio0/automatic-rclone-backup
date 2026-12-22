// Package staging creates a per-run staging directory and copies source
// folders into it.
package staging

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/jotajulio0/automatic-rclone-backup/internal/exclude"
)

// SymlinkPolicy controls how symbolic links found in source folders are
// handled while copying.
type SymlinkPolicy string

const (
	// SymlinkSkip ignores symbolic links and logs a warning.
	SymlinkSkip SymlinkPolicy = "skip"
	// SymlinkFollow copies the content the link points to.
	SymlinkFollow SymlinkPolicy = "follow"
	// SymlinkPreserve recreates the symbolic link in the staging area.
	SymlinkPreserve SymlinkPolicy = "preserve"
)

// ParseSymlinkPolicy converts a command line value into a SymlinkPolicy.
func ParseSymlinkPolicy(value string) (SymlinkPolicy, error) {
	switch SymlinkPolicy(value) {
	case SymlinkSkip, SymlinkFollow, SymlinkPreserve:
		return SymlinkPolicy(value), nil
	default:
		return "", fmt.Errorf("invalid symlink policy %q (want skip, follow or preserve)", value)
	}
}

// NewRunDir creates the work base directory if needed and returns a fresh
// staging directory inside it.
func NewRunDir(baseDir string) (string, error) {
	if err := os.MkdirAll(baseDir, 0o700); err != nil {
		return "", fmt.Errorf("create work directory: %w", err)
	}
	runDir, err := os.MkdirTemp(baseDir, "run-")
	if err != nil {
		return "", fmt.Errorf("create staging directory: %w", err)
	}
	return runDir, nil
}

// Options controls Copy.
type Options struct {
	// Sources are the folders to copy. Each one becomes a top-level folder
	// named after its base name inside the staging directory.
	Sources []string
	// Symlinks selects the symlink policy. The zero value means SymlinkSkip.
	Symlinks SymlinkPolicy
	// SkipPaths are directories that must not be copied even when they are
	// inside a source (for example the work directory itself when a parent
	// folder is listed as a source).
	SkipPaths []string
	// Exclude skips matching entries while copying. A matched directory is
	// skipped together with its subtree. Nil excludes nothing.
	Exclude *exclude.Matcher
	// Log receives warnings about skipped files. Nil discards them.
	Log *slog.Logger
}

// Copy copies every source folder into runDir. It stops at the first error.
func Copy(ctx context.Context, runDir string, opts Options) error {
	log := opts.Log
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	policy := opts.Symlinks
	if policy == "" {
		policy = SymlinkSkip
	}
	switch policy {
	case SymlinkSkip, SymlinkFollow, SymlinkPreserve:
	default:
		return fmt.Errorf("invalid symlink policy %q", policy)
	}

	absRunDir, err := filepath.Abs(runDir)
	if err != nil {
		return fmt.Errorf("resolve staging directory: %w", err)
	}

	c := &copier{
		ctx:      ctx,
		policy:   policy,
		skip:     make(map[string]struct{}, len(opts.SkipPaths)),
		excludes: opts.Exclude,
		log:      log,
		active:   make(map[string]struct{}),
	}
	for _, p := range opts.SkipPaths {
		abs, err := filepath.Abs(p)
		if err != nil {
			return fmt.Errorf("resolve skip path %q: %w", p, err)
		}
		if real, err := filepath.EvalSymlinks(abs); err == nil {
			abs = real
		}
		c.skip[filepath.Clean(abs)] = struct{}{}
	}

	for _, source := range opts.Sources {
		absSource, err := filepath.Abs(source)
		if err != nil {
			return fmt.Errorf("resolve source %q: %w", source, err)
		}
		realSource, err := filepath.EvalSymlinks(absSource)
		if err != nil {
			return fmt.Errorf("resolve source %q: %w", source, err)
		}
		for skip := range c.skip {
			if realSource == skip || within(realSource, skip) {
				return fmt.Errorf("source %q is inside the work directory %q", source, skip)
			}
		}

		dst := filepath.Join(absRunDir, filepath.Base(absSource))
		if _, err := os.Lstat(dst); err == nil {
			return fmt.Errorf("staging destination %q already exists (source folders share the same name?)", dst)
		}
		c.sourceRoot = realSource
		if err := c.copyDir(realSource, dst); err != nil {
			return fmt.Errorf("copy %q: %w", source, err)
		}
	}
	if c.excluded > 0 {
		log.Info("excluded entries from staging copy", "excluded_entries", c.excluded)
	}
	return nil
}

type copier struct {
	ctx        context.Context
	policy     SymlinkPolicy
	skip       map[string]struct{}
	excludes   *exclude.Matcher
	log        *slog.Logger
	active     map[string]struct{}
	sourceRoot string
	excluded   int
}

func (c *copier) copyEntry(src, dst string) error {
	if err := c.ctx.Err(); err != nil {
		return err
	}
	if c.excludes != nil {
		rel, err := filepath.Rel(c.sourceRoot, src)
		if err == nil && rel != "." && c.excludes.Match(rel) {
			c.excluded++
			return nil
		}
	}
	info, err := os.Lstat(src)
	if err != nil {
		return fmt.Errorf("stat %q: %w", src, err)
	}
	mode := info.Mode()
	switch {
	case mode.IsDir():
		return c.copyDir(src, dst)
	case mode&os.ModeSymlink != 0:
		return c.copySymlink(src, dst)
	case mode.IsRegular():
		return copyFile(c.ctx, src, dst, info)
	default:
		c.log.Warn("skipping unsupported file type", "path", src, "type", mode.Type().String())
		return nil
	}
}

func (c *copier) copyDir(src, dst string) error {
	if err := c.ctx.Err(); err != nil {
		return err
	}
	real, err := filepath.EvalSymlinks(src)
	if err != nil {
		return fmt.Errorf("resolve directory %q: %w", src, err)
	}
	if _, ok := c.skip[real]; ok {
		c.log.Info("skipping work directory inside source", "path", real)
		return nil
	}
	if _, ok := c.active[real]; ok {
		c.log.Warn("skipping symbolic link cycle", "path", src, "target", real)
		return nil
	}
	c.active[real] = struct{}{}
	defer delete(c.active, real)

	info, err := os.Stat(src)
	if err != nil {
		return fmt.Errorf("stat %q: %w", src, err)
	}
	if err := os.Mkdir(dst, 0o700); err != nil {
		return fmt.Errorf("create directory %q: %w", dst, err)
	}

	entries, err := os.ReadDir(src)
	if err != nil {
		return fmt.Errorf("read directory %q: %w", src, err)
	}
	for _, entry := range entries {
		if err := c.copyEntry(filepath.Join(src, entry.Name()), filepath.Join(dst, entry.Name())); err != nil {
			return err
		}
	}

	if err := os.Chmod(dst, info.Mode().Perm()); err != nil {
		return fmt.Errorf("set permissions on %q: %w", dst, err)
	}
	if err := os.Chtimes(dst, info.ModTime(), info.ModTime()); err != nil {
		return fmt.Errorf("set times on %q: %w", dst, err)
	}
	return nil
}

func (c *copier) copySymlink(src, dst string) error {
	switch c.policy {
	case SymlinkSkip:
		target, _ := os.Readlink(src)
		c.log.Warn("skipping symbolic link", "path", src, "target", target)
		return nil

	case SymlinkPreserve:
		target, err := os.Readlink(src)
		if err != nil {
			return fmt.Errorf("read symbolic link %q: %w", src, err)
		}
		if err := os.Symlink(target, dst); err != nil {
			return fmt.Errorf("create symbolic link %q: %w", dst, err)
		}
		return nil

	case SymlinkFollow:
		info, err := os.Stat(src)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				c.log.Warn("skipping broken symbolic link", "path", src)
				return nil
			}
			return fmt.Errorf("follow symbolic link %q: %w", src, err)
		}
		switch {
		case info.IsDir():
			return c.copyDir(src, dst)
		case info.Mode().IsRegular():
			return copyFile(c.ctx, src, dst, info)
		default:
			c.log.Warn("skipping symbolic link to unsupported file type", "path", src, "type", info.Mode().Type().String())
			return nil
		}
	}
	return fmt.Errorf("invalid symlink policy %q", c.policy)
}

func copyFile(ctx context.Context, src, dst string, info fs.FileInfo) error {
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("open %q: %w", src, err)
	}
	defer in.Close()

	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create %q: %w", dst, err)
	}

	_, copyErr := io.Copy(out, ctxReader{ctx: ctx, r: in})
	if copyErr == nil {
		copyErr = out.Chmod(info.Mode().Perm())
	}
	closeErr := out.Close()
	if copyErr != nil {
		return fmt.Errorf("copy %q to %q: %w", src, dst, copyErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close %q: %w", dst, closeErr)
	}
	if err := os.Chtimes(dst, info.ModTime(), info.ModTime()); err != nil {
		return fmt.Errorf("set times on %q: %w", dst, err)
	}
	return nil
}

type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (r ctxReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

// within reports whether child is equal to or inside parent.
func within(child, parent string) bool {
	rel, err := filepath.Rel(parent, child)
	if err != nil || rel == ".." {
		return false
	}
	return !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}
