//go:build linux

package executor

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/google/uuid"
	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/agentsession/reaper"
)

// cgroupWritable says whether this executor can actually make a cgroup of its own under the
// given subtree. The capability is tested, not assumed: a configured path this process cannot
// write to gives no group evidence, and claiming otherwise would be worse than claiming nothing.
func cgroupWritable(root string) error {
	var fs unix.Statfs_t
	if err := unix.Statfs(root, &fs); err != nil {
		return fmt.Errorf("the cgroup subtree %s cannot be read: %v", root, err)
	}
	if fs.Type != unix.CGROUP2_SUPER_MAGIC {
		return fmt.Errorf("the path %s is not a cgroup v2 filesystem", root)
	}
	probe, err := os.MkdirTemp(root, "legion-capability-")
	if err != nil {
		return fmt.Errorf("the cgroup subtree %s is not writable by this executor: %v", root, err)
	}
	_ = os.Remove(probe)
	return nil
}

// SessionForCgroup answers which session's generation owns the given cgroup, by the kernel's own
// identity for it rather than by reading the path. A cgroup this executor never recorded answers
// false: an unknown cgroup is unknown, and must not be guessed from a path that looks familiar.
func (e *Executor) SessionForCgroup(ctx context.Context, cgroup string) (uuid.UUID, bool, error) {
	if err := ctx.Err(); err != nil {
		return uuid.Nil, false, err
	}
	asked, err := reaper.Pin(filepath.Clean(cgroup))
	if err != nil {
		// A path that is not a cgroup v2 directory names no session, which is an answer rather
		// than a failure: the caller asked about something this executor does not own.
		return uuid.Nil, false, nil
	}
	defer asked.Close()

	e.generationsMu.Lock()
	states := make(map[uuid.UUID]*sessionState, len(e.generations))
	for session, state := range e.generations {
		states[session] = state
	}
	e.generationsMu.Unlock()

	for session, state := range states {
		state.mu.Lock()
		gen := state.gen
		state.mu.Unlock()
		// A shared scope is the cgroup this executor itself is in, which belongs to no session:
		// answering it would name one session for a cgroup several of them sit in.
		if gen == nil || gen.scope != scopeDelegated {
			continue
		}
		if gen.cgroupID == asked.KernelID {
			return session, true, nil
		}
	}
	return uuid.Nil, false, nil
}
