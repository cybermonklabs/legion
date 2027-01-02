//go:build linux

package executor

import (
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
// With a delegated subtree it is a leaf of that generation's own, which can be killed as a group.
// Without one it is the cgroup this executor itself is in, which is where its children really go:
// the identity is then the kernel's own ID for that cgroup, but nothing of it is this session's
// to act on, so no descriptor is held and an executor without a delegation offers no group
// evidence.
//
// The leaf is named by the session, the incarnation and the generation, so no generation ever
// names an instance an earlier one recorded. A stop that recovers a lost incarnation retires its
// instance, and the log then refuses every launch naming it, whoever asks; a leaf shared across
// generations or incarnations would leave the session unable to launch again on this machine.
// A new directory is a new kernel identity. A retry of the same generation finds its own leaf
// again, so the retried reservation names the instance the first one recorded.
func (e *Executor) pinInstance(session, incarnation uuid.UUID, generation int64) (*reaper.Instance, uint64, cgroupScope, error) {
	if e.cfg.CgroupRoot != "" {
		path := generationCgroup(e.cfg.CgroupRoot, session, incarnation, generation)
		if err := os.Mkdir(path, 0o755); err != nil && !os.IsExist(err) {
			return nil, 0, "", fmt.Errorf("executor: create the session's cgroup %s: %w", path, err)
		}
		instance, err := reaper.Pin(path)
		if err != nil {
			return nil, 0, "", fmt.Errorf("executor: pin the session's cgroup: %w", err)
		}
		return instance, instance.KernelID, scopeDelegated, nil
	}
	own, err := reaper.ReadOwnCgroup()
	if err != nil {
		return nil, 0, "", fmt.Errorf("executor: identify this executor's own cgroup: %w", err)
	}
	return nil, own.ID, scopeShared, nil
}

func generationCgroup(root string, session, incarnation uuid.UUID, generation int64) string {
	return filepath.Join(root, fmt.Sprintf("legion-%s-%s-%d", session, incarnation, generation))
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
