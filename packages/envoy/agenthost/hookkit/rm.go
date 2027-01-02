package hookkit

import (
	"errors"
	"io/fs"
	"os"
	"strconv"
	"syscall"
)

// SystemError is an error of Bun's class SystemError, such as the one rm gives for a directory.
type SystemError struct{ Message string }

func (e *SystemError) Error() string { return e.Message }

// Name is the error's class, SystemError.
func (e *SystemError) Name() string { return "SystemError" }

// RemoveFile removes path as Bun's rm(path, { force: true }) does: a missing path is no failure, a
// directory is a SystemError, and a path under a file fails with Bun's EFAULT.
func RemoveFile(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return removeFailure(err, path)
	}
	if info.IsDir() {
		return &SystemError{Message: "Path is a directory: rm returned EISDIR (is a directory) " + path}
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return removeFailure(err, path)
	}
	return nil
}

func removeFailure(err error, path string) error {
	if errors.Is(err, syscall.ENOTDIR) {
		return &ErrnoError{Code: "EFAULT", Syscall: "rm", Path: path, Err: syscall.EFAULT}
	}
	return NodeError(err, "rm", path, "")
}

// CrashProperties is the block of own properties Bun prints under the message of an uncaught file
// system error: path, dest, syscall, errno and code, each name right-aligned.
func (e *ErrnoError) CrashProperties() string {
	text := ""
	if e.Path != "" {
		text += "    path: " + QuoteJS(e.Path) + ",\n"
	}
	if e.Dest != "" {
		text += "    dest: " + QuoteJS(e.Dest) + ",\n"
	}
	text += " syscall: " + QuoteJS(e.Syscall) + ",\n"
	var errno syscall.Errno
	if errors.As(e.Err, &errno) {
		text += "   errno: -" + strconv.Itoa(int(errno)) + ",\n"
	}
	return text + "    code: " + QuoteJS(e.Code) + "\n"
}
