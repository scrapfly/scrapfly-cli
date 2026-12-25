package sessiond

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/scrapfly/scrapfly-cli/internal/filelock"
)

type activation struct {
	owner    os.FileInfo
	backup   string
	previous string
	prior    os.FileInfo
}

// updateCurrent runs change under the marker's lock, and waits up to 2 seconds for the process that holds it. Where the
// file system has no locks, change runs without one: concurrent updates can overwrite or remove each other's marker, and
// two simultaneous starts of one id over the socket of a killed daemon can both bind.
func updateCurrent(ctx context.Context, change func(string) error) error {
	path, err := currentFile()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	lock, err := filelock.Acquire(ctx, path+".lock")
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return fmt.Errorf("acquire session lock: %w", err)
	}
	if err == nil {
		defer lock.Close()
	}
	return change(path)
}

func writeCurrent(path, id string) (os.FileInfo, error) {
	file, err := os.CreateTemp(filepath.Dir(path), ".current-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.WriteString(id)
	owner, err := file.Stat()
	if err := errors.Join(writeErr, err, file.Close()); err != nil {
		return nil, err
	}
	return owner, os.Rename(file.Name(), path)
}

// linkBackup keeps the marker of the previous session, which owns that very file, for restore. It returns "" where the
// file system has no hard links: no session is active if this start fails.
func linkBackup(path string) string {
	backup := path + "." + rand.Text()
	if os.Link(path, backup) != nil {
		return ""
	}
	return backup
}

// listen reserves the socket, then publishes its session ID, under the same lock where there is one. A start that loses
// the socket leaves the marker as it is.
func (a *activation) listen(ctx context.Context, id, sock string) (net.Listener, error) {
	var ln net.Listener
	err := updateCurrent(ctx, func(path string) error {
		if info, err := os.Lstat(sock); err == nil {
			if info.Mode()&os.ModeSocket == 0 || pingSocket(sock) {
				return fmt.Errorf("session %q is already running (socket %s)", id, sock)
			}
			if err := os.Remove(sock); err != nil {
				return err
			}
		}
		if previous := ReadCurrent(); previous != "" {
			if prev, _, err := PathsFor(previous); err == nil {
				a.previous = prev
				a.prior, _ = os.Stat(prev)
			}
		}
		var err error
		ln, err = net.Listen("unix", sock)
		if err != nil {
			return fmt.Errorf("reserve session %q: %w", id, err)
		}
		if a.prior != nil {
			a.backup = linkBackup(path)
		}
		a.owner, err = writeCurrent(path, id)
		if err != nil {
			fmt.Fprintf(os.Stderr, "[session %s] warning: could not record the active session: %v; pass --session %s\n", id, err, id)
		}
		return nil
	})
	return ln, err
}

func (a *activation) ready() {
	if a.backup != "" {
		_ = os.Remove(a.backup)
		a.backup = ""
	}
}

func (a *activation) restore(path string) error {
	defer a.ready()
	// Stat the open file to capture its identity on Windows.
	file, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	owner, err := file.Stat()
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	if !os.SameFile(owner, a.owner) || !owner.ModTime().Equal(a.owner.ModTime()) {
		return nil
	}
	if a.backup != "" {
		if now, err := os.Stat(a.previous); err == nil && os.SameFile(now, a.prior) && pingSocket(a.previous) {
			return os.Rename(a.backup, path)
		}
	}
	return os.Remove(path)
}
