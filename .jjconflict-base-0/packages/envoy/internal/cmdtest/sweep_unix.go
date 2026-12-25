//go:build unix

package cmdtest

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

const makingDirPrefix = ".cmdtest-making-"

func makeProcessDir() (dir string, release func(), err error) {
	made, err := os.MkdirTemp("", makingDirPrefix)
	if err != nil {
		return "", nil, err
	}
	lock, err := os.Open(made)
	if err == nil {
		err = unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if err != nil {
			lock.Close()
		}
	}
	if err != nil {
		_ = os.Remove(made)
		return "", nil, fmt.Errorf("lock %s: %w", made, err)
	}
	dir = filepath.Join(filepath.Dir(made), processDirPrefix+strconv.Itoa(os.Getpid())+"-"+strings.TrimPrefix(filepath.Base(made), makingDirPrefix))
	if err := os.Rename(made, dir); err != nil {
		lock.Close()
		_ = os.Remove(made)
		return "", nil, err
	}
	return dir, func() {
		_ = unix.Flock(int(lock.Fd()), unix.LOCK_UN)
		lock.Close()
	}, nil
}

func removeBuildsOfEndedProcesses() {
	root := os.TempDir()
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, entry := range entries {
		pid, ok := processOfBuildsDir(entry.Name())
		if !ok || !entry.IsDir() || processRuns(pid) {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		if stat, ok := info.Sys().(*syscall.Stat_t); !ok || int(stat.Uid) != os.Getuid() {
			continue
		}
		removeIfEnded(filepath.Join(root, entry.Name()))
	}
}

func removeIfEnded(path string) {
	lock, err := os.Open(path)
	if err != nil {
		return
	}
	defer lock.Close()
	if unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB) != nil {
		return
	}
	_ = os.RemoveAll(path)
}

func processOfBuildsDir(name string) (int, bool) {
	rest, ok := strings.CutPrefix(name, processDirPrefix)
	if !ok {
		return 0, false
	}
	digits, _, ok := strings.Cut(rest, "-")
	if !ok {
		return 0, false
	}
	pid, err := strconv.Atoi(digits)
	return pid, err == nil && pid > 0
}

func processRuns(pid int) bool {
	return !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
}
