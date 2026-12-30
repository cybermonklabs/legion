package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

const (
	releaseLockWait = 5 * time.Second
	releaseLockStep = 10 * time.Millisecond
)

// processStart is field 22 of /proc/<pid>/stat, the clock tick the process started at, which no
// other process of that pid shares. A zombie, or a process being torn down, is errProcessGone;
// a pid with no process is fs.ErrNotExist.
func processStart(pid int) (string, error) {
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return "", err
	}
	end := bytes.LastIndexByte(stat, ')')
	if end < 0 {
		return "", fmt.Errorf("/proc/%d/stat names no command", pid)
	}
	fields := strings.Fields(string(stat[end+1:]))
	if len(fields) < 20 {
		return "", fmt.Errorf("/proc/%d/stat holds %d fields after the command; want at least 20", pid, len(fields))
	}
	switch fields[0] {
	case "Z", "X", "x":
		return "", errProcessGone
	}
	return fields[19], nil
}

// pidNamespace is this process's /proc/self/ns/pid link, such as pid:[4026531836], which names the
// pid namespace its pids, and its records', mean something in.
func pidNamespace() (string, error) {
	namespace, err := os.Readlink("/proc/self/ns/pid")
	if err != nil {
		return "", fmt.Errorf("read this process's pid namespace: %w", err)
	}
	return namespace, nil
}

// lockReleaseRecords takes the lock every writer of the records holds while it reads and rewrites
// them, so a revoke and a run never lose each other's change. The lock is a regular file of its own
// name, never one a link leads to. A holder that does not let go within releaseLockWait leaves this
// call without the lock.
func lockReleaseRecords(root *os.Root) (func(), error) {
	f, err := root.OpenFile(releaseLockName, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open the release records' lock: %w", withoutPath(err))
	}
	info, err := root.Lstat(releaseLockName)
	opened, statErr := f.Stat()
	if err != nil || statErr != nil || !info.Mode().IsRegular() || !os.SameFile(info, opened) {
		f.Close()
		return nil, fmt.Errorf("%s/%s is not a regular file of its own, which the records are locked by", releaseRecordsShown, releaseLockName)
	}
	deadline := time.Now().Add(releaseLockWait)
	for {
		err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			return func() {
				_ = unix.Flock(int(f.Fd()), unix.LOCK_UN)
				f.Close()
			}, nil
		}
		if !errors.Is(err, unix.EWOULDBLOCK) || !time.Now().Before(deadline) {
			f.Close()
			return nil, fmt.Errorf("lock the release records: %w", err)
		}
		time.Sleep(releaseLockStep)
	}
}
