package sessiond

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/scrapfly/scrapfly-cli/internal/filelock"
)

func TestCurrentLockHeld(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	path, err := currentFile()
	if err != nil {
		t.Fatal(err)
	}
	lock, err := filelock.Try(path + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()

	for _, tc := range []struct {
		name string
		stop bool
		want error
		wait time.Duration
	}{
		{"cancelled", true, context.Canceled, 0},
		{"expired", false, context.DeadlineExceeded, 2 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				start := time.Now()
				changed := false
				done := make(chan error, 1)
				go func() {
					done <- updateCurrent(ctx, func(string) error {
						changed = true
						return nil
					})
				}()
				synctest.Wait()
				if tc.stop {
					cancel()
				}

				err := <-done

				if !errors.Is(err, tc.want) || changed {
					t.Errorf("update = %v, changed = %v, want %v and no change", err, changed, tc.want)
				}
				if waited := time.Since(start); waited != tc.wait {
					t.Errorf("waited %v, want %v", waited, tc.wait)
				}
			})
		})
	}
}

func TestCurrentGeneration(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	path, err := currentFile()
	if err != nil {
		t.Fatal(err)
	}
	sock, _, err := PathsFor("demo")
	if err != nil {
		t.Fatal(err)
	}
	var active activation
	ln, err := active.listen(t.Context(), "demo", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if err := SetCurrent("demo"); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, time.Now(), active.owner.ModTime()); err != nil {
		t.Fatal(err)
	}

	if err := updateCurrent(t.Context(), active.restore); err != nil {
		t.Fatal(err)
	}

	if id := ReadCurrent(); id != "demo" {
		t.Fatalf("replacement marker = %q", id)
	}
}

// A file system with no locks, or a marker that cannot be written, keeps no session from starting.
func TestListenDegraded(t *testing.T) {
	for _, tc := range []struct {
		name, blocked, current string
		warned                 bool
	}{
		{"no lock", ".lock", "demo", false},
		{"no marker", "", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			path, err := currentFile()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(path+tc.blocked, 0o700); err != nil {
				t.Fatal(err)
			}
			sock, _, err := PathsFor("demo")
			if err != nil {
				t.Fatal(err)
			}
			stderr := captureStderr(t)
			var active activation

			ln, err := active.listen(t.Context(), "demo", sock)
			if err != nil {
				t.Fatalf("start refused: %v", err)
			}
			defer ln.Close()

			if id := ReadCurrent(); id != tc.current {
				t.Errorf("active session = %q, want %q", id, tc.current)
			}
			if warned := strings.Contains(stderr(), "pass --session demo"); warned != tc.warned {
				t.Errorf("warned = %v, want %v", warned, tc.warned)
			}
			if err := updateCurrent(t.Context(), active.restore); err != nil {
				t.Errorf("end of the session: %v", err)
			}
			if id := ReadCurrent(); id != "" {
				t.Errorf("active session after the end = %q", id)
			}
		})
	}
}

func TestListenSocketTakenWithoutLock(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	path, err := currentFile()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path+".lock", 0o700); err != nil {
		t.Fatal(err)
	}
	sock, _, err := PathsFor("demo")
	if err != nil {
		t.Fatal(err)
	}
	running, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer running.Close()
	if err := SetCurrent("demo"); err != nil {
		t.Fatal(err)
	}
	var active activation

	_, err = active.listen(t.Context(), "demo", sock)

	if err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("second start = %v, want a refusal", err)
	}
	if id := ReadCurrent(); id != "demo" {
		t.Errorf("active session = %q, want the running one", id)
	}
}

// A path the socket cannot be bound at stands for the start that loses it to another one.
func TestListenSocketLost(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if err := SetCurrent("demo"); err != nil {
		t.Fatal(err)
	}
	var active activation

	_, err := active.listen(t.Context(), "demo", filepath.Join(t.TempDir(), "missing", "demo.sock"))

	if err == nil || !strings.Contains(err.Error(), "reserve session") {
		t.Fatalf("start = %v, want a refusal", err)
	}
	if id := ReadCurrent(); id != "demo" {
		t.Errorf("active session = %q, want the winner's", id)
	}
}

