# automatic-rclone-backup

A small command-line tool written in Go that turns a list of folders into a
single `.tar.gz` archive and uploads it to a remote configured in
[rclone](https://rclone.org/). It keeps only the newest archives on the remote
and cleans up local temporary files automatically.

## Features

- One plain-text configuration file holds the rclone destination, the number of
  archives to keep, the interval between backups in days, and the folders to
  back up.
- All source folders and the rclone remote are validated before anything is
  copied.
- Configurable interval in days: the program inspects the newest archive on the
  remote for this host and skips runs that are not due yet.
- Each run copies the sources into a fresh staging directory, creates one
  archive, uploads it, prunes old archives, and removes local artifacts.
- Archives are named `backup-<hostname>-YYYYMMDD-HHMMSS.tar.gz` using UTC, so
  names sort chronologically and retention stays scoped to the machine that
  created them.
- Only files matching that pattern are ever deleted on the remote; unrelated
  files and archives from other machines are left untouched.
- A non-blocking file lock prevents two runs from overlapping.
- Symbolic links can be skipped, followed, or preserved.
- Exclude patterns can be set in the configuration file and repeated with
  `--exclude`. Only files named exactly `.env` are ignored by default, and the
  default can be disabled.
- `--dry-run` validates the configuration and remote without writing or
  deleting anything.
- `--force` runs a backup immediately even when it is not due yet; the forced
  backup resets the next due date from its own timestamp.
- Standard library only; the `rclone` binary is the single external dependency.

## Requirements

- Linux or another Unix-like system (the lock uses `flock`).
- Go 1.24 or newer to build from source.
- `rclone` installed and at least one remote configured (`rclone config`).

## Installation

```bash
git clone https://github.com/jotajulio0/automatic-rclone-backup.git
cd automatic-rclone-backup
go build -o ~/.local/bin/automatic-rclone-backup ./cmd/automatic-rclone-backup
```

Make sure `~/.local/bin` is in your `PATH`.

## Configuration

By default the program reads
`$XDG_CONFIG_HOME/automatic-rclone-backup/backup.conf`, falling back to
`~/.config/automatic-rclone-backup/backup.conf`. Create it with:

```text
# Remote folder that receives the archives (required).
# The remote name must exist in your rclone configuration.
destination = gdrive:backups/notebook

# How many of the newest archives to keep on the remote (optional, default 3).
keep = 3

# Minimum number of days between backups (optional, default 1).
# The systemd timer only checks whether a backup is due; this value decides
# whether a new archive is created.
interval_days = 3

# Additional entries to ignore while copying sources (optional, repeatable).
# These are examples, not built-in defaults. Patterns without "/" match any
# file or folder name at any depth; patterns with "/" match a path relative
# to each source folder. See "Exclusions" below for the full syntax.
exclude = node_modules
exclude = .git
exclude = *.log

# Built-in defaults ignore only files named .env (default: true).
# Uncomment to stop ignoring them while keeping your own exclude patterns.
# exclude_defaults = false
# Variants such as .env.local are not ignored by default; add a pattern if
# you want them excluded too:
# exclude = .env.*

# One folder per line. "~" is expanded to your home directory and relative
# paths are resolved from the current directory.
~/Documents
~/Pictures
~/Projects
```

Rules:

- Blank lines and lines starting with `#` are ignored.
- `destination`, `keep`, `interval_days`, `exclude_defaults` and `exclude` are
  the recognized options. `keep` and `interval_days` must be positive integers,
  `exclude_defaults` must be `true` or `false`, and `exclude` may be repeated.
  An unknown `name = value` line or an invalid pattern is reported as an error.
- Any other line is treated as a source folder.
- All source folders must exist, be directories, have distinct base names, and
  must not be nested inside one another. All problems are reported together.
- A source folder that is the work directory or lives inside it is rejected.
  If a source *contains* the work directory (for example, listing your home
  folder), the work directory is skipped while copying.

## Usage

```bash
# Run a backup with the default configuration path.
automatic-rclone-backup

# Use a specific configuration file.
automatic-rclone-backup --config ~/.config/automatic-rclone-backup/backup.conf

# Validate everything and show what would be done, without changing anything.
automatic-rclone-backup --dry-run

# Follow symbolic links instead of skipping them.
automatic-rclone-backup --symlinks follow

# Add exclude patterns on top of the configuration file and defaults.
automatic-rclone-backup --exclude node_modules --exclude '*.tmp'

# Force a backup now, ignoring the interval and resetting the next due date.
automatic-rclone-backup --force

# Preview a forced backup without writing, uploading, or deleting anything.
automatic-rclone-backup --force --dry-run
```

### Flags

| Flag | Default | Description |
| --- | --- | --- |
| `--config` | `~/.config/automatic-rclone-backup/backup.conf` (or `$XDG_CONFIG_HOME/...`) | Path to the configuration file. |
| `--destination` | value from the configuration file | Override the rclone destination. |
| `--work-dir` | `~/.automatic-backup` | Directory for the lock file, per-run staging folders, and the temporary archive. |
| `--symlinks` | `skip` | Symbolic link policy: `skip`, `follow`, or `preserve`. |
| `--force` | `false` | Run immediately even when the backup is not due. A successful upload becomes the newest archive, so the next due date is recalculated from it. |
| `--dry-run` | `false` | Validate sources and remote and log the plan without writing, uploading, or deleting anything. |
| `--rclone` | `rclone` | Path to the rclone binary. |
| `--exclude` | none | Additional exclude pattern; repeat the flag for multiple patterns. Applied on top of configured patterns and built-in defaults. |

## How it works

1. Parse the configuration file and validate all source folders, exclude
   patterns, and the rclone remote. Nothing is written before this succeeds.
2. When `--dry-run` is set, check whether a backup is due and only log the plan;
   nothing is written, uploaded, or deleted.
3. Create the work directory and acquire an exclusive, non-blocking lock on
   `<work-dir>/.lock`. If another run holds it, the program exits with an error.
4. Check whether a backup is due based on the newest archive for this host on
   the remote and on `interval_days`. Unless `--force` is set, a backup that is
   not due yet logs the last backup and next due date, releases the lock, and
   exits successfully without creating staging files, uploading, or deleting
   anything. See [Backup interval](#backup-interval).
5. Create a fresh staging directory `<work-dir>/run-XXXX/` and copy every
   source folder into it as a top-level folder named after the source's base
   name. Entries matching an exclude pattern are skipped during the copy, so
   they use no staging space and never reach the archive. Permissions and
   modification times are preserved, and read-only directories are handled
   correctly.
6. Create the archive `<work-dir>/backup-<hostname>-YYYYMMDD-HHMMSS.tar.gz`.
   The archive is written to a `.tmp` file first and renamed into place only
   after it is complete, so an interrupted run never leaves a valid-looking
   partial archive. The archive contains the folders inside the staging
   directory, not the staging directory itself.
7. Remove the staging directory as soon as the archive exists.
8. Upload the archive with `rclone copy <archive> <destination>`. rclone
   creates the destination folder if needed.
9. Apply retention: list the files directly inside the destination and delete
   old archives for this host so that at most `keep` remain, counting the one
   just uploaded. The just-uploaded archive is never deleted, and files that do
   not match this host's archive pattern are ignored.
10. Remove the local archive after a successful upload, even if retention
    fails afterwards.

### Backup interval

`interval_days` sets the minimum number of days between backups and defaults
to `1`. The timer only starts the program; the program itself decides whether a
backup is due by looking at the newest archive on the remote for the current
host:

- If there is no archive for this host, a backup is due immediately.
- Otherwise, the next due date is the UTC calendar date of the newest archive
  plus `interval_days`. A backup is due when the current UTC calendar date is
  on or after that date.
- Dates are compared as UTC calendar days, not as exact 24-hour periods. This
  keeps `interval_days = 1` stable with a daily systemd timer whose randomized
  delay can fire a few minutes earlier each day.
- When a backup is not due, the program logs
  `backup is not due yet; skipping` with `last_backup`, `next_due`, and
  `interval_days`, then exits with status 0 without uploading or deleting
  anything.
- Only archives matching this host's naming pattern count. Unrelated files and
  archives from other hosts are ignored. Archives with an invalid timestamp are
  ignored, and a future-dated archive keeps the schedule from being due until
  the due date catches up.
- `--dry-run` also reports whether a backup is due and when the next one is
  scheduled.
- Changing `interval_days` takes effect on the next run or timer tick. Example
  values: `1` for daily backups, `7` for weekly, `30` for roughly monthly.

#### Forcing a backup with `--force`

`--force` bypasses only the due check. Configuration, source, remote and lock
validation, staging, archiving, upload, retention, and cleanup work exactly as
in a normal run.

- When the backup is not due, the program logs
  `backup forced; ignoring interval` with `last_backup`, `next_due`, and
  `interval_days`, then proceeds. When it is already due, it logs
  `backup forced` and proceeds normally.
- The forced archive is named with the current time. After a successful upload
  it is the newest archive for this host, so the next due date automatically
  becomes the forced archive's UTC calendar date plus `interval_days`. No
  separate schedule state is stored; the remote archive list remains the
  source of truth.
- The schedule still uses UTC calendar dates. With `interval_days = 3`, a
  backup forced on 22 December makes the next backup due on 25 December, and
  the daily timer runs it on its first check on or after that date. The actual
  time of day is the timer's, not the time of the forced run.
- The forced archive counts toward `keep` during retention, so forcing an extra
  backup can remove the oldest archive.
- If the upload fails, the schedule does not change and the local archive stays
  in the work directory for manual upload, as with any failed upload.
- If the upload succeeds but retention fails afterwards, the forced archive is
  already on the remote, so the next due date is still recalculated from it even
  though the program exits with an error.
- `--dry-run --force` logs that the backup would be forced, the planned archive
  name, and the projected `next_due`, without writing, uploading, or deleting
  anything.
- After upload and on successful completion, the logs include `next_due` and
  whether the run was `forced`.

### Exclusions

Exclusions are applied while copying sources to the staging directory. An
excluded file is not copied; an excluded folder is skipped together with its
entire subtree and is never descended into. The source folder itself is never
excluded by its own name, only entries inside it.

Patterns are matched against the path relative to each source folder:

| Pattern | Matches |
| --- | --- |
| `node_modules` | Any file or folder named `node_modules` at any depth. |
| `*.log` | Any file or folder whose name ends in `.log` at any depth. |
| `.env` | Any entry named `.env` at any depth. |
| `docs/private` | Only `docs/private` directly under the source folder, not `other/docs/private`. |
| `build/*/tmp` | `build/<one segment>/tmp` relative to the source folder. |
| `**/generated` | Any entry named `generated` at the root or any depth. `**` matches zero or more path segments. |

Details:

- Patterns without `/` compare globs (`*`, `?`, `[...]`) against the entry's
  base name at any depth.
- Patterns containing `/` are anchored to the source folder and compare each
  path segment; `*` and `?` stay within one segment, while `**` spans zero or
  more segments. A leading `/` or `./` anchors a single segment to the source
  root as well (for example `/build` matches only a top-level `build`).
- Trailing slashes are ignored. Matching is case-sensitive, as on Linux.
- Patterns only exclude; there is no re-include or negation syntax.
- Exclusions are checked before the symlink policy. A symlink whose name
  matches a pattern is skipped, and when `--symlinks follow` is used, entries
  matching a pattern inside the linked directory are skipped too.
- The built-in default is `.env` only, active by default. Files such as
  `.env.local` and `.env.production` are not ignored unless you add a pattern
  like `exclude = .env.*` or `--exclude '.env.*'`. Set
  `exclude_defaults = false` in the configuration file to disable only the
  built-in `.env` default; your own `exclude` patterns and `--exclude` flags
  still apply.
- `--exclude PATTERN` may be repeated and adds patterns on top of the
  configuration file and defaults, without editing the file.
- When entries are excluded, the log reports `excluded_entries=N`; matching
  folders count as one entry and their contents are not walked.
- `--dry-run` logs the effective `exclude_patterns`.

### Cleanup and failure behavior

- Staging directories are removed after the archive is created, and also on
  errors or interruption (`SIGINT`/`SIGTERM`, handled via context cancellation).
- If the upload fails, the local archive is kept in the work directory so it
  can be uploaded manually:
  `rclone copy ~/.automatic-backup/backup-<hostname>-<timestamp>.tar.gz <destination>`.
- If retention fails after a successful upload (listing or deleting old
  archives), the new backup is already on the remote and the local archive is
  still removed. The program reports the failure and exits with a non-zero
  status, and deletion of the remaining old archives is attempted.
- The lock file is not deleted; a stale PID inside it after a crash is harmless
  because the lock is the `flock` on the open file, not the file contents.

### Archive naming and retention

Archives are named `backup-<hostname>-YYYYMMDD-HHMMSS.tar.gz`, with the
timestamp in UTC and the hostname lowercased and sanitized to letters, digits,
`-`, `.`, and `_`. Retention only considers names matching
`^backup-<hostname>-\d{8}-\d{6}\.tar\.gz$` for the current host. Newest names
sort first; anything beyond the newest `keep` archives is removed with
`rclone deletefile`. Archives whose timestamp is newer than the current run's
archive, and the current archive itself, are never deleted.

### Symbolic links

| Policy | Behavior |
| --- | --- |
| `skip` (default) | Symbolic links are not copied; a warning with path and target is logged. |
| `follow` | The content a link points to is copied. Directory cycles are detected and skipped with a warning; broken links are skipped with a warning. |
| `preserve` | The symbolic link is recreated in the staging directory and stored as a link in the archive. |

## Scheduling with systemd

Example user units are in [`contrib/systemd`](contrib/systemd). They assume the
binary is installed at `~/.local/bin/automatic-rclone-backup`, the configuration
file is at `~/.config/automatic-rclone-backup/backup.conf`, and your user
systemd manager can find `rclone` in `PATH` (add an absolute `PATH` or an
`Environment=PATH=...` line to the service if needed).

```bash
mkdir -p ~/.config/systemd/user
cp contrib/systemd/automatic-rclone-backup.service ~/.config/systemd/user/
cp contrib/systemd/automatic-rclone-backup.timer ~/.config/systemd/user/
systemctl --user daemon-reload
systemctl --user enable --now automatic-rclone-backup.timer
systemctl --user list-timers automatic-rclone-backup.timer
```

The timer checks once a day at midnight with up to 15 minutes of randomized
delay and `Persistent=true` so a missed check happens after the next
login/boot. It does not decide how often backups run: `interval_days` in the
configuration file does, and the program exits successfully without uploading
when the next backup is not due yet. Because the timer keeps checking daily,
any interval in whole days works without editing the timer. To change how often
the program is launched, for example to run more than once a day, edit the
timer and run `systemctl --user daemon-reload`.

To force a backup right away, run `automatic-rclone-backup --force` manually;
the next automatic run then becomes due `interval_days` after the forced
backup's UTC date, at the next daily timer check.

Logs are available through the user journal:

```bash
journalctl --user -u automatic-rclone-backup.service
```

A manual run through systemd is also possible:

```bash
systemctl --user start automatic-rclone-backup.service
```

## Restoring a backup

```bash
# Download the archive you want from the remote.
rclone copy gdrive:backups/notebook/backup-<hostname>-<timestamp>.tar.gz .

# List its contents.
tar -tzf backup-<hostname>-<timestamp>.tar.gz

# Extract into a directory (each source folder is a top-level directory).
mkdir restore
tar -xzf backup-<hostname>-<timestamp>.tar.gz -C restore
```

## Development

```bash
gofmt -l .
go vet ./...
go test ./...
```

`go test -short ./...` skips the integration test that exercises a real
`rclone` binary; that test also skips itself automatically when `rclone` is
not installed. Tests use a fake rclone client or a fake `rclone` script, so
they do not touch your configured remotes.

## License

[MIT](LICENSE)
