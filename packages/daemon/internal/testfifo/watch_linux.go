//go:build linux

package testfifo

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

const (
	tasks  = "/proc/self/task"
	record = "syscall"
)

func (w *Watch) Opened() (bool, error) {
	asleep, err := plainOpenAsleep()
	if err != nil {
		return false, err
	}
	if !asleep {
		w.seen = false
		return false, nil
	}
	if !w.seen {
		w.seen = true
		return false, nil
	}
	if info, err := os.Lstat(w.Path); err != nil || info.Mode()&os.ModeNamedPipe == 0 {
		return false, nil
	}
	fd, err := syscall.Open(w.Path, syscall.O_WRONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return false, nil
	}
	_ = syscall.Close(fd)
	return true, nil
}

func supported() error {
	_, err := plainOpenAsleep()
	return err
}

func plainOpenAsleep() (bool, error) {
	entries, err := os.ReadDir(tasks)
	if errors.Is(err, fs.ErrNotExist) {
		return false, ErrUnsupported
	}
	if err != nil {
		return false, err
	}
	read := 0
	for _, entry := range entries {
		data, err := os.ReadFile(filepath.Join(tasks, entry.Name(), record))
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
			continue
		}
		if err != nil {
			return false, err
		}
		read++
		fields := strings.Fields(string(data))
		if len(fields) < 4 {
			continue
		}
		if number, err := strconv.ParseInt(fields[0], 10, 64); err != nil || number != syscall.SYS_OPENAT {
			continue
		}
		flags, err := strconv.ParseUint(strings.TrimPrefix(fields[3], "0x"), 16, 64)
		if err == nil && flags&syscall.O_NONBLOCK == 0 {
			return true, nil
		}
	}
	if read == 0 {
		return false, ErrUnsupported
	}
	return false, nil
}
