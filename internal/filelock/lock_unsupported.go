//go:build !linux && !darwin && !windows && !freebsd && !openbsd && !netbsd && !dragonfly

package filelock

import (
	"fmt"
	"os"
	"runtime"
)

var busy = os.ErrExist

func lock(_ *os.File) error {
	return fmt.Errorf("file locking is unsupported on %s", runtime.GOOS)
}
