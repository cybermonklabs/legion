//go:build linux

package executor

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/command"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reaper"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

// Helper is a launch this generation's reaper forks that is not a planned call: a tool-discovery
// server, an extension transport. It belongs to a session and to a generation, never to a session
// alone — a helper that outlived the generation which forked it would have no reaper to wait for
// it, and nothing to end it.
//
// Env nil leaves the helper the environment the reaper has. A non-nil Env, empty included, is the
// whole environment the helper gets: it is passed over the authenticated reaper connection, never
// through argv, where a caller's values would be readable by every process on the machine.
type Helper struct {
	Session uuid.UUID
	// ID names this launch within its generation — a pool's slot, say — and is what makes its
	// fork right its own. Two helpers of one generation with the same ID are one launch, retried;
	// with different IDs they are two, each with a right of its own. It may not be empty: a blank
	// ID would make every helper of the generation collide on a single right, which is the defect
	// this field exists to close.
	ID    string
	Epoch int64
	Dir   string
	Argv  []string
	Env   []string
	Stdio [3]*os.File
}

// HelperChild names the process and the generation it belongs to. A pool entry that cannot show
// this key, unchanged, against the executor's open generation is not reusable.
type HelperChild struct {
	PID        int
	StartTicks uint64
	Attempt    uuid.UUID
	// Incarnation is this executor's incarnation, Generation the generation that forked the
	// helper, and CgroupID the instance its leaf was made under. All three move when a session
	// is stopped and started again, which is what makes a stale pool entry detectable.
	Incarnation string
	Generation  int64
	CgroupID    uint64
}

// ErrNoHelperGeneration is a helper asked for on a session this executor is not currently running
// a generation for. It is a refusal rather than an empty answer: a caller must not read silence as
// permission to reuse anything it minted earlier.
var ErrNoHelperGeneration = errors.New("executor: this executor holds no open generation for the session")

// LaunchHelper forks a helper through this generation's reaper, under a launch right reserved and
// consumed for it. The executor never forks it itself, and the right is consumed with the reaper's
// identity, because the reaper is the process the record then describes.
//
// There is no Wait and no Abort here by design. The reaper is the parent, so the reaper waits and
// records each child's exit durably; a second waiter would race it and the loser would report an
// unknown status forever. A helper ends when the generation does, through EndProcesses, which ends
// every leaf of the generation, helpers among them.
func (e *Executor) LaunchHelper(ctx context.Context, h Helper) (HelperChild, error) {
	if len(h.Argv) == 0 {
		return HelperChild{}, errors.New("executor: a helper names no program")
	}
	if h.ID == "" {
		return HelperChild{}, errors.New("executor: a helper needs an ID of its own, or two helpers of one generation share a fork right")
	}
	for i, f := range h.Stdio {
		if f == nil {
			return HelperChild{}, fmt.Errorf("executor: helper descriptor %d is missing", i)
		}
	}
	gen, err := e.holdGeneration(ctx, h.Session)
	if err != nil {
		return HelperChild{}, err
	}
	if gen == nil || gen.launcher == nil {
		if gen != nil {
			e.releaseUse(h.Session, gen)
		}
		return HelperChild{}, fmt.Errorf("%w: %w", ErrNoHelperGeneration, ErrNoReaperLaunch)
	}
	defer e.releaseUse(h.Session, gen)
	attempt, launcher, err := e.admitHelper(ctx, h.Session, h.Epoch, h.ID, gen)
	if err != nil {
		return HelperChild{}, err
	}
	child, err := gen.launcher.LaunchEnv(attempt, h.Argv, h.Dir, h.Env, [3]*os.File{h.Stdio[0], h.Stdio[1], h.Stdio[2]}, e.namespaced)
	// The right is closed against what the launch became, as a call's is in startToolwrap.
	launch := ticketClose{session: h.Session, gen: gen, attempt: attempt, launcher: launcher, what: "helper " + h.ID}
	switch {
	case err == nil:
		launch.child = &child
	case reaper.RefusedBeforeFork(err):
		launch.refused = err
	}
	e.closeLaunch(ctx, launch)
	if err != nil {
		return HelperChild{}, fmt.Errorf("launch helper through the reaper: %w", err)
	}
	return HelperChild{
		PID: child.PID, StartTicks: child.Start, Attempt: attempt,
		Incarnation: e.incarnation, Generation: gen.number, CgroupID: gen.cgroupID,
	}, nil
}

