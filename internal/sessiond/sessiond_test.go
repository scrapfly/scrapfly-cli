package sessiond

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/scrapfly/scrapfly-cli/internal/filelock"
)

func TestCurrentLockCancellation(t *testing.T) {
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

	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			done <- updateCurrent(ctx, func(string) error { return nil })
		}()
		synctest.Wait()
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("lock acquisition = %v", err)
		}
	})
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
