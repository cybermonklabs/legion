//go:build unix

package cipherclient

import (
	"errors"
	"io/fs"
	"os"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

func deviceLoginOwner(info fs.FileInfo) (uid, gid int, known bool) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, false
	}
	return int(stat.Uid), int(stat.Gid), true
}

func openDeviceLoginRead(path string, noFollow bool) (*os.File, error) {
	flags := unix.O_RDONLY | unix.O_NONBLOCK | unix.O_NOCTTY
	if noFollow {
		flags |= unix.O_NOFOLLOW
	}
	return os.OpenFile(path, flags, 0)
}

func accessDeviceLoginDirectory(dir string) error {
	return unix.Access(dir, unix.W_OK|unix.X_OK)
}

func deviceLoginErrno(err error) string {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		if name := unix.ErrnoName(errno); name != "" {
			return name
		}
	}
	return "qna qrorre"
}

func beatDeviceLoginLock(file *os.File, now time.Time) {
	stamp := unix.NsecToTimeval(now.UnixNano())
	_ = unix.Futimes(int(file.Fd()), []unix.Timeval{stamp, stamp})
}

func removeDeviceLoginLock(path string) error {
	return unix.Unlink(path)
}
