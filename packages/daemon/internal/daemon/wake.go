package daemon

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

const (
	// parkedWakeBound is the longest a delivery row waits for a launch the wake pacing parked
	// before it reads the claim again (parkedWait). The turn the pacing gave that launch lives in
	// the machine's memory alone, and the park can end before it: an operator's retry, spawn or
	// task drops the wake and launches at once (supervise's dropWakeFor), a daemon
	// restart loses the wake, and a suspension takes it. The row hears none of these, so a park
	// that ends early costs it up to this long before it publishes. Against that, a park that
	// lasts the hour a wave can take costs the row about twelve attempts, each logged at debug,
	// where its backoff's 64 s would make about 57 of them.
	parkedWakeBound = 5 * time.Minute
	// markedMergerStartWait bounds a wait for a marked merger start to launch.
	markedMergerStartWait = 30 * time.Second
)

// clockNow is the daemon's one clock as this runtime reads it (workflowRuntime.now), and the
// wall clock in a runtime a test builds by hand with none.
func (w *workflowRuntime) clockNow() time.Time {
	if w.now == nil {
		return time.Now()
	}
	return w.now()
}

// claimLaunch is the non-blocking published view of a claim and its parked launch.
type claimLaunch struct {
	machine *supervise.Machine
	view    supervise.ClaimView
	// parked is a launch the wake pacing parked over no process (parkedLaunch), due at turn.
	parked bool
	turn   time.Time
}

// claimLaunchOf reads the claim of token (claimLaunch).
func (r *outbox) claimLaunchOf(token claim.Token) claimLaunch {
	if r.supervisor == nil {
		return claimLaunch{}
	}
	machine, found := r.supervisor.Machine(token)
	if !found {
		return claimLaunch{}
	}
	launch := claimLaunch{machine: machine, view: machine.View()}
	launch.turn, launch.parked = parkedLaunch(launch.view)
	return launch
}

// parkedLaunch is whether view's launch is parked by the wake pacing over no process, and that
// launch's turn: the claim is launching, records no process, and its view names a waiting wake
// that starts one (supervise.StartsProcess). A delivery row that publishes to the role's session
// waits through such a park, because a kept role message published then would be kept for the
// listener's one hour from that publish, which can end before the pod starts. A relaunch parked
// over a process the claim still records holds nothing: the machine keeps that claim's state, and
// its live session can take the publish now.
func parkedLaunch(view supervise.ClaimView) (turn time.Time, parked bool) {
	if view.State == supervise.StateLaunching && view.Locator == nil &&
		view.WakeWaiting != nil && supervise.StartsProcess(view.WakeWaiting.Kind) {
		return view.WakeWaiting.At, true
	}
	return time.Time{}, false
}

// parkedWait is the wait of a delivery row whose role's launch the wake pacing has parked over no
// process (parkedLaunch's turn), with text as its message: the row runs again at turn, or
// parkedWakeBound from now when that comes first, and reads the claim again then. A turn already
// past is the backoff's, as every moment a wait.Until names is once it has passed (retry). The
// wait is routine (routineWaiting): the launch's turn ends it, or an earlier end of the park the
// row's next read finds, so nobody has to act on it, and a park of an hour would otherwise be
// logged as a warning at every attempt from the seventh (waitWarnAttempts).
func (r *outbox) parkedWait(turn time.Time, text string) error {
	at := r.now().UTC().Add(parkedWakeBound)
	if turn.Before(at) {
		at = turn
	}
	return routineWaiting{err: wait.Until(at, text)}
}

// roleMessageWake shares the fact lock with Envoy's report so both wakes see the
// same workflow reservation and give the role one start with a task.
func (r *outbox) roleMessageWake(ctx context.Context, token claim.Token, what string) error {
	if r.engine == nil {
		return fmt.Errorf("%s: the outbox has no workflow engine to wake %s", what, token)
	}
	report := intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: string(token), At: r.now().UTC(), Report: what}
	return store.TransactWith(pg.InClass(ctx, pg.ClassFacts), r.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(ctx context.Context, tx pgx.Tx) error {
		if err := intake.SerializeFacts(ctx, tx); err != nil {
			return fmt.Errorf("%s: serialize wake of %s: %w", what, token, err)
		}
		result, err := r.engine.Apply(ctx, tx, report)
		if err != nil {
			return fmt.Errorf("%s: wake %s: %w", what, token, err)
		}
		if result.Refusal != nil {
			return fmt.Errorf("%s: the workflow refused the wake of %s: %v", what, token, result.Refusal)
		}
		return nil
	})
}

// forgetIssuePods forgets what the daemon recorded of a finished issue's pods: the decline of a
// release or a close of the pod (store.ForgetIdleDecline), and the record of the disks of the
// issue's pods (store.DeleteIssuePodDisks), which the issue's update rounds read (workOnRoundPod):
// no round of the issue's pods is left to name a role by it. Both records expire together, at the
// end of the issue's work, which is the one event of every caller. A linger and a park keep both,
// because their issue comes back. A runner with no tree store — a test that builds a runner by
// hand for a path of its own — does nothing.
func (r *outbox) forgetIssuePods(ctx context.Context, issue string) {
	if r.trees == nil {
		return
	}
	if err := r.trees.ForgetIdleDecline(ctx, r.project, issue); err != nil {
		r.log.Warn("outbox: could not forget the declined release of a finished issue's pod", "issue", issue, "error", err)
	}
	if err := r.trees.DeleteIssuePodDisks(ctx, issue); err != nil {
		r.log.Warn("outbox: could not delete the record of the disks of the pods of a finished issue", "issue", issue, "error", err)
	}
}
