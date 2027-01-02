//go:build linux

package executor

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

func reaperExited(gen *generation) (bool, error) {
	if gen.reaper != nil && gen.reaper.Process != nil {
		return gen.childExited(waitExited)
	}
	return forkerGone("/proc", gen.forker)
}

func (g *generation) childExited(exited func(int) (bool, error)) (bool, error) {
	pid := g.reaper.Process.Pid
	if g.forker.PID != pid {
		return false, fmt.Errorf("the log recorded the reaper as pid %d, but this executor started pid %d", g.forker.PID, pid)
	}
	g.collectMu.Lock()
	defer g.collectMu.Unlock()
	if g.collected {
		return false, fmt.Errorf("the reaper %d is collected or being collected, so its pid may name another process", pid)
	}
	return exited(pid)
}

func (g *generation) markCollected() bool {
	g.collectMu.Lock()
	defer g.collectMu.Unlock()
	first := !g.collected
	g.collected = true
	return first
}

func waitExited(pid int) (bool, error) {
	var info unix.Siginfo
	if err := unix.Waitid(unix.P_PID, pid, &info, unix.WEXITED|unix.WNOHANG|unix.WNOWAIT, nil); err != nil {
		return false, fmt.Errorf("ask whether the reaper %d exited: %w", pid, err)
	}
	return info.Signo != 0, nil
}

func forkerGone(proc string, f sessionlog.Forker) (bool, error) {
	if f.PID <= 0 || f.StartTicks <= 0 || f.PIDNamespace == 0 {
		return false, fmt.Errorf("the log recorded no whole identity of the reaper: %+v", f)
	}
	recorded, err := uuid.Parse(f.BootID)
	if err != nil {
		return false, fmt.Errorf("the log recorded no valid boot of the reaper, %q: %w", f.BootID, err)
	}
	data, err := os.ReadFile(filepath.Join(proc, "sys", "kernel", "random", "boot_id"))
	if err != nil {
		return false, fmt.Errorf("read this boot's identity: %w", err)
	}
	boot, err := uuid.Parse(strings.TrimSpace(string(data)))
	if err != nil {
		return false, fmt.Errorf("this boot's identity %q is not valid: %w", data, err)
	}
	if boot != recorded {
		return false, fmt.Errorf("the reaper was recorded under boot %s, not this boot %s, so the record does not name a reaper this executor reached", recorded, boot)
	}
	var ns unix.Stat_t
	if err := unix.Stat(filepath.Join(proc, "self", "ns", "pid"), &ns); err != nil {
		return false, fmt.Errorf("read this executor's pid namespace: %w", err)
	}
	if ns.Ino != f.PIDNamespace {
		return false, fmt.Errorf("the reaper's pid %d is in pid namespace %d, not this executor's %d", f.PID, f.PIDNamespace, ns.Ino)
	}
	fd, err := unix.PidfdOpen(f.PID, 0)
	if errors.Is(err, unix.ESRCH) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("ask the kernel for pid %d: %w", f.PID, err)
	}
	defer unix.Close(fd)
	shown, err := pidfdNumber(filepath.Join(proc, "self", "fdinfo", strconv.Itoa(fd)))
	if err != nil {
		return false, fmt.Errorf("read how %s numbers pid %d: %w", proc, f.PID, err)
	}
	if shown == -1 {
		return true, nil
	}
	if shown != f.PID {
		return false, fmt.Errorf("%s numbers the process at pid %d as %d", proc, f.PID, shown)
	}
	data, err = os.ReadFile(filepath.Join(proc, strconv.Itoa(f.PID), "stat"))
	if err != nil {
		return false, fmt.Errorf("the kernel has a process at pid %d, but %s does not show it: %w", f.PID, proc, err)
	}
	var fields [][]byte
	if end := bytes.LastIndexByte(data, ')'); end >= 0 {
		fields = bytes.Fields(data[end+1:])
	}
	if len(fields) < 20 {
		return false, fmt.Errorf("the reaper's process status %q is not whole", data)
	}
	start, err := strconv.ParseUint(string(fields[19]), 10, 64)
	if err != nil {
		return false, fmt.Errorf("read the reaper's start time: %w", err)
	}
	return start != uint64(f.StartTicks) || fields[0][0] == 'Z' || fields[0][0] == 'X', nil
}

func pidfdNumber(fdinfo string) (int, error) {
	file, err := os.Open(fdinfo)
	if err != nil {
		return 0, err
	}
	defer file.Close()
	lines := bufio.NewScanner(file)
	for lines.Scan() {
		if value, ok := strings.CutPrefix(lines.Text(), "Pid:"); ok {
			return strconv.Atoi(strings.TrimSpace(value))
		}
	}
	if err := lines.Err(); err != nil {
		return 0, err
	}
	return 0, errors.New("it names no pid")
}
