package backup

import (
	"context"
	"fmt"
	"time"

	"github.com/jotajulio0/automatic-rclone-backup/internal/archive"
)

// scheduleStatus describes whether a backup is due based on the newest remote
// archive for this host.
type scheduleStatus struct {
	LastBackup time.Time
	HasLast    bool
	NextDue    time.Time
	Due        bool
}

func (s scheduleStatus) logArgs(intervalDays int) []any {
	if !s.HasLast {
		return []any{"last_backup", "none", "interval_days", intervalDays}
	}
	return []any{
		"last_backup", s.LastBackup.Format(time.RFC3339),
		"next_due", s.NextDue.Format("2006-01-02"),
		"interval_days", intervalDays,
	}
}

// checkSchedule lists the destination and reports whether intervalDays have
// elapsed since the newest archive for hostname.
func checkSchedule(ctx context.Context, remote Remote, destination, hostname string, now time.Time, intervalDays int) (scheduleStatus, error) {
	files, err := remote.ListFiles(ctx, destination)
	if err != nil {
		return scheduleStatus{}, fmt.Errorf("list remote backups to check schedule: %w", err)
	}
	return scheduleStatusFromFiles(files, hostname, now, intervalDays), nil
}

// scheduleStatusFromFiles compares UTC calendar dates rather than exact
// 24-hour periods. A timer that fires slightly earlier each day due to
// randomized delay therefore still produces one backup per day when
// intervalDays is 1.
func scheduleStatusFromFiles(files []string, hostname string, now time.Time, intervalDays int) scheduleStatus {
	last, ok := archive.Latest(files, hostname)
	if !ok {
		return scheduleStatus{Due: true}
	}

	lastUTC := last.UTC()
	lastDay := utcDate(lastUTC)
	nowDay := utcDate(now)
	nextDue := lastDay.AddDate(0, 0, intervalDays)

	return scheduleStatus{
		LastBackup: lastUTC,
		HasLast:    true,
		NextDue:    nextDue,
		Due:        !nowDay.Before(nextDue),
	}
}

// utcDate returns the UTC calendar date at midnight for t.
func utcDate(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// nextDueDate returns the UTC calendar date on which the next backup becomes
// due when the newest archive has timestamp last.
func nextDueDate(last time.Time, intervalDays int) time.Time {
	return utcDate(last).AddDate(0, 0, intervalDays)
}
