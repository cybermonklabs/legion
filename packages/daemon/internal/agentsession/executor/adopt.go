//go:build linux

package executor

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/reaper"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

// ErrNoReaperToAdopt means the reaper of an older incarnation could not be reached. The
// incarnation is then unobservable from here, which is a fallback case — its processes are not
// known to be gone, only unreachable.
var ErrNoReaperToAdopt = errors.New("executor: the reaper of that incarnation does not answer")

// ErrUnrecordedInstance is a reaper that answers for an incarnation with a cgroup instance the
// log never recorded for it. Nothing of such a reaper is sealed, killed or read as evidence.
var ErrUnrecordedInstance = errors.New("executor: the reaper names an instance the log does not record for that incarnation")

// adopt reaches a live older incarnation through its own reaper's authenticated socket, so an
// executor that restarted keeps the instance rather than declaring it lost. The reaper outlives
// its executor by design; that is the whole reason it is a separate program.
//
// The adopted generation is read from the reaper rather than assumed: the reaper names the cgroup
// instance it bound, and that is what the readings and the evidence are about. Its socket is the
// incarnation's own, and the instance it names must be the one the log recorded for that
// incarnation's generation — the same identity the log checks the report against — before
// anything is sealed or killed through it.
//
// There is no lookup under an older socket layout. No released build started this reaper, so no
// reaper of an older layout exists to find; and a reaper that does not answer here is handled as
// unreachable, which ends its generation through the recorded cgroup instead.
func (e *Executor) adopt(ctx context.Context, session uuid.UUID, wait sessionlog.EvidenceWait) (*generation, error) {
	if _, err := os.Lstat(reaperStateDir(e.cfg.Dir, session, wait.Incarnation.Incarnation, wait.Generation)); errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w: its state directory is gone", ErrNoReaperToAdopt)
	}
	socket, err := socketPath(e.cfg.Dir, session, wait.Incarnation.Incarnation, wait.Generation)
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
	head, err := e.cfg.Log.Head(ctx, session)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("executor: read the instances recorded for %s: %w", wait.Incarnation.Incarnation, err), client.Close())
	}
	if recorded := recordedInstance(head, wait); recorded == 0 || instance != recorded {
		return nil, errors.Join(fmt.Errorf("%w: it names %d, the log records %d for generation %d", ErrUnrecordedInstance, instance, recorded, wait.Generation), client.Close())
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

// adoptTickets closes the rights an earlier incarnation consumed in the adopted generation and
// never closed, through that generation's surviving reaper. The reaper claimed each attempt
// before its right was consumed and kept a record before every clone, so it can say what became
// of each one:
//
//   - a started attempt is handed off against the child the reaper recorded for it;
//   - a failed exec whose call leaf the reaper kept as read empty once the clone was reaped is
//     closed as a failed exec on that reading, which proves nothing of the clone runs;
//   - an attempt the reaper holds that never cloned is aborted there, and closed with the
//     reaper's proof that no clone was made;
//   - an attempt the reaper does not hold, or one whose clone it can neither name nor prove
//     empty, stays open, and the incarnation keeps owing. Nothing is aborted for an attempt the
//     reaper does not hold: the abort would be read as proof where there is only an absence.
//
// The log checks each close against this reaper's identity, which must be the forker the right
// was consumed with, so only the process that held the right can account for it.
func (e *Executor) adoptTickets(ctx context.Context, reporter sessionlog.ExecutorCredential, session uuid.UUID, wait sessionlog.EvidenceWait, gen *generation) error {
	original := wait.Incarnation.Incarnation
	open, err := e.cfg.Log.OpenLaunchTickets(ctx, session, wait.Incarnation.ExecutorID, original)
	if err != nil {
		return err
	}
	var consumed []sessionlog.OpenTicket
	for _, t := range open {
		if t.State == "consumed" && !t.Outside && t.Generation == gen.number &&
			(t.LaunchKind == "call" || t.LaunchKind == "helper") {
			consumed = append(consumed, t)
		}
	}
	if len(consumed) == 0 {
		return nil
	}
	identity, err := gen.launcher.Identity()
	if err != nil {
		return fmt.Errorf("executor: read the adopted reaper's identity: %w", err)
	}
	held, err := gen.launcher.Attempts()
	if err != nil {
		return fmt.Errorf("executor: read the adopted reaper's attempts: %w", err)
	}
	byAttempt := make(map[uuid.UUID]reaper.Attempt, len(held))
	for _, at := range held {
		byAttempt[at.AttemptID] = at
	}
	var owed []error
	for _, t := range consumed {
		what := t.LaunchKind + " " + t.CallID
		if t.LaunchKind != "call" {
			what = t.LaunchKind + " attempt " + t.AttemptID.String()
		}
		detail := what + ", adopted from incarnation " + original.String() + " through its reaper"
		at, listed := byAttempt[t.AttemptID]
		leaf, emptied := emptyLeafOf(at)
		switch {
		case !listed:
			owed = append(owed, fmt.Errorf("%s: the adopted reaper holds no record of attempt %s", what, t.AttemptID))
			continue
		case at.State == reaper.StateStarted && at.Child.PID > 0:
			err = e.cfg.Log.AdoptLaunchTicket(ctx, session, reporter, original, t.AttemptID, t.LauncherID,
				detail, forkerOf(identity), forkerOf(at.Child))
		case emptied:
			err = e.cfg.Log.AdoptExecFailedLaunchTicket(ctx, session, reporter, original, t.AttemptID, t.LauncherID,
				execFailedDetail(detail, at), forkerOf(identity), leaf)
		case at.State == reaper.StateStarted || at.State == reaper.StateFailed || at.Cloned:
			// A clone was made, and the reaper names no child for it and no empty reading of its
			// leaf: the log's adoption needs one or the other, and no abort can be proved. The
			// right stays open.
			owed = append(owed, fmt.Errorf("%s: attempt %s cloned and its reaper names no child for it, nor an empty leaf", what, t.AttemptID))
			continue
		default:
			var proof string
			proof, err = noForkProof(gen.launcher, t.AttemptID, detail)
			if err == nil {
				err = e.cfg.Log.AdoptAbortLaunchTicket(ctx, session, reporter, original, t.AttemptID, t.LauncherID, proof, forkerOf(identity))
			}
		}
		if err != nil {
			owed = append(owed, fmt.Errorf("%s: %w", what, err))
		}
	}
	return errors.Join(owed...)
}
