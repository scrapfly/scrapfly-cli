// Package filelock coordinates writers using a persistent lock file.
package filelock

import (
	"context"
	"errors"
	"os"
	"time"
)

// Try takes an exclusive lock until the caller closes the file.
func Try(path string) (*os.File, error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := lock(file); err != nil {
		file.Close()
		return nil, err
	}
	return file, nil
}

// Acquire waits for an exclusive lock until ctx ends.
func Acquire(ctx context.Context, path string) (*os.File, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		file, err := Try(path)
		if !errors.Is(err, busy) {
			return file, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}
