// Package backup orchestrates the backup pipeline: validation, staging,
// archiving, upload, retention and cleanup.
package backup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jotajulio0/automatic-rclone-backup/internal/archive"
	"github.com/jotajulio0/automatic-rclone-backup/internal/config"
	"github.com/jotajulio0/automatic-rclone-backup/internal/exclude"
	"github.com/jotajulio0/automatic-rclone-backup/internal/lock"
	"github.com/jotajulio0/automatic-rclone-backup/internal/rclone"
	"github.com/jotajulio0/automatic-rclone-backup/internal/staging"
)

// Remote is the subset of rclone operations used by the backup pipeline.
type Remote interface {
	ListRemotes(ctx context.Context) ([]string, error)
	Copy(ctx context.Context, localPath, remoteDir string) error
	ListFiles(ctx context.Context, remoteDir string) ([]string, error)
	DeleteFile(ctx context.Context, remotePath string) error
}

// Options configures a backup run.
type Options struct {
	Config config.Config
	// BaseDir holds the lock file, per-run staging directories and the
	// temporary archive. Defaults to ~/.automatic-backup in the CLI.
	BaseDir string
	// Hostname is embedded in archive names and scopes retention.
	Hostname string
	// Symlinks selects how symbolic links are copied. Empty means skip.
	Symlinks staging.SymlinkPolicy
	// Force runs the backup even when the schedule says it is not due.
	Force  bool
	DryRun bool
	Log    *slog.Logger
	Rclone Remote
	// Now returns the current time. Defaults to time.Now.
	Now func() time.Time
}

