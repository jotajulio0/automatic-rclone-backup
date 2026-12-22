// Command automatic-rclone-backup backs up configured folders into a tar.gz
// archive and uploads it with rclone, keeping only the newest archives.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/jotajulio0/automatic-rclone-backup/internal/backup"
	"github.com/jotajulio0/automatic-rclone-backup/internal/config"
	"github.com/jotajulio0/automatic-rclone-backup/internal/exclude"
	"github.com/jotajulio0/automatic-rclone-backup/internal/rclone"
	"github.com/jotajulio0/automatic-rclone-backup/internal/staging"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

// stringList is a repeatable string flag.
type stringList []string

func (s *stringList) String() string {
	return strings.Join(*s, ",")
}

func (s *stringList) Set(value string) error {
	*s = append(*s, value)
	return nil
}

func run(args []string) int {
	fs := flag.NewFlagSet("automatic-rclone-backup", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	configPath := fs.String("config", defaultConfigPath(), "path to the backup configuration file")
	destination := fs.String("destination", "", "override the destination from the configuration file")
	workDir := fs.String("work-dir", defaultWorkDir(), "directory for the lock, staging folders and temporary archive")
	symlinksFlag := fs.String("symlinks", string(staging.SymlinkSkip), "how to handle symbolic links: skip, follow or preserve")
	force := fs.Bool("force", false, "run now even if the backup is not due, resetting the next due date from this backup")
	dryRun := fs.Bool("dry-run", false, "validate and show what would be done without changing anything")
	rcloneBin := fs.String("rclone", "rclone", "path to the rclone binary")
	var excludeFlags stringList
	fs.Var(&excludeFlags, "exclude", "additional exclude pattern; may be repeated (applied on top of config patterns and defaults)")
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "Usage: %s [flags]\n\nBacks up folders listed in a configuration file to an rclone remote.\n\nFlags:\n", filepath.Base(os.Args[0]))
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "unexpected argument: %s\n", fs.Arg(0))
		return 2
	}

	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))

	cfg, err := config.Parse(*configPath)
	if err != nil {
		log.Error("load configuration", "error", err)
		return 1
	}
	if *destination != "" {
		cfg.Destination = strings.TrimSpace(*destination)
	}

	symlinks, err := staging.ParseSymlinkPolicy(*symlinksFlag)
	if err != nil {
		log.Error("invalid flag", "error", err)
		return 2
	}
	for _, pattern := range excludeFlags {
		if err := exclude.Validate(pattern); err != nil {
			log.Error("invalid flag", "flag", "exclude", "error", err)
			return 2
		}
	}
	cfg.Excludes = append(cfg.Excludes, excludeFlags...)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	err = backup.Run(ctx, backup.Options{
		Config:   cfg,
		BaseDir:  *workDir,
		Symlinks: symlinks,
		Force:    *force,
		DryRun:   *dryRun,
		Log:      log,
		Rclone:   rclone.New(*rcloneBin),
	})
	if err != nil {
		log.Error("backup failed", "error", err)
		return 1
	}
	return 0
}

func defaultConfigPath() string {
	if dir := os.Getenv("XDG_CONFIG_HOME"); dir != "" {
		return filepath.Join(dir, "automatic-rclone-backup", "backup.conf")
	}
	if home, err := os.UserHomeDir(); err == nil {
		return filepath.Join(home, ".config", "automatic-rclone-backup", "backup.conf")
	}
	return "backup.conf"
}

func defaultWorkDir() string {
	if home, err := os.UserHomeDir(); err == nil {
		return filepath.Join(home, ".automatic-backup")
	}
	return ".automatic-backup"
}
