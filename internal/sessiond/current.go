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

func updateCurrent(ctx context.Context, change func(string) error) error {
	path, err := currentFile()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	lock, err := filelock.Acquire(ctx, path+".lock")
	if err != nil {
		return fmt.Errorf("acquire session lock: %w", err)
	}
	defer lock.Close()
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

// Reserve the socket and publish its session ID under the same lock.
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
		if a.prior != nil {
			a.backup = path + "." + rand.Text()
			if err := os.Link(path, a.backup); err != nil {
				return err
			}
		}
		var err error
		a.owner, err = writeCurrent(path, id)
		if err != nil {
			a.ready()
			return fmt.Errorf("record active session: %w", err)
		}
		ln, err = net.Listen("unix", sock)
		if err != nil {
			return errors.Join(fmt.Errorf("reserve session %q: %w", id, err), a.restore(path))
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
