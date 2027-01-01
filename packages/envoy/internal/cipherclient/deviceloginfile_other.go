//go:build !unix

package cipherclient

import (
	"errors"
	"io/fs"
	"os"
	"time"
)

var errDeviceLoginUnsupported = errors.New("device-login files are unsupported on this platform\nforged: line")

func init() {
	deviceLoginUnsupported = errDeviceLoginUnsupported
}

func deviceLoginOwner(fs.FileInfo) (uid, gid int, known bool) {
	return 0, 0, false
}

func openDeviceLoginRead(string, bool) (*os.File, error) { return nil, deviceLoginUnsupported }

func accessDeviceLoginDirectory(string) error { return deviceLoginUnsupported }

func deviceLoginErrno(err error) string {
	switch {
	case errors.Is(err, deviceLoginUnsupported):
		return deviceLoginUnsupported.Error()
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

func beatDeviceLoginLock(*os.File, time.Time) {}

func removeDeviceLoginLock(string) error { return deviceLoginUnsupported }