// HelperGeneration answers the key of the session's open generation without launching anything, so
// a pool can ask whether what it holds is still current. It refuses once the generation is gone:
// after a stop the key changes or this refuses, and every entry minted under the old one must be
// dropped unread. A pool must never test a helper's liveness by signalling its pid, which after a
// stop may belong to another process entirely.
func (e *Executor) HelperGeneration(session uuid.UUID) (HelperChild, error) {
	gen := e.currentGeneration(session)
	if gen == nil {
		return HelperChild{}, ErrNoHelperGeneration
	}
	return HelperChild{
		Incarnation: e.incarnation, Generation: gen.number, CgroupID: gen.cgroupID,
	}, nil
}

// admitHelper reserves and consumes a helper-kind launch right. It is admitLaunch's sibling and
// keeps its two rules: the reservation names this generation and its pinned cgroup, and the
// consume carries the reaper's identity rather than this executor's.
func (e *Executor) admitHelper(ctx context.Context, session uuid.UUID, epoch int64, id string, gen *generation) (uuid.UUID, uuid.UUID, error) {
	reporter, err := e.credential()
	if err != nil {
		return uuid.Nil, uuid.Nil, err
	}
	scope := launchScope{
		session: session, incarnation: reporter.Incarnation, generation: gen.number,
		// The helper's own ID stands where a call's id stands for a call, so the attempt is
		// derived from everything that distinguishes this launch and from nothing else.
		kind: "helper", instance: gen.cgroupID, call: "helper:" + id,
	}
	attempt, launcher := scope.attempt(), scope.launcher()
	request := sessionlog.LaunchRequest{
		AttemptID:  attempt,
		LaunchKind: "helper",
		Generation: gen.number,
		CgroupID:   gen.cgroupID,
		LauncherID: launcher,
	}
	if _, err := e.cfg.Log.ReserveToolAttempt(ctx, session, reporter, epoch, request); err != nil {
		if errors.Is(err, sessionlog.ErrStaleGeneration) {
			return uuid.Nil, uuid.Nil, fmt.Errorf("%w: %w", command.ErrStaleGeneration, err)
		}
		return uuid.Nil, uuid.Nil, err
	}
	// The reaper grants the fork right for this attempt before it will launch it, exactly as it
	// does for a call, and it claims it before the right is consumed: the log's ticket says the
	// launch is authorized, and the claim is the reaper's own record that this attempt may fork
	// once and only once. A claim already held is this attempt's own, from an earlier launch.
	if err := gen.launcher.Claim(attempt); err != nil && !errors.Is(err, reaper.ErrClaimed) {
		return uuid.Nil, uuid.Nil, fmt.Errorf("claim the helper's fork right: %w", err)
	}
	granted, err := e.cfg.Log.ConsumeLaunchTicket(ctx, session, reporter, attempt, launcher, gen.forker)
	if err != nil {
		// The consume may have committed with its answer lost, so the right is closed against
		// the claim, which nothing launched.
		e.closeLaunch(ctx, ticketClose{session: session, gen: gen, attempt: attempt, launcher: launcher,
			what: "helper " + id, refused: fmt.Errorf("the consume of its right failed: %w", err)})
		return uuid.Nil, uuid.Nil, err
	}
	if !granted {
		return uuid.Nil, uuid.Nil, fmt.Errorf("%w: the fork right for this helper was already taken", sessionlog.ErrStarted)
	}
	return attempt, launcher, nil
}

// OpenGeneration opens the session's generation without launching anything, so a caller that must
// run a helper before any ordinary tool — tool discovery, which happens before a turn plans its
// first call — has a generation to launch into. It runs the admission a first call runs: the
// reaper-kind reservation, the pinned cgroup, the reaper started. It takes the lease at epoch, so
// a driver that has lost its lease cannot open one, and it is idempotent: called while a
// generation is open it returns that generation's key.
//
// It exists so that nothing has to synthesise a planned call to get a generation. A fake call
// would put a row in the log that no turn asked for, and the drain would then have to account for
// a call that never existed.
func (e *Executor) OpenGeneration(ctx context.Context, session uuid.UUID, epoch int64) (HelperChild, error) {
	gen, err := e.openGeneration(ctx, e.sessionState(session), session, epoch)
	if err != nil {
		return HelperChild{}, err
	}
	e.releaseUse(session, gen)
	return HelperChild{
		Incarnation: e.incarnation, Generation: gen.number, CgroupID: gen.cgroupID,
	}, nil
}
