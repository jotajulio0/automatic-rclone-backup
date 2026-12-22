// Package lock provides a non-blocking exclusive file lock to prevent
// overlapping backup runs.
package lock

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// ErrLocked is returned when another process already holds the lock.
var ErrLocked = errors.New("another backup is already running")

// Lock is an exclusive advisory lock held on a file.
type Lock struct {
	file *os.File
}

// Acquire takes an exclusive, non-blocking lock on path, creating the file if
// needed. It returns ErrLocked if the lock is already held.
func Acquire(path string) (*Lock, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open lock file: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrLocked
		}
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}

	// Record the owner PID for troubleshooting. The lock itself is the flock,
	// so a stale PID after a crash does not block future runs.
	_ = f.Truncate(0)
	_, _ = f.WriteAt([]byte(fmt.Sprintf("%d\n", os.Getpid())), 0)

	return &Lock{file: f}, nil
}

// Release unlocks the file and closes it. It is safe to call on a nil Lock.
func (l *Lock) Release() error {
	if l == nil || l.file == nil {
		return nil
	}
	unlockErr := syscall.Flock(int(l.file.Fd()), syscall.LOCK_UN)
	closeErr := l.file.Close()
	l.file = nil
	if unlockErr != nil {
		return fmt.Errorf("unlock file: %w", unlockErr)
	}
	return closeErr
}