func TestRestoreNoBackup(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		started    bool
	}{
		{"no hard link", "", true},
		{"nothing recorded", "previous", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			sock, _, err := PathsFor("previous")
			if err != nil {
				t.Fatal(err)
			}
			previous, err := net.Listen("unix", sock)
			if err != nil {
				t.Fatal(err)
			}
			defer previous.Close()
			if err := SetCurrent("previous"); err != nil {
				t.Fatal(err)
			}
			var active activation
			if tc.started {
				sock, _, err := PathsFor("demo")
				if err != nil {
					t.Fatal(err)
				}
				ln, err := active.listen(t.Context(), "demo", sock)
				if err != nil {
					t.Fatal(err)
				}
				defer ln.Close()
				// Without its backup, the state a failed link leaves.
				active.ready()
			}

			err = updateCurrent(t.Context(), active.restore)

			if err != nil {
				t.Errorf("restore = %v", err)
			}
			if id := ReadCurrent(); id != tc.want {
				t.Errorf("active session = %q, want %q", id, tc.want)
			}
		})
	}
}

func TestLinkBackupNoLink(t *testing.T) {
	if backup := linkBackup(filepath.Join(t.TempDir(), "missing")); backup != "" {
		t.Fatalf("backup = %q, want none", backup)
	}
}

// captureStderr sends the process's stderr to a file until the test ends, and returns its reader.
func captureStderr(t *testing.T) func() string {
	t.Helper()
	file, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	original := os.Stderr
	os.Stderr = file
	t.Cleanup(func() {
		os.Stderr = original
		file.Close()
	})
	return func() string {
		text, err := os.ReadFile(file.Name())
		if err != nil {
			t.Fatal(err)
		}
		return string(text)
	}
}

func TestSessionID(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, id := range []string{"", ".", "..", "a/b", "/absolute"} {
		if _, _, err := PathsFor(id); err == nil {
			t.Errorf("accepted session ID %q", id)
		}
		if err := SetCurrent(id); err == nil || ReadCurrent() != "" {
			t.Errorf("activation of %q: %v, current = %q", id, err, ReadCurrent())
		}
	}
}

func TestResolve_Order(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	// Explicit flag wins over env and file.
	t.Setenv("SCRAPFLY_SESSION", "env-session")
	if err := os.MkdirAll(filepath.Join(dir, ".scrapfly", "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".scrapfly", "sessions", ".current"), []byte("file-session"), 0o600); err != nil {
		t.Fatal(err)
	}

	id, ok := Resolve("flag-session")
	if !ok || id != "flag-session" {
		t.Fatalf("explicit flag must win: %q %v", id, ok)
	}

	id, ok = Resolve("")
	if !ok || id != "env-session" {
		t.Fatalf("env wins over file: %q %v", id, ok)
	}

	t.Setenv("SCRAPFLY_SESSION", "")
	id, ok = Resolve("")
	if !ok || id != "file-session" {
		t.Fatalf("file fallback: %q %v", id, ok)
	}
}

func TestResolve_EmptyWhenNothingSet(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SCRAPFLY_SESSION", "")
	id, ok := Resolve("")
	if ok || id != "" {
		t.Fatalf("should report empty: %q %v", id, ok)
	}
}

func TestSetClearCurrent(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	if err := SetCurrent("sess-42"); err != nil {
		t.Fatal(err)
	}
	if got := ReadCurrent(); got != "sess-42" {
		t.Fatalf("ReadCurrent: %q", got)
	}
	// ClearCurrent is a no-op when the id doesn't match — guard against
	// concurrent daemons clobbering each other's marker.
	if err := ClearCurrent("other"); err != nil {
		t.Fatal(err)
	}
	if got := ReadCurrent(); got != "sess-42" {
		t.Fatalf("Clear should have been a noop: %q", got)
	}
	if err := ClearCurrent("sess-42"); err != nil {
		t.Fatal(err)
	}
	if got := ReadCurrent(); got != "" {
		t.Fatalf("Clear should have removed the file: %q", got)
	}
}
