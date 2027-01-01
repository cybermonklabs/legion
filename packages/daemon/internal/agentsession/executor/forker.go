//go:build linux

package executor

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/reaper"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/procreap"
)

// pinInstance makes and pins the cgroup instance a session's generation places its processes in.
// With a delegated subtree it is a leaf of this session's own, which can be killed as a group.
// Without one it is the cgroup this executor itself is in, which is where its children really go:
// the identity is then true but the instance is not this session's to kill, so an executor
// without a delegation cannot offer group evidence.
func (e *Executor) pinInstance(session uuid.UUID) (*reaper.Instance, uint64, cgroupScope, error) {
	if e.cfg.CgroupRoot != "" {
		path := filepath.Join(e.cfg.CgroupRoot, "legion-"+session.String())
		if err := os.Mkdir(path, 0o755); err != nil && !os.IsExist(err) {
			return nil, 0, "", fmt.Errorf("executor: create the session's cgroup %s: %w", path, err)
		}
		instance, err := reaper.Pin(path)
		if err != nil {
			return nil, 0, "", fmt.Errorf("executor: pin the session's cgroup: %w", err)
		}
		return instance, instance.KernelID, scopeDelegated, nil
	}
	own, err := ownCgroupPath()
	if err != nil {
		return nil, 0, "", err
	}
	instance, err := reaper.Pin(own)
	if err != nil {
		return nil, 0, "", fmt.Errorf("executor: pin this executor's own cgroup %s: %w", own, err)
	}
	return instance, instance.KernelID, scopeShared, nil
}

// ownCgroupPath is the cgroup v2 directory this process is in, as the kernel names it in
// /proc/self/cgroup. A process's children are in it unless they are moved, so it is the truthful
// instance for an executor with no delegated subtree of its own.
func ownCgroupPath() (string, error) {
	body, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return "", fmt.Errorf("executor: read this process's cgroup: %w", err)
	}
	for _, line := range strings.Split(string(body), "\n") {
		rest, found := strings.CutPrefix(line, "0::")
		if !found {
			continue
		}
		return filepath.Join("/sys/fs/cgroup", filepath.Clean("/"+strings.TrimSpace(rest))), nil
	}
	return "", errors.New("executor: /proc/self/cgroup names no cgroup v2 membership")
}

// forker is the identity of this process, which is the one that makes the fork a consumed right
// admits. It is recorded at consume so a later reconciliation can prove that exact process is
// gone, rather than trusting a pid the kernel may have reused.
func (e *Executor) forker() sessionlog.Forker {
	pid := os.Getpid()
	f := sessionlog.Forker{PID: pid}
	if start, ok := procreap.StartTime(pid); ok {
		f.StartTicks = int64(start)
	}
	if boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id"); err == nil {
		f.BootID = strings.TrimSpace(string(boot))
	}
	f.PIDNamespace = namespaceInode(pid, "pid")
	f.CgroupNamespace = namespaceInode(pid, "cgroup")
	return f
}

func namespaceInode(pid int, kind string) uint64 {
	var stat syscall.Stat_t
	if err := syscall.Stat("/proc/"+strconv.Itoa(pid)+"/ns/"+kind, &stat); err != nil {
		return 0
	}
	return stat.Ino
}
