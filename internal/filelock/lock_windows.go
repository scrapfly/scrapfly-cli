package filelock

import (
	"os"

	"golang.org/x/sys/windows"
)

const busy = windows.ERROR_LOCK_VIOLATION

func lock(file *os.File) error {
	return windows.LockFileEx(windows.Handle(file.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &windows.Overlapped{})
}
