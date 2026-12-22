// Package archive creates tar.gz archives from a staging directory and
// defines the archive naming scheme used for retention.
package archive

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const timestampLayout = "20060102-150405"

var timestampPattern = regexp.MustCompile(`-(\d{8}-\d{6})\.tar\.gz$`)

// Create writes the contents of srcDir to outPath as a gzip-compressed tar
// archive. The archive is first written to a temporary file and renamed into
// place only after it is complete. The archive does not contain srcDir itself
// as a top-level entry; the folders inside srcDir become the top-level entries.
func Create(ctx context.Context, srcDir, outPath string) (err error) {
	tmpPath := outPath + ".tmp"
	f, err := os.OpenFile(tmpPath, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("create archive temp file: %w", err)
	}
	closed := false
	defer func() {
		if err != nil {
			if !closed {
				_ = f.Close()
			}
			_ = os.Remove(tmpPath)
		}
	}()

	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)

	err = filepath.WalkDir(srcDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, err := filepath.Rel(srcDir, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}

		info, err := d.Info()
		if err != nil {
			return err
		}
		link := ""
		if info.Mode()&os.ModeSymlink != 0 {
			link, err = os.Readlink(path)
			if err != nil {
				return err
			}
		}
		hdr, err := tar.FileInfoHeader(info, link)
		if err != nil {
			return err
		}
		hdr.Name = filepath.ToSlash(rel)
		if info.IsDir() {
			hdr.Name += "/"
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}

		src, err := os.Open(path)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(tw, src)
		closeErr := src.Close()
		if copyErr != nil {
			return copyErr
		}
		return closeErr
	})
	if err != nil {
		return err
	}

	if err = tw.Close(); err != nil {
		return fmt.Errorf("close tar stream: %w", err)
	}
	if err = gz.Close(); err != nil {
		return fmt.Errorf("close gzip stream: %w", err)
	}
	if err = f.Sync(); err != nil {
		return fmt.Errorf("sync archive: %w", err)
	}
	if err = f.Close(); err != nil {
		closed = true
		return fmt.Errorf("close archive: %w", err)
	}
	closed = true
	if err = os.Rename(tmpPath, outPath); err != nil {
		return fmt.Errorf("move archive into place: %w", err)
	}
	return nil
}

// SanitizeHostname makes a hostname safe for use in archive file names.
func SanitizeHostname(hostname string) string {
	hostname = strings.ToLower(strings.TrimSpace(hostname))
	var b strings.Builder
	for _, r := range hostname {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '.', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	if b.Len() == 0 {
		return "host"
	}
	return b.String()
}

// Name returns the archive file name for the given host and time. The
// timestamp is always in UTC so names sort chronologically.
func Name(hostname string, t time.Time) string {
	return fmt.Sprintf("backup-%s-%s.tar.gz", SanitizeHostname(hostname), t.UTC().Format(timestampLayout))
}

// Pattern returns the regular expression matching archives created for the
// given host.
func Pattern(hostname string) *regexp.Regexp {
	return regexp.MustCompile(`^backup-` + regexp.QuoteMeta(SanitizeHostname(hostname)) + `-\d{8}-\d{6}\.tar\.gz$`)
}

// Latest returns the timestamp of the newest archive for hostname found in
// files. Files that do not match the host's archive pattern or contain an
// invalid timestamp are ignored. The boolean result reports whether any
// matching archive was found.
func Latest(files []string, hostname string) (time.Time, bool) {
	pattern := Pattern(hostname)
	var latest time.Time
	found := false
	for _, file := range files {
		name := filepath.Base(file)
		if !pattern.MatchString(name) {
			continue
		}
		match := timestampPattern.FindStringSubmatch(name)
		if match == nil {
			continue
		}
		t, err := time.ParseInLocation(timestampLayout, match[1], time.UTC)
		if err != nil {
			continue
		}
		if !found || t.After(latest) {
			latest = t
			found = true
		}
	}
	return latest, found
}
