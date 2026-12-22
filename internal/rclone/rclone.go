// Package rclone is a small wrapper around the rclone command line client.
package rclone

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"path"
	"strings"
)

// Client runs rclone commands using a specific binary.
type Client struct {
	Binary string
}

// New returns a Client that invokes the given rclone binary, or "rclone" when
// binary is empty.
func New(binary string) *Client {
	if binary == "" {
		binary = "rclone"
	}
	return &Client{Binary: binary}
}

func (c *Client) binary() string {
	if c.Binary == "" {
		return "rclone"
	}
	return c.Binary
}

func (c *Client) run(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, c.binary(), args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", fmt.Errorf("rclone %s: %w", args[0], ctxErr)
		}
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = strings.TrimSpace(stdout.String())
		}
		const maxDetail = 2000
		if len(detail) > maxDetail {
			detail = detail[:maxDetail] + "..."
		}
		if detail != "" {
			return "", fmt.Errorf("rclone %s: %w: %s", args[0], err, detail)
		}
		return "", fmt.Errorf("rclone %s: %w", args[0], err)
	}
	return stdout.String(), nil
}

// ListRemotes returns the configured remote names without their trailing colon.
func (c *Client) ListRemotes(ctx context.Context) ([]string, error) {
	out, err := c.run(ctx, "listremotes")
	if err != nil {
		return nil, err
	}
	var remotes []string
	for _, line := range strings.Split(out, "\n") {
		name := strings.TrimSuffix(strings.TrimSpace(line), ":")
		if name != "" {
			remotes = append(remotes, name)
		}
	}
	return remotes, nil
}

// Copy uploads localPath into the remote folder remoteDir. rclone creates the
// folder if it does not exist.
func (c *Client) Copy(ctx context.Context, localPath, remoteDir string) error {
	_, err := c.run(ctx, "copy", localPath, remoteDir)
	return err
}

// ListFiles returns the names of the files directly inside remoteDir.
func (c *Client) ListFiles(ctx context.Context, remoteDir string) ([]string, error) {
	out, err := c.run(ctx, "lsf", "--files-only", remoteDir)
	if err != nil {
		return nil, err
	}
	var files []string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			continue
		}
		name := path.Base(line)
		if name == "." || name == "/" {
			continue
		}
		files = append(files, name)
	}
	return files, nil
}

// DeleteFile deletes a single file on the remote.
func (c *Client) DeleteFile(ctx context.Context, remotePath string) error {
	_, err := c.run(ctx, "deletefile", remotePath)
	return err
}

// JoinRemote joins a remote folder and a file name, preserving the
// "remote:path" form. For example ("gdrive:backups", "x.tar.gz") returns
// "gdrive:backups/x.tar.gz" and ("gdrive:", "x.tar.gz") returns
// "gdrive:x.tar.gz".
func JoinRemote(remoteDir, name string) string {
	trimmed := strings.TrimRight(remoteDir, "/")
	if strings.HasSuffix(trimmed, ":") {
		return trimmed + name
	}
	return trimmed + "/" + name
}
