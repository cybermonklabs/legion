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
	// An adopted generation is delegated by construction: a reaper with a bound cgroup instance
	// is one that was given a subtree of its own. A shared scope never binds one.
	return &generation{
		number:   wait.Generation,
		cgroupID: instance,
		scope:    scopeDelegated,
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

// instancePath is where an instance this executor pinned lives, so the reaper can pin the same
// cgroup itself. An executor with no delegated subtree pins none and names none: the reaper then
// holds no instance and says so rather than reading a cgroup that is not the session's.
func instancePath(instance *reaper.Instance) string {
	if instance == nil {
		return ""
	}
	return instance.Path()
}