// Run executes one backup. It validates everything first, then copies the
// sources to a fresh staging directory, creates a tar.gz archive, uploads it,
// prunes old archives for this host beyond Keep, and removes local artifacts.
func Run(ctx context.Context, opts Options) error {
	log := opts.Log
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if opts.Rclone == nil {
		return errors.New("rclone client is required")
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if err := opts.Config.Validate(); err != nil {
		return fmt.Errorf("invalid configuration: %w", err)
	}
	excludePatterns := opts.Config.EffectiveExcludes()
	excludeMatcher, err := exclude.Compile(excludePatterns)
	if err != nil {
		return fmt.Errorf("invalid exclusions: %w", err)
	}
	if err := opts.Config.ValidateSources(); err != nil {
		return fmt.Errorf("invalid sources:\n%w", err)
	}

	baseDir, err := filepath.Abs(opts.BaseDir)
	if err != nil {
		return fmt.Errorf("resolve work directory: %w", err)
	}
	if err := checkSourcesOutsideBase(opts.Config.Sources, baseDir); err != nil {
		return err
	}

	hostname := opts.Hostname
	if hostname == "" {
		hostname, err = os.Hostname()
		if err != nil {
			return fmt.Errorf("determine hostname: %w", err)
		}
	}

	remoteName, _, _ := strings.Cut(opts.Config.Destination, ":")
	remotes, err := opts.Rclone.ListRemotes(ctx)
	if err != nil {
		return fmt.Errorf("check rclone remotes: %w", err)
	}
	if !slices.Contains(remotes, remoteName) {
		return fmt.Errorf("rclone remote %q is not configured (available: %s)", remoteName, strings.Join(remotes, ", "))
	}

	now := opts.Now().UTC()
	archiveName := archive.Name(hostname, now)
	intervalDays := opts.Config.IntervalDays
	nextDue := nextDueDate(now, intervalDays)

	if opts.DryRun {
		status, err := checkSchedule(ctx, opts.Rclone, opts.Config.Destination, hostname, now, intervalDays)
		if err != nil {
			return err
		}
		if !opts.Force && !status.Due {
			log.Info("dry run: backup is not due yet; would skip", status.logArgs(intervalDays)...)
			return nil
		}
		if opts.Force {
			if status.Due {
				log.Info("dry run: backup would be forced", status.logArgs(intervalDays)...)
			} else {
				log.Info("dry run: backup would be forced; ignoring interval", status.logArgs(intervalDays)...)
			}
		}
		log.Info("dry run: nothing will be copied, uploaded or deleted",
			"destination", opts.Config.Destination,
			"keep", opts.Config.Keep,
			"interval_days", intervalDays,
			"force", opts.Force,
			"exclude_patterns", excludePatterns,
			"archive", archiveName,
			"next_due", nextDue.Format("2006-01-02"),
			"work_dir", baseDir,
		)
		for _, src := range opts.Config.Sources {
			log.Info("dry run: would back up source", "source", src)
		}
		return nil
	}

	if err := os.MkdirAll(baseDir, 0o700); err != nil {
		return fmt.Errorf("create work directory: %w", err)
	}

	runLock, err := lock.Acquire(filepath.Join(baseDir, ".lock"))
	if err != nil {
		return fmt.Errorf("acquire lock: %w", err)
	}
	defer func() {
		if err := runLock.Release(); err != nil {
			log.Warn("release lock", "error", err)
		}
	}()

	status, err := checkSchedule(ctx, opts.Rclone, opts.Config.Destination, hostname, now, intervalDays)
	if err != nil {
		return err
	}
	if opts.Force {
		if status.Due {
			log.Info("backup forced", status.logArgs(intervalDays)...)
		} else {
			log.Info("backup forced; ignoring interval", status.logArgs(intervalDays)...)
		}
	} else {
		if !status.Due {
			log.Info("backup is not due yet; skipping", status.logArgs(intervalDays)...)
			return nil
		}
		log.Info("backup is due", status.logArgs(intervalDays)...)
	}

	runDir, err := staging.NewRunDir(baseDir)
	if err != nil {
		return err
	}
	stagingRemoved := false
	defer func() {
		if !stagingRemoved {
			if err := os.RemoveAll(runDir); err != nil {
				log.Warn("remove staging directory", "path", runDir, "error", err)
			}
		}
	}()

	log.Info("copying sources to staging directory", "staging", runDir, "exclude_patterns", excludePatterns)
	if err := staging.Copy(ctx, runDir, staging.Options{
		Sources:   opts.Config.Sources,
		Symlinks:  opts.Symlinks,
		SkipPaths: []string{baseDir},
		Exclude:   excludeMatcher,
		Log:       log,
	}); err != nil {
		return fmt.Errorf("stage sources: %w", err)
	}

	archivePath := filepath.Join(baseDir, archiveName)
	log.Info("creating archive", "path", archivePath)
	if err := archive.Create(ctx, runDir, archivePath); err != nil {
		return fmt.Errorf("create archive: %w", err)
	}

	// Remove the staging directory as soon as the archive exists; the
	// deferred cleanup above remains as a fallback.
	if err := os.RemoveAll(runDir); err != nil {
		log.Warn("remove staging directory", "path", runDir, "error", err)
	} else {
		stagingRemoved = true
		log.Info("staging directory removed", "path", runDir)
	}

	uploaded := false
	localArchiveRemoved := false
	removeLocalArchive := func() {
		if !uploaded || localArchiveRemoved {
			return
		}
		localArchiveRemoved = true
		if err := os.Remove(archivePath); err != nil && !errors.Is(err, os.ErrNotExist) {
			log.Warn("remove local archive", "path", archivePath, "error", err)
			return
		}
		log.Info("local archive removed", "path", archivePath)
	}
	// Cleanup is also attempted by the deferred call when retention fails
	// after a successful upload.
	defer removeLocalArchive()

	log.Info("uploading archive", "path", archivePath, "destination", opts.Config.Destination)
	if err := opts.Rclone.Copy(ctx, archivePath, opts.Config.Destination); err != nil {
		return fmt.Errorf("upload archive: %w", err)
	}
	uploaded = true
	log.Info("archive uploaded", "remote", rclone.JoinRemote(opts.Config.Destination, archiveName), "next_due", nextDue.Format("2006-01-02"))

	if err := applyRetention(ctx, opts.Rclone, opts.Config.Destination, archiveName, archive.Pattern(hostname), opts.Config.Keep, log); err != nil {
		return err
	}

	removeLocalArchive()
	log.Info("backup complete", "archive", archiveName, "destination", opts.Config.Destination, "forced", opts.Force, "next_due", nextDue.Format("2006-01-02"))
	return nil
}

func applyRetention(ctx context.Context, remote Remote, destination, current string, pattern *regexp.Regexp, keep int, log *slog.Logger) error {
	files, err := remote.ListFiles(ctx, destination)
	if err != nil {
		return fmt.Errorf("list remote backups for retention: %w", err)
	}
	toDelete := filesToDelete(files, current, pattern, keep)
	if len(toDelete) == 0 {
		log.Info("retention: nothing to delete", "keep", keep)
		return nil
	}
	log.Info("retention: deleting old backups", "keep", keep, "delete_count", len(toDelete))
	var errs []error
	for _, name := range toDelete {
		remotePath := rclone.JoinRemote(destination, name)
		if err := remote.DeleteFile(ctx, remotePath); err != nil {
			errs = append(errs, fmt.Errorf("delete remote backup %q: %w", remotePath, err))
			continue
		}
		log.Info("deleted old remote backup", "remote", remotePath)
	}
	return errors.Join(errs...)
}

// checkSourcesOutsideBase rejects sources that are the work directory itself or
// live inside it, because the work directory is never copied into staging.
func checkSourcesOutsideBase(sources []string, baseDir string) error {
	base := filepath.Clean(baseDir)
	if real, err := filepath.EvalSymlinks(base); err == nil {
		base = real
	}
	for _, src := range sources {
		real, err := filepath.EvalSymlinks(src)
		if err != nil {
			return fmt.Errorf("resolve source %q: %w", src, err)
		}
		rel, err := filepath.Rel(base, real)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
			return fmt.Errorf("source %q is inside the work directory %q", src, baseDir)
		}
	}
	return nil
}
