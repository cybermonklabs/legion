package daemon

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

// TestARetroOfAClosedIssueWhoseStartAPauseCutShortStartsAgainWhenTheEndLandsAfterTheResume: the issue is done, so the
// queued claim of its implementer is over, and only the start of the issue's own retro after the close
// (supervise.RetroAfterClose) may launch it. The end that an earlier daemon already sent for its pause (legacyPauseEnd)
// cuts that start short; a pause of this release cuts no start. The end fails once while the pause stands, and the
// claim's own retry ends the start only after the resume, so no stop row runs the resume's late pass. That end must owe
// the start its launch and ask the task roster for a new read. The roster's next start of the retro, which names
// RetroAfterClose because the issue is done, must then launch the worker exactly once more, while a start that ends with
// the issue stays refused.
func TestARetroOfAClosedIssueWhoseStartAPauseCutShortStartsAgainWhenTheEndLandsAfterTheResume(t *testing.T) {
	t.Parallel()
	planted := errors.New("planted: the store did not answer whether the pause stands")
	var failStands atomic.Bool
	r := newCutShortRig(t, true, func(r *cutShortRig) {
		r.sup.deps.PauseStands = func(ctx context.Context, pauseID int64) error {
			if failStands.CompareAndSwap(true, false) {
				return planted
			}
			return r.pauses.pauseStands(ctx, pauseID)
		}
	})
	retro := taskStartOf(dispatch.WorkflowSnapshot{Issue: pauseIssue, Status: record.DoneStatus},
		dispatch.WorkflowTaskSlot{Key: claim.RetroTaskPrefix + "close", Role: string(claim.RoleRetro)},
		dispatch.WorkflowAttempt{Current: true}, "LEGION")
	if retro != supervise.RetroAfterClose {
		t.Fatalf("the premise: the task roster starts the retro of the done %s as start %d, want RetroAfterClose (%d)",
			pauseIssue, retro, supervise.RetroAfterClose)
	}
	if _, err := r.pool.Exec(r.ctx, `update issues set status = 'done' where key = $1`, pauseIssue); err != nil {
		t.Fatalf("close %s: %v", pauseIssue, err)
	}
	if err := r.machine.Handle(r.ctx, supervise.OverMoved{Claim: r.worker.Token}); err != nil {
		t.Fatalf("tell the implementer that its issue moved: %v", err)
	}
	if c := r.machine.Claim(); !supervise.ClaimOver(&c) {
		t.Fatalf("the premise: the implementer of the done %s is %s with over %t, want it queued and over", pauseIssue, c.State, c.Over)
	}
	if err := r.machine.StartTaskProcess(r.ctx, "", false, supervise.EndsWithIssue, nil); err == nil || r.launches() != 0 {
		t.Fatalf("the control: a start that ends with the issue answered %v after %d launch(es); want it refused before the runtime, since the claim is over",
			err, r.launches())
	}

	started := make(chan error, 1)
	go func() { started <- r.machine.StartTaskProcess(r.ctx, "", false, retro, nil) }()
	var early error
	answered := false
	reached := testwait.Holds(pauseWakeWait, testwait.Poll, func() bool {
		select {
		case <-r.start.entered:
			return true
		case early = <-started:
			answered = true
			return true
		default:
			return false
		}
	})
	if !reached || answered {
		t.Fatalf("the premise: within %s the roster's start of the retro reached the runtime %t, and it answered %v before reaching it (answered %t); want the start in flight in the runtime\nlog:\n%s",
			pauseWakeWait, reached && !answered, early, answered, r.logs.String())
	}

	held := r.seedEarlierPause()
	stopRunner := (&workflowRuntime{pool: r.pool, records: record.NewStore(), projectID: "legion", dispatchProject: "LEGION",
		log: r.pauses.log, handlers: r.handlers, taskIssues: r.tasks}).newOutbox(nil, r.sup, r.st, nil, false)
	stopRow := mustOutboxRow(t, pauseIssue, record.SuperviseRequest{Op: "pause_stop", Tree: pauseIssue,
		Role: claim.RoleImplementer, Generation: 1, Pause: held.ID, Reason: "project LEGION is paused"}, time.Now())
	failStands.Store(true)
	stopped := make(chan error, 1)
	go func() { stopped <- r.machine.Handle(r.ctx, legacyPauseEnd(held, r.worker.Token)) }()
	testwait.Receive(t, "the stop cutting the retro's start short", r.start.cut)
	close(r.start.release)
	startErr := testwait.Receive(t, "the cut-short start's answer", started)
	stopErr := testwait.Receive(t, "the earlier stop's first end", stopped)
	if c := r.machine.Claim(); !errors.Is(stopErr, planted) || c.State != supervise.StateLaunching || c.Locator != nil ||
		r.clock.liveOfKind(supervise.TimerPause) != 1 {
		t.Fatalf("the premise: the stop's end of the retro's start it cut short (start answered %v) answered %v and left the implementer %s with process %+v and %d retries of its end armed; want the end failed on the planted error with the claim still launching over no process and its own retry armed\nlog:\n%s",
			startErr, stopErr, c.State, c.Locator, r.clock.liveOfKind(supervise.TimerPause), r.logs.String())
	}

	ended := r.resume()
	if err := stopRunner.execute(r.ctx, stopRow); err != nil {
		t.Fatalf("the stop row tried again after the resume answered %v, want it done without acting", err)
	}
	if c := r.machine.Claim(); c.State != supervise.StateLaunching {
		t.Fatalf("the premise: after the resume and the stop row's second try the implementer is %s, want it still launching for its own retry to end", c.State)
	}
	select {
	case <-r.tasks.roster:
	default:
	}
	if fired := r.clock.fireKind(supervise.TimerPause); fired != 1 {
		t.Fatalf("retries of the end fired = %d, want one", fired)
	}
	if got := len(loggedMessages(t, r.logs.String(), endCutShortAgainLine)); got != 1 {
		t.Fatalf("lines %q = %d, want one: the end came from the claim's own retry\nlog:\n%s", endCutShortAgainLine, got, r.logs.String())
	}

	asked := testwait.Holds(pauseWakeWait, testwait.Poll, func() bool {
		select {
		case <-r.tasks.roster:
			return true
		default:
			return false
		}
	})
	if !asked {
		t.Fatalf("within %s (%s) of the end its own retry made after pause %d's resume, nothing asked the task roster for a new read, so nothing starts the retro of the done %s again\nlog:\n%s",
			pauseWakeWait, pauseWakeWaitWhy, ended.ID, pauseIssue, r.logs.String())
	}
	c := r.machine.Claim()
	if !supervise.ClaimOver(&c) || c.Locator != nil {
		t.Fatalf("after the end the implementer is %s with over %t and process %+v; want it queued and over again, as the done issue's claim",
			c.State, c.Over, c.Locator)
	}
	if err := r.machine.StartTaskProcess(r.ctx, "", false, supervise.EndsWithIssue, nil); err == nil || r.launches() != 1 {
		t.Fatalf("the control: after the end a start that ends with the issue answered %v after %d launch(es); want it refused, since the claim is over",
			err, r.launches())
	}
	if err := r.machine.StartTaskProcess(r.ctx, "", false, retro, nil); err != nil {
		t.Fatalf("the roster's start of the retro after the end answered %v, want it started\nlog:\n%s", err, r.logs.String())
	}
	if n := r.launches(); n != 2 {
		t.Fatalf("the implementer launched %d time(s), want exactly two: the start the pause cut short and the retro's start again", n)
	}
	if stops := r.stops(held.ID, claim.RoleImplementer); owedStops(stops) != 1 {
		t.Fatalf("the implementer's stops of pause %d are %+v, want exactly one recording the launch owed", held.ID, stops)
	}
	if got := len(loggedMessages(t, r.logs.String(), cutShortOwedLaunchLine)); got != 1 {
		t.Fatalf("lines %q = %d, want one\nlog:\n%s", cutShortOwedLaunchLine, got, r.logs.String())
	}
}
