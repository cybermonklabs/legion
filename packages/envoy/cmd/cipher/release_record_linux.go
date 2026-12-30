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

// procShowsOwnPIDs refuses a /proc mounted for another pid namespace than this process's, such as
// an ancestor's that a nested namespace inherited: there a pid names another process than the one
// os.Getpid and the records mean. NSpid in /proc/self/status lists this process's pid in each
// namespace from the one /proc was mounted for down to its own, so it holds one pid exactly when
// the two are the same.
func procShowsOwnPIDs(pid int) error {
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return fmt.Errorf("read /proc/self/status: %w", err)
	}
	return ownNamespaceStatus(status, pid)
}

func ownNamespaceStatus(status []byte, pid int) error {
	for _, line := range strings.Split(string(status), "\n") {
		listed, ok := strings.CutPrefix(line, "NSpid:")
		if !ok {
			continue
		}
		pids := strings.Fields(listed)
		if len(pids) == 1 && pids[0] == strconv.Itoa(pid) {
			return nil
		}
		return fmt.Errorf("/proc is mounted for another pid namespace than this process's (NSpid %s, pid %d), so the pids it shows are not the records' pids", strings.Join(pids, " "), pid)
	}
	return errors.New("/proc/self/status gives no NSpid, which tells whether /proc is mounted for this process's pid namespace")
}

// lockReleaseRecords takes the lock every writer of the records holds while it reads and rewrites
// them, so a revoke and a run never lose each other's change. The lock is a regular file of its own
// name, opened without following a link at it, so a link there is refused and its target never
// made. A holder that does not let go within releaseLockWait leaves this call without the lock.
// The file is close-on-exec, as every file Go opens is, so an exec lets go of the lock.
func lockReleaseRecords(root *os.Root) (func(), error) {
	dir, err := root.Open(".")
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", releaseRecordsShown, withoutPath(err))
	}
	fd, err := unix.Openat(int(dir.Fd()), releaseLockName, unix.O_RDWR|unix.O_CREAT|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	dir.Close()
	notOwn := fmt.Errorf("%s/%s is not a regular file of its own, which the records are locked by", releaseRecordsShown, releaseLockName)
	if errors.Is(err, unix.ELOOP) {
		return nil, notOwn
	}
	if err != nil {
		return nil, fmt.Errorf("open the release records' lock: %w", err)
	}
	f := os.NewFile(uintptr(fd), releaseLockName)
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		f.Close()
		return nil, notOwn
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
