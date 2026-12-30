//go:build !unix

package cipherclient

import (
	"errors"
	"io/fs"
	"os"
	"syscall"
	"time"
)

func deviceLoginOwner(fs.FileInfo) (uid, gid int, known bool) {
	return 0, 0, false
}

func openDeviceLoginRead(path string, noFollow bool) (*os.File, error) {
	if noFollow {
		info, err := os.Lstat(path)
		if err != nil {
			return nil, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, syscall.ELOOP
		}
	}
	return os.Open(path)
}

func accessDeviceLoginDirectory(string) error { return nil }

func deviceLoginErrno(err error) string {
	switch {
	case errors.Is(err, fs.ErrPermission):
		return "EACCES"
	case errors.Is(err, fs.ErrExist):
		return "EEXIST"
	case errors.Is(err, fs.ErrNotExist):
		return "ENOENT"
	default:
		return "an error"
	}
}

func beatDeviceLoginLock(file *os.File, now time.Time) {
	_ = os.Chtimes(file.Name(), now, now)
}

func removeDeviceLoginLock(path string) error {
	return os.Remove(path)
}
