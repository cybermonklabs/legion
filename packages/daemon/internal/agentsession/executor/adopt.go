//go:build linux

package executor

import (
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/reaper"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

// ErrNoReaperToAdopt means the reaper of an older incarnation could not be reached. The
// incarnation is then unobservable from here, which is a fallback case — its processes are not
// known to be gone, only unreachable.
var ErrNoReaperToAdopt = errors.New("executor: the reaper of that incarnation does not answer")

// adopt reaches a live older incarnation through its own reaper's authenticated socket, so an
// executor that restarted keeps the instance rather than declaring it lost. The reaper outlives
// its executor by design; that is the whole reason it is a separate program.
//
// The adopted generation is read from the reaper rather than assumed: the reaper names the cgroup
// instance it bound, and that is what the readings and the evidence are about.
func (e *Executor) adopt(session uuid.UUID, wait sessionlog.EvidenceWait) (*generation, error) {
	socket, err := socketPath(e.cfg.Dir, session, wait.Generation)
	if err != nil {
		return nil, err
	}
	client, err := reaper.Dial(socket, wait.Generation)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNoReaperToAdopt, err)
	}
	instance, err := client.Instance()
	if err != nil {
		return nil, errors.Join(fmt.Errorf("%w: %w", ErrNoReaperToAdopt, err), client.Close())
	}
	if instance == 0 {
		return nil, errors.Join(fmt.Errorf("%w: it names no cgroup instance", ErrNoReaperToAdopt), client.Close())
	}
	// The reaper binds the generation's instance in either scope, so the number alone says
	// nothing about whose cgroup it is. The incarnation's registered evidence does: only one that
	// registered reaper evidence ran its sessions in leaves of a delegated subtree of their own.
	scope := scopeShared
	if wait.Evidence == EvidenceReaper {
		scope = scopeDelegated
	}
	return &generation{
		number:   wait.Generation,
		cgroupID: instance,
		scope:    scope,
		launcher: client,
		adopted:  true,
	}, nil
}

// close releases an adopted generation's client. A generation this executor opened itself is
// kept for the session's life and is not closed here.
func (g *generation) close() {
	if g.adopted && g.launcher != nil {
		_ = g.launcher.Close()
	}
}

// delegatedPath is the cgroup the reaper may pin and make call leaves under: the session's own,
// and only that. A shared instance — the cgroup this executor itself is in — yields no path, so
// the reaper holds none, makes no leaves beneath it and can never offer it as a group to end.
func delegatedPath(instance *reaper.Instance, scope cgroupScope) string {
	if instance == nil || scope != scopeDelegated {
		return ""
	}
	return instance.Path()
}
