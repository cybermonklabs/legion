package daemon

// A held stale-plugin refresh tells its owner once its hold has stood past the limit: the
// replacement hold that defers a launch's automatic refresh (supervise.ReplacementHold) is a wait,
// kept from the first decision that held the launch (store.StartStaleRefreshHold), and once now is
// past that start by more than `worker_background_hours` the daemon queues one refresh-held notice
// on the held role's issue, once for the launch, also across a restart, and once more for a waiting
// task that no telling named, once it has waited past the limit itself. These cases hand the
// daemon's teller (supervision.refreshHeld) the hold decisions a machine makes, over a store of
// their own, at the moments they name.

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchbody"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// heldWorker seeds the root tellerRoot in implementing with its implementer, which holds tellerTask of
// implementing, queued at the hold's start and not sent, and answers that claim: a phase worker
// whose refresh the hold defers, with the task that waits for it.
func (r *heldRig) heldWorker() supervise.Claim {
	r.t.Helper()
	worker := withWaitingTask(tellerClaim(r.t, tellerRoot, claim.RoleImplementer), tellerTask, phase.Implementing, tellerStart)
	r.seedRoot(tellerIssue(tellerRoot, "", phase.Implementing, "in_progress"), worker)
	return worker
}

// phaseWorkerActions is what a telling of a phase worker names: every action, in its order.
var phaseWorkerActions = heldActions(endInTheSession, askToStop, askToSuspend, askFresh, moveToBacklog)

// A hold of each class tells nothing at its start, at the limit less a second or at the limit
// itself, and tells the owner once at the limit and a second: the bound is strict
// (workflow.PastBound). The one telling names, sentence by sentence, the held role and its issue
// with the hold's start, the limit, the hold's class, the last report of the launch's process as the
// store holds it (read by the teller itself, also for a turn's hold, whose decision reads none), the
// task that waits, the hold that goes on, every action that ends the hold of a phase worker, and
// the read the owner makes before it acts; it is queued on the held role's issue with the hold's
// start, and the store keeps the moment it was told beside its once-only mark.
func TestAHeldRefreshTellsItsOwnerOnlyPastTheLimit(t *testing.T) {
	t.Parallel()
	unread := errors.New("the store did not answer within its bound")
	for _, tc := range []struct {
		name string
		hold supervise.RefreshHold
		// state is the claim's state at the decisions.
		state supervise.ClaimState
		// report is what the store holds of the launch's process, none where nil.
		report  *claim.SessionActivity
		readErr error
		reason  string
		last    string
	}{
		{name: "turn", hold: supervise.HoldTurn, state: supervise.StateWorking,
			report: &claim.SessionActivity{At: tellerStart.Add(-time.Hour), BackgroundWork: claim.BackgroundWork{Running: true, Kinds: []string{"async-job"}}},
			reason: "Reason: the role is in a turn.",
			last:   "Last report: 2026-12-15T01:00:00Z, background work runs (async-job)."},
		{name: "background", hold: supervise.HoldBackground, state: supervise.StateIdle,
			report: &claim.SessionActivity{At: tellerStart.Add(-10 * time.Minute), BackgroundWork: claim.BackgroundWork{Running: true, Kinds: []string{"async-job", "subagent"}}},
			reason: "Reason: the process reported that its background work runs.",
			last:   "Last report: 2026-12-15T01:50:00Z, background work runs (async-job, subagent)."},
		{name: "unreported", hold: supervise.HoldUnreported, state: supervise.StateIdle,
			reason: "Reason: the daemon holds no accepted report of the process's work since its last turn started: the process sent none, or the daemon refused each report it sent (the daemon's `api: refused a session activity report` lines).",
			last:   "Last report: none for this launch."},
		{name: "read-failed", hold: supervise.HoldReadFailed, state: supervise.StateIdle, readErr: unread,
			report: &claim.SessionActivity{At: tellerStart.Add(-5 * time.Minute)},
			reason: "Reason: the daemon could not read the last report of the process: the store did not answer within its bound.",
			last:   "Last report: 2026-12-15T01:55:00Z, no background work runs."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newHeldRig(t)
			worker := r.heldWorker()
			worker.State = tc.state
			if tc.report != nil {
				r.reports(worker, *tc.report)
			}
			held := supervise.RefreshHeld{Hold: tc.hold, Generation: 1, ReadErr: tc.readErr}

			r.tell(worker, held)
			r.wantNoTelling("at the hold's start")
			r.wantHold(worker.Token, 1, tellerStart, time.Time{})
			r.clock.advance(tellerLimit - time.Second)
			r.tell(worker, held)
			r.wantNoTelling("at the limit less a second")
			r.clock.advance(time.Second)
			r.tell(worker, held)
			r.wantNoTelling("at the limit")
			r.clock.advance(time.Second)
			r.tell(worker, held)

			told := r.soleTelling("at the limit and a second")
			if told.issue != tellerRoot {
				t.Errorf("the telling is queued on %s, want the held role's issue %s", told.issue, tellerRoot)
			}
			notice := told.notice
			if notice.Kind != record.RefreshHeldNotice || notice.Role != claim.RoleImplementer || notice.Phase != phase.Implementing {
				t.Errorf("the telling is a %q notice of %q in %q, want a refresh-held notice of the implementer in implementing", notice.Kind, notice.Role, notice.Phase)
			}
			if notice.HeldSince == nil || !notice.HeldSince.Equal(tellerStart) {
				t.Errorf("the telling's hold began at %v, want %s", notice.HeldSince, tellerStart)
			}
			wantSentences(t, notice.Reason, []string{
				"The plugin refresh of implementer on " + tellerRoot + " is held since " + tellerStartText + ".",
				"The limit is " + tellerLimitText + ".",
				tc.reason,
				tc.last,
				"Task " + tellerTask + " (implementing) waits for the refresh.",
				"The hold continues and the work continues.",
				phaseWorkerActions,
				heldLastSentence,
			})
			r.wantHold(worker.Token, 1, tellerStart, tellerStart.Add(tellerLimit+time.Second))
			if !r.marked(refreshHoldEventID(worker.Token, 1, r.heldSince(worker.Token, 1))) {
				t.Errorf("no once-only mark of the telling of %s's launch 1", worker.Token)
			}
		})
	}
}

// A telling with no task waiting names that no task waits; a report the store holds of another
// launch of the claim is none of this launch's; and a report the teller cannot read is named as
// unread, with the read's error, and the owner is told all the same.
func TestAHeldRefreshNamesWhatItKnowsOfTheTaskAndTheReport(t *testing.T) {
	t.Parallel()
	t.Run("no task waits and the store holds a report of a later launch", func(t *testing.T) {
		t.Parallel()
		r := newHeldRig(t)
		worker := r.heldWorker()
		worker.Pending = nil
		relaunched := worker
		relaunched.Generation = 2
		if _, err := r.st.AdmitClaim(r.ctx, relaunched); err != nil {
			t.Fatalf("relaunch %s: %v", worker.Token, err)
		}
		r.reports(relaunched, claim.SessionActivity{At: tellerStart, BackgroundWork: claim.BackgroundWork{Running: true, Kinds: []string{"async-job"}}})
		held := supervise.RefreshHeld{Hold: supervise.HoldUnreported, Generation: 1}
		r.tell(worker, held)
		r.clock.advance(tellerLimit + time.Second)
		r.tell(worker, held)
		notice := r.soleTelling("past the limit").notice
		wantSentences(t, notice.Reason, []string{
			"The plugin refresh of implementer on " + tellerRoot + " is held since " + tellerStartText + ".",
			"The limit is " + tellerLimitText + ".",
			"Reason: the daemon holds no accepted report of the process's work since its last turn started: the process sent none, or the daemon refused each report it sent (the daemon's `api: refused a session activity report` lines).",
			"Last report: none for this launch.",
			"No task waits for the refresh.",
			"The hold continues and the work continues.",
			phaseWorkerActions,
			heldLastSentence,
		})
	})
	t.Run("the teller cannot read the report", func(t *testing.T) {
		t.Parallel()
		r := newHeldRig(t)
		worker := r.heldWorker()
		held := supervise.RefreshHeld{Hold: supervise.HoldBackground, Generation: 1}
		r.tell(worker, held)
		r.clock.advance(tellerLimit + time.Second)
		r.s = r.faultyDaemon(heldFaults{claimRead: true})
		r.tell(worker, held)
		notice := r.soleTelling("past the limit").notice
		wantSentences(t, notice.Reason, []string{
			"The plugin refresh of implementer on " + tellerRoot + " is held since " + tellerStartText + ".",
			"The limit is " + tellerLimitText + ".",
			"Reason: the process reported that its background work runs.",
			"Last report: unread (read the activity of claim " + string(worker.Token) + " at generation 1: " + errHeldFault.Error() + ").",
			"Task " + tellerTask + " (implementing) waits for the refresh.",
			"The hold continues and the work continues.",
			phaseWorkerActions,
			heldLastSentence,
		})
	})
	t.Run("a failure longer than the stored bound", func(t *testing.T) {
		t.Parallel()
		r := newHeldRig(t)
		worker := r.heldWorker()
		long := errors.New("connection refused: " + strings.Repeat("x", storetext.FarSideErrorRunes))
		held := supervise.RefreshHeld{Hold: supervise.HoldReadFailed, Generation: 1, ReadErr: long}
		r.tell(worker, held)
		r.clock.advance(tellerLimit + time.Second)
		r.s = r.faultyDaemon(heldFaults{claimRead: true, readErr: long})
		r.tell(worker, held)
		reason := r.soleTelling("past the limit").notice.Reason
		if strings.Contains(reason, long.Error()) {
			t.Fatalf("the telling names the whole %d-byte failure, want it cut to %d runes", len(long.Error()), storetext.FarSideErrorRunes)
		}
		for _, said := range []string{"Reason: the daemon could not read the last report of the process: connection refused: ", "Last report: unread (read the activity of claim "} {
			if at := strings.Index(reason, said); at < 0 || !strings.Contains(reason[at:], "…") {
				t.Errorf("the telling says %q, want %q followed by the failure's cut words", reason[:min(len(reason), 400)], said)
			}
		}
	})
}

// A launch told once is told no more: every later decision of its hold, of any class, adds no
// telling and leaves the told mark as it was. A relaunch held again is a hold of its own,
// with its own start, told once past its own limit.
func TestAHeldRefreshIsToldOncePerLaunch(t *testing.T) {
	t.Parallel()
	r := newHeldRig(t)
	worker := r.heldWorker()
	worker.Pending = nil
	background := supervise.RefreshHeld{Hold: supervise.HoldBackground, Generation: 1}
	r.tell(worker, background)
	r.clock.advance(tellerLimit + time.Second)
	r.tell(worker, background)
	first := r.soleTelling("past the limit")
	toldAt := r.clock.Now()
	for _, hold := range []supervise.RefreshHold{supervise.HoldBackground, supervise.HoldTurn, supervise.HoldUnreported, supervise.HoldReadFailed} {
		r.clock.advance(time.Minute)
		r.tell(worker, supervise.RefreshHeld{Hold: hold, Generation: 1})
	}
	if told := r.tellings(); len(told) != 1 || told[0].id != first.id {
		t.Fatalf("after the later decisions the outbox holds %+v, want the one telling %d", told, first.id)
	}
	r.wantHold(worker.Token, 1, tellerStart, toldAt)

	relaunched := worker
	relaunched.Generation = 2
	again := supervise.RefreshHeld{Hold: supervise.HoldUnreported, Generation: 2}
	r.clock.advance(time.Hour)
	second := r.clock.Now()
	r.tell(relaunched, again)
	r.wantHold(worker.Token, 2, second, time.Time{})
	r.clock.advance(tellerLimit)
	r.tell(relaunched, again)
	if told := r.tellings(); len(told) != 1 {
		t.Fatalf("the relaunch at its own limit left %d tellings, want the first launch's alone", len(told))
	}
	r.clock.advance(time.Second)
	r.tell(relaunched, again)
	told := r.tellings()
	if len(told) != 2 {
		t.Fatalf("the relaunch past its own limit left %d tellings, want two", len(told))
	}
	if since := told[1].notice.HeldSince; since == nil || !since.Equal(second) {
		t.Fatalf("the relaunch's telling names the start %v, want its own %s", since, second)
	}
	r.wantHold(worker.Token, 1, tellerStart, toldAt)
}

// A waiting task that no telling named is told once it has waited past the limit itself: at its own
// limit nothing more is told, past it one telling names it with the hold's own start, and no later
// decision tells it again. One row's launch telling named another task, and the task is queued after
// that telling. The other's launch telling named none: the task was stamped just before the telling
// but is missing from the claim the telling was decided over, as a machine stamps a delivery's
// QueuedAt before it writes the delivery and publishes the claim.
func TestAWaitingTaskThatNoTellingNamedIsToldOncePastItsOwnLimit(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// seen is whether the claim the launch's telling was decided over shows its task, tellerTask.
		seen bool
		// queued is when the waiting task is queued, from the launch's telling.
		queued time.Duration
	}{
		{name: "queued after the telling", seen: true, queued: time.Second},
		{name: "stamped before the telling and missing from its claim", seen: false, queued: -time.Millisecond},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newHeldRig(t)
			worker := r.heldWorker()
			if !row.seen {
				worker.Pending = nil
			}
			held := supervise.RefreshHeld{Hold: supervise.HoldBackground, Generation: 1}
			r.tell(worker, held)
			r.clock.advance(tellerLimit + time.Second)
			queued := r.clock.Now().Add(row.queued)
			r.tell(worker, held)
			if named := !strings.Contains(r.soleTelling("past the limit").notice.Reason, "No task waits for the refresh."); named != row.seen {
				t.Fatalf("the launch's telling names a task: %t, want %t", named, row.seen)
			}
			later := withWaitingTask(worker, "outbox:9", phase.Testing, queued)
			r.clock.advance(queued.Add(tellerLimit).Sub(r.clock.Now()))
			r.tell(later, held)
			r.soleTelling("at the waiting task's limit")
			r.clock.advance(time.Millisecond)
			r.tell(later, held)
			told := r.tellings()
			if len(told) != 2 {
				t.Fatalf("past the waiting task's limit the outbox holds %d tellings, want two", len(told))
			}
			notice := told[1].notice
			if notice.Phase != phase.Testing || notice.HeldSince == nil || !notice.HeldSince.Equal(tellerStart) {
				t.Errorf("the waiting task's telling is of %q, held since %v; want testing, held since %s", notice.Phase, notice.HeldSince, tellerStart)
			}
			wantSentences(t, notice.Reason, []string{
				"The plugin refresh of implementer on " + tellerRoot + " is held since " + tellerStartText + ".",
				"The limit is " + tellerLimitText + ".",
				"Reason: the process reported that its background work runs.",
				"Last report: none for this launch.",
				"Task outbox:9 (testing) waits for the refresh.",
				"The hold continues and the work continues.",
				phaseWorkerActions,
				heldLastSentence,
			})
			if !r.marked(refreshHoldTaskEventID(worker.Token, 1, r.heldSince(worker.Token, 1), "outbox:9")) {
				t.Errorf("no once-only mark of the telling of outbox:9")
			}
			r.clock.advance(time.Hour)
			r.tell(later, held)
			if told := r.tellings(); len(told) != 2 {
				t.Fatalf("a decision after the waiting task's telling left %d tellings, want two", len(told))
			}
		})
	}
}

// Past the own limit of the task the launch's telling named, a decision reads that task's mark
// before any other read, finds it covered and tells nothing, so a failing read of whether a backlog
// move keeps the role neither tells nor warns.
func TestADecisionPastTheNamedTasksLimitReadsItsMarkFirst(t *testing.T) {
	t.Parallel()
	r := newHeldRig(t)
	worker := r.heldWorker()
	held := supervise.RefreshHeld{Hold: supervise.HoldBackground, Generation: 1}
	r.tell(worker, held)
	r.clock.advance(tellerLimit + time.Second)
	r.tell(worker, held)
	if strings.Contains(r.soleTelling("past the limit").notice.Reason, "No task waits for the refresh.") {
		t.Fatalf("the launch's telling names no task, want %s named", tellerTask)
	}
	r.clock.advance(2 * tellerLimit)
	r.s = r.faultyDaemon(heldFaults{keptRead: true})
	r.tell(worker, held)
	r.soleTelling("past the named task's own limit")
	if warned := r.warnings(); len(warned) != 0 {
		t.Fatalf("a decision of the task the launch's telling named wrote %v, want nothing read past its mark", warned)
	}
}

// A decision past a waiting task's own limit whose read of that task's mark fails tells nothing
// and writes one Warn line; the next decision reads the mark, tells once and marks the task.
func TestAWaitingTasksMarkTheStoreCannotReadTellsNothingAndTriesAgain(t *testing.T) {
	t.Parallel()
	r := newHeldRig(t)
	worker := r.heldWorker()
	held := supervise.RefreshHeld{Hold: supervise.HoldBackground, Generation: 1}
	r.tell(worker, held)
	r.clock.advance(tellerLimit + time.Second)
	r.tell(worker, held)
	r.soleTelling("past the limit")
	later := withWaitingTask(worker, "outbox:9", phase.Testing, r.clock.Now())
	r.clock.advance(tellerLimit + time.Millisecond)
	r.s = r.faultyDaemon(heldFaults{processedRead: true})
	r.tell(later, held)
	r.soleTelling("past the waiting task's limit, with the store failing the read of its mark")
	if warned := r.warnings(); len(warned) != 1 || warned[0]["level"] != "WARN" || warned[0]["claim"] != string(worker.Token) {
		t.Fatalf("the failed read wrote %v, want one Warn line naming %s", warned, worker.Token)
	}
	r.s = r.daemon()
	r.clock.advance(time.Minute)
	r.tell(later, held)
	if told := r.tellings(); len(told) != 2 || !strings.Contains(told[1].notice.Reason, "Task outbox:9 (testing) waits for the refresh.") {
		t.Fatalf("after the next decision the outbox holds %+v, want the launch's telling and one of outbox:9", told)
	}
	if !r.marked(refreshHoldTaskEventID(worker.Token, 1, r.heldSince(worker.Token, 1), "outbox:9")) {
		t.Errorf("no once-only mark of the telling of outbox:9 after the next decision")
	}
}

// The hold's start is the first decision that held the launch: a change of class, new kinds of
// work in the launch's report, and a settled report that let the refresh through (whose decision
// tells nothing) followed by another hold of the same launch keep it, and the telling past the
// limit names it.
func TestAHeldRefreshKeepsItsStartThroughEveryChangeOfItsHold(t *testing.T) {
	t.Parallel()
	r := newHeldRig(t)
	worker := r.heldWorker()
	worker.Pending = nil
	for _, step := range []struct {
		after time.Duration
		// kinds, where set, is the background work the launch's report names from this step on.
		kinds []string
		held  supervise.RefreshHeld
	}{
		{0, nil, supervise.RefreshHeld{Hold: supervise.HoldTurn, Generation: 1}},
		{30 * time.Minute, []string{"async-job"}, supervise.RefreshHeld{Hold: supervise.HoldBackground, Generation: 1}},
		{30 * time.Minute, []string{"subagent"}, supervise.RefreshHeld{Hold: supervise.HoldBackground, Generation: 1}},
		{30 * time.Minute, nil, supervise.RefreshHeld{Hold: supervise.HoldUnreported, Generation: 1}},
		{30 * time.Minute, nil, supervise.RefreshHeld{Hold: supervise.HoldReadFailed, Generation: 1, ReadErr: errHeldFault}},
		// The settled report's decision lets the refresh through and tells nothing; an hour later a
		// turn holds the same launch again.
		{time.Hour, nil, supervise.RefreshHeld{Hold: supervise.HoldTurn, Generation: 1}},
	} {
		r.clock.advance(step.after)
		if step.kinds != nil {
			r.reports(worker, claim.SessionActivity{At: r.clock.Now(), BackgroundWork: claim.BackgroundWork{Running: true, Kinds: step.kinds}})
		}
		r.tell(worker, step.held)
		r.wantHold(worker.Token, 1, tellerStart, time.Time{})
	}
	r.wantNoTelling("inside the limit")
	r.clock.advance(tellerLimit + time.Second - 3*time.Hour)
	r.tell(worker, supervise.RefreshHeld{Hold: supervise.HoldTurn, Generation: 1})
	if since := r.soleTelling("past the first decision's limit").notice.HeldSince; since == nil || !since.Equal(tellerStart) {
		t.Fatalf("the telling names the start %v, want the first decision's %s", since, tellerStart)
	}
}

// A hold that ends before the limit, followed by the relaunch, tells nobody: the relaunch's own
// hold starts anew, and the ended launch's start stays, read no more.
func TestAHeldRefreshThatEndsBeforeTheLimitTellsNobody(t *testing.T) {
	t.Parallel()
	r := newHeldRig(t)
	worker := r.heldWorker()
	r.tell(worker, supervise.RefreshHeld{Hold: supervise.HoldBackground, Generation: 1})
	r.clock.advance(tellerLimit - time.Minute)
	relaunched := worker
	relaunched.Generation, relaunched.Pending = 2, nil
	r.clock.advance(2 * time.Minute)
	relaunchedAt := r.clock.Now()
	r.tell(relaunched, supervise.RefreshHeld{Hold: supervise.HoldUnreported, Generation: 2})
	r.wantNoTelling("past the ended launch's limit")
	r.wantHold(worker.Token, 1, tellerStart, time.Time{})
	r.wantHold(worker.Token, 2, relaunchedAt, time.Time{})
}

// A daemon that restarts inside the limit keeps the hold's start, which the store holds, and the
// daemon after it tells the owner past that start's limit. A daemon that restarts after the
// telling tells nothing more of the launch, though the earlier telling's row was delivered and
// gone, and still knows which tasks that telling named: a task queued after it and before the
// restart is told once past its own limit, by name, and the task the telling named is told no
// second time, past its own limit too.
func TestAHeldRefreshKeepsItsStartAndItsTellingAcrossARestart(t *testing.T) {
	t.Parallel()
	r := newHeldRig(t)
	worker := r.heldWorker()
	held := supervise.RefreshHeld{Hold: supervise.HoldBackground, Generation: 1}
	r.tell(worker, held)
	r.clock.advance(time.Hour)

	r.s = r.daemon()
	r.tell(worker, held)
	r.wantHold(worker.Token, 1, tellerStart, time.Time{})
	r.clock.advance(tellerLimit - time.Hour)
	r.tell(worker, held)
	r.wantNoTelling("at the start's limit after the restart")
	r.clock.advance(time.Second)
	r.tell(worker, held)
	r.soleTelling("past the start's limit after the restart")

	if _, err := r.pool.Exec(r.ctx, "delete from outbox where issue = $1", tellerRoot); err != nil {
		t.Fatalf("deliver the telling: %v", err)
	}
	r.clock.advance(time.Minute)
	later := withWaitingTask(worker, "outbox:9", phase.Testing, r.clock.Now())
	r.tell(later, held)
	r.s = r.daemon()
	r.clock.advance(time.Hour)
	r.tell(later, held)
	r.wantNoTelling("after a restart that followed the telling")
	r.clock.advance(tellerLimit - time.Hour)
	r.tell(later, held)
	r.wantNoTelling("at the later task's limit after the restart")
	r.clock.advance(time.Second)
	r.tell(later, held)
	notice := r.soleTelling("past the later task's limit after the restart").notice
	if notice.Phase != phase.Testing || !strings.Contains(notice.Reason, "Task outbox:9 (testing) waits for the refresh.") {
		t.Fatalf("the telling after the restart is of %q and says %q, want the later task outbox:9 of testing named", notice.Phase, notice.Reason)
	}
	if !r.marked(refreshHoldTaskEventID(worker.Token, 1, r.heldSince(worker.Token, 1), "outbox:9")) {
		t.Errorf("no once-only mark of the telling of outbox:9")
	}
	r.tell(worker, held)
	if told := r.tellings(); len(told) != 1 {
		t.Fatalf("after the restart, the task %s the launch's telling named was told again: the outbox holds %d tellings, want the later task's one", tellerTask, len(told))
	}
}

// A telling the store cannot keep tells nothing, writes one Warn line, and leaves the hold as it
// was; the next decision tries again, tells once and covers the task it names. Each row fails one
// read or write of the telling's transaction: the read of the hold's start, the write of the start,
// the told mark, the once-only marks, the mark of the task the telling names alone, and the outbox
// row.
func TestAHeldRefreshTheStoreCannotKeepTellsNothingAndTriesAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		faults heldFaults
		// atStart is whether the fault meets the decision at the hold's start, rather than the one
		// past the limit.
		atStart bool
	}{
		{name: "the read of the hold's start", faults: heldFaults{holdRead: true}},
		{name: "the write of the hold's start", faults: heldFaults{holdWrite: true}, atStart: true},
		{name: "the told mark", faults: heldFaults{toldMark: true}},
		{name: "the once-only mark", faults: heldFaults{onceMark: true}},
		{name: "the mark of the task the telling names", faults: heldFaults{coverMark: true}},
		{name: "the outbox row", faults: heldFaults{outboxRow: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newHeldRig(t)
			worker := r.heldWorker()
			held := supervise.RefreshHeld{Hold: supervise.HoldBackground, Generation: 1}
			if tc.atStart {
				r.s = r.faultyDaemon(tc.faults)
				r.tell(worker, held)
				if _, kept := r.holdOf(worker.Token, 1); kept {
					t.Fatalf("a start whose write failed is kept")
				}
				if warned := r.warnings(); len(warned) != 1 || warned[0]["level"] != "WARN" {
					t.Fatalf("the failed start wrote %v, want one Warn line", warned)
				}
				r.s = r.daemon()
				r.clock.advance(time.Minute)
				r.tell(worker, held)
				r.wantHold(worker.Token, 1, tellerStart.Add(time.Minute), time.Time{})
				r.clock.advance(tellerLimit + time.Second)
				r.tell(worker, held)
				r.soleTelling("past the limit of the start the next decision kept")
				return
			}
			r.tell(worker, held)
			event := refreshHoldEventID(worker.Token, 1, r.heldSince(worker.Token, 1))
			covered := refreshHoldTaskEventID(worker.Token, 1, r.heldSince(worker.Token, 1), tellerTask)
			r.clock.advance(tellerLimit + time.Second)
			r.s = r.faultyDaemon(tc.faults)
			r.tell(worker, held)
			r.wantNoTelling("past the limit, with the store failing " + tc.name)
			r.wantHold(worker.Token, 1, tellerStart, time.Time{})
			if r.marked(event) || r.marked(covered) {
				t.Fatalf("the once-only mark %s or %s stands, want both rolled back with the telling", event, covered)
			}
			if warned := r.warnings(); len(warned) != 1 || warned[0]["level"] != "WARN" || warned[0]["claim"] != string(worker.Token) {
				t.Fatalf("the failed telling wrote %v, want one Warn line naming %s", warned, worker.Token)
			}
			r.s = r.daemon()
			r.clock.advance(time.Minute)
			r.tell(worker, held)
			r.soleTelling("at the next decision")
			r.wantHold(worker.Token, 1, tellerStart, r.clock.Now())
			if !r.marked(event) || !r.marked(covered) {
				t.Fatalf("after the next decision's telling, the once-only mark %s is written: %t, and the cover of %s: %t; want both", event, r.marked(event), tellerTask, r.marked(covered))
			}
		})
	}
}

// A telling whose record read fails, the read of whether a backlog move keeps the role, tells
// nothing and writes one Warn line; the next decision tells once.
func TestAHeldRefreshWhoseRecordReadFailsTellsNothing(t *testing.T) {
	t.Parallel()
	r := newHeldRig(t)
	worker := r.heldWorker()
	held := supervise.RefreshHeld{Hold: supervise.HoldBackground, Generation: 1}
	r.tell(worker, held)
	r.clock.advance(tellerLimit + time.Second)
	r.s = r.faultyDaemon(heldFaults{keptRead: true})
	r.tell(worker, held)
	r.wantNoTelling("past the limit, with the record read failing")
	r.wantHold(worker.Token, 1, tellerStart, time.Time{})
	if warned := r.warnings(); len(warned) != 1 || warned[0]["level"] != "WARN" {
		t.Fatalf("the failed telling wrote %v, want one Warn line", warned)
	}
	r.s = r.daemon()
	r.tell(worker, held)
	r.soleTelling("at the next decision")
}

// A telling of a role whose claim is not its role's own (a numbered agent's) names that claim, so
// the message and the alert of a telling its owner does not take name the claim the operator's
// commands act on; a telling of a role's own claim names none, as every other notice does.
func TestAHeldRefreshTellsItsOwnerTheClaimOfARoleWhoseClaimIsNotItsRolesOwn(t *testing.T) {
	t.Parallel()
	numbered, err := claim.AgentToken("legion", tellerRoot, claim.NumberedAgentName(claim.RoleImplementer, claim.FirstAgentNumber))
	if err != nil {
		t.Fatalf("the numbered implementer's token: %v", err)
	}
	for _, tc := range []struct {
		name  string
		token claim.Token
		want  claim.Token
	}{
		{name: "the role's own claim"},
		{name: "a numbered agent's claim", token: numbered, want: numbered},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newHeldRig(t)
			worker := r.heldWorker()
			if tc.token != "" {
				worker.Token = tc.token
			}
			held := supervise.RefreshHeld{Hold: supervise.HoldBackground, Generation: 1}
			r.tell(worker, held)
			r.clock.advance(tellerLimit + time.Second)
			r.tell(worker, held)
			if got := r.soleTelling("past the limit").notice.Claim; got != tc.want {
				t.Fatalf("the telling names the claim %q, want %q", got, tc.want)
			}
		})
	}
}

// A role held on an issue of another project (the operator's spawn) has no owner this daemon routes
// to and no issue it writes on, so past the limit the alert route alone is told: one
// refresh-held-alert row keyed by this daemon's project, naming the held issue and the hold's
// start, whose words are the telling with the operator's commands for the held role's kind as its
// only actions; no notice and no message. The route takes it under the key of its own row, with the
// summary that names the held role, its issue and the hold's start. A restarted daemon alerts
// nothing more; a task that starts to wait after the telling and waits past the limit draws one
// more alert, naming that task, once.
func TestAHeldRefreshTellsItsOwnerTheOperatorByAnAlertOfARoleOnAnotherProjectsIssue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		role claim.Role
		root bool
	}{
		{name: "a worker", role: claim.RoleImplementer},
		{name: "a root's architect", role: claim.RoleArchitect, root: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newHeldRig(t)
			held := withWaitingTask(tellerClaim(t, "OTHER-5", tc.role), tellerTask, phase.Implementing, tellerStart)
			held.Tree = "OTHER-5"
			decision := supervise.RefreshHeld{Hold: supervise.HoldBackground, Generation: 1}
			r.tell(held, decision)
			r.clock.advance(tellerLimit)
			r.tell(held, decision)
			if alerts := r.heldAlerts(); len(alerts) != 0 {
				t.Fatalf("at the limit the outbox holds the alerts %+v, want none", alerts)
			}
			r.clock.advance(time.Second)
			told := r.clock.Now()
			r.tell(held, decision)

			alerts := r.heldAlerts()
			if len(alerts) != 1 {
				t.Fatalf("past the limit the outbox holds %d refresh-held-alerts, want one: %+v", len(alerts), alerts)
			}
			alert := alerts[0]
			if alert.issue != "LEGION" || alert.notice.HeldIssue != "OTHER-5" || alert.notice.Role != tc.role || alert.notice.Claim != "" {
				t.Errorf("the alert is keyed by %s, of %s held on %q naming the claim %q; want keyed by LEGION, of the %s held on OTHER-5, naming no claim",
					alert.issue, alert.notice.Role, alert.notice.HeldIssue, alert.notice.Claim, tc.role)
			}
			if alert.notice.HeldSince == nil || !alert.notice.HeldSince.Equal(tellerStart) {
				t.Errorf("the alert's hold began at %v, want %s", alert.notice.HeldSince, tellerStart)
			}
			wantSentences(t, alert.notice.Reason, []string{
				"The plugin refresh of " + string(tc.role) + " on OTHER-5 is held since " + tellerStartText + ".",
				"The limit is " + tellerLimitText + ".",
				"Reason: the process reported that its background work runs.",
				"Last report: none for this launch.",
				"Task " + tellerTask + " (implementing) waits for the refresh.",
				"The hold continues and the work continues.",
				operatorActions(held.Token, tc.root),
				heldLastSentence,
			})
			if got, want := operatorCommands(alert.notice.Reason), unheardCommands(held.Token, tc.root); !slices.Equal(got, want) {
				t.Errorf("the alert names the operator's commands %q, want %q", got, want)
			}
			if told := r.tellings(); len(told) != 0 || r.outboxRowCount() != 1 {
				t.Errorf("the outbox holds the tellings %+v and %d rows, want the alert alone", told, r.outboxRowCount())
			}
			r.wantHold(held.Token, 1, tellerStart, told)
			if !r.marked(refreshHoldEventID(held.Token, 1, tellerStart)) {
				t.Errorf("no once-only mark of the alert of %s's launch 1", held.Token)
			}

			// The workflow's queue stamps the row due on the wall clock (enqueueOutboxDecided), so the
			// outbox that runs it reads that clock, not the rig's.
			// The alert's key names its row's created_at, read while the row is still queued.
			key := "legion/LEGION/outbox/" + strconv.FormatInt(alert.id, 10) + "/" +
				strconv.FormatInt(rowCreatedAt(t, r.pool, alert.id).UnixMicro(), 10)
			var logged bytes.Buffer
			topic := &pubsubStandin{}
			runner := &outbox{log: slog.New(slog.NewJSONHandler(&logged, nil)), pool: r.pool, dispatchProject: "LEGION", records: r.records,
				project: "legion", now: time.Now, alerts: alertRouteTo(t, &logged, topic)}
			if err := runner.RunOnce(r.ctx); err != nil {
				t.Fatalf("run the outbox: %v", err)
			}
			_, taken := topic.state()
			if len(taken) != 1 {
				t.Fatalf("the alert topic took %v, want the alert once", taken)
			}
			for name, value := range map[string]string{"key": key,
				"summary": "refresh-held-alert on LEGION, role " + string(tc.role) + ": " + tellerStartText + ", issue OTHER-5"} {
				if taken[0][name] != value {
					t.Errorf("the alert's %s is %q, want %q", name, taken[0][name], value)
				}
			}

			r.s = r.daemon()
			r.clock.advance(time.Hour)
			r.tell(held, decision)
			if alerts := r.heldAlerts(); len(alerts) != 0 {
				t.Fatalf("a restarted daemon queued the alerts %+v, want none", alerts)
			}
			later := withWaitingTask(held, "outbox:9", phase.Implementing, r.clock.Now())
			r.clock.advance(tellerLimit)
			r.tell(later, decision)
			if alerts := r.heldAlerts(); len(alerts) != 0 {
				t.Fatalf("at the waiting task's limit the outbox holds the alerts %+v, want none", alerts)
			}
			r.clock.advance(time.Second)
			r.tell(later, decision)
			r.tell(later, decision)
			alerts = r.heldAlerts()
			if len(alerts) != 1 || !strings.Contains(alerts[0].notice.Reason, "Task outbox:9 (implementing) waits for the refresh.") {
				t.Fatalf("past the waiting task's limit the outbox holds the alerts %+v, want one naming outbox:9", alerts)
			}
			if told := r.tellings(); len(told) != 0 {
				t.Errorf("the outbox holds the tellings %+v, want none", told)
			}
		})
	}
}

// A deployment with no workflow tells the operator of a held refresh in one line of the daemon's
// log, at Warn: none at the limit less a second or at the limit, one at the limit and a second that
// carries the telling's fields with the operator's commands as its only actions, none at later
// decisions and none after a restart. A task that starts to wait after the telling and waits past
// the limit draws one more line, naming that task, once across later decisions and a restart, and
// no line names the first task again. The store keeps the hold's start and its told mark, and
// processed_events the telling's once-only marks, and no outbox row is written.
func TestAHeldRefreshTellsItsOwnerTheOperatorInTheLogWhereNoWorkflowRuns(t *testing.T) {
	t.Parallel()
	r := newHeldRig(t)
	worker := r.heldWorker()
	r.s = r.noWorkflow()
	held := supervise.RefreshHeld{Hold: supervise.HoldBackground, Generation: 1}
	wantLines := func(when string, n int) []map[string]any {
		t.Helper()
		lines := operatorLines(t, r.logs)
		if len(lines) != n {
			t.Fatalf("%s the daemon wrote %d lines to the operator, want %d: %v", when, len(lines), n, lines)
		}
		return lines
	}
	r.tell(worker, held)
	r.clock.advance(tellerLimit - time.Second)
	r.tell(worker, held)
	wantLines("at the limit less a second", 0)
	r.clock.advance(time.Second)
	r.tell(worker, held)
	wantLines("at the limit", 0)
	r.clock.advance(time.Second)
	told := r.clock.Now()
	r.tell(worker, held)

	line := wantLines("at the limit and a second", 1)[0]
	if line["level"] != "WARN" || line["claim"] != string(worker.Token) || line["issue"] != tellerRoot ||
		line["role"] != string(claim.RoleImplementer) || line["task"] != tellerTask {
		t.Errorf("the line to the operator is %v, want at WARN naming %s, %s, the implementer and %s", line, worker.Token, tellerRoot, tellerTask)
	}
	if since, _ := time.Parse(time.RFC3339Nano, fmt.Sprint(line["heldSince"])); !since.Equal(tellerStart) {
		t.Errorf("the line names the hold's start %v, want %s", line["heldSince"], tellerStart)
	}
	telling, _ := line["telling"].(string)
	wantSentences(t, telling, []string{
		"The plugin refresh of implementer on " + tellerRoot + " is held since " + tellerStartText + ".",
		"The limit is " + tellerLimitText + ".",
		"Reason: the process reported that its background work runs.",
		"Last report: none for this launch.",
		"Task " + tellerTask + " (implementing) waits for the refresh.",
		"The hold continues and the work continues.",
		operatorActions(worker.Token, false),
		heldLastSentence,
	})
	r.wantHold(worker.Token, 1, tellerStart, told)
	since := r.heldSince(worker.Token, 1)
	if !r.marked(refreshHoldEventID(worker.Token, 1, since)) || !r.marked(refreshHoldTaskEventID(worker.Token, 1, since, tellerTask)) {
		t.Errorf("the once-only marks of the telling and of %s are not both written", tellerTask)
	}

	r.clock.advance(time.Hour)
	r.tell(worker, held)
	wantLines("at a later decision", 1)
	r.s = r.noWorkflow()
	r.tell(worker, held)
	wantLines("after a restart", 1)

	later := withWaitingTask(worker, "outbox:9", phase.Implementing, r.clock.Now())
	r.clock.advance(tellerLimit)
	r.tell(later, held)
	wantLines("at the waiting task's limit", 1)
	r.clock.advance(time.Second)
	r.tell(later, held)
	second := wantLines("past the waiting task's limit", 2)[1]
	if second["task"] != "outbox:9" || !strings.Contains(fmt.Sprint(second["telling"]), "Task outbox:9 (implementing) waits for the refresh.") {
		t.Errorf("the second line to the operator is %v, want it to name outbox:9", second)
	}
	r.tell(later, held)
	r.s = r.noWorkflow()
	r.tell(later, held)
	r.tell(worker, held)
	wantLines("after later decisions and a restart", 2)
	if rows := r.outboxRowCount(); rows != 0 {
		t.Errorf("the outbox holds %d rows, want none in a deployment with no workflow", rows)
	}
}

// A deployment with no workflow writes its line to the operator only once the transaction that
// marks the telling commits: where the store refuses that commit, no line is written, neither the
// telling's once-only mark nor the hold's told mark stays, and one Warn line says the telling could
// not be written. The next decision, once the store commits again, writes the one line.
func TestADaemonWithNoWorkflowWritesNoLineForATellingItsStoreDoesNotCommit(t *testing.T) {
	t.Parallel()
	r := newHeldRig(t)
	worker := r.heldWorker()
	r.s = r.noWorkflow()
	held := supervise.RefreshHeld{Hold: supervise.HoldBackground, Generation: 1}
	r.tell(worker, held)
	r.clock.advance(tellerLimit + time.Second)
	// A deferred trigger refuses the transaction at its commit, after every statement of the
	// telling ran, so only a line that waits for the commit stays unwritten.
	for _, statement := range []string{
		`create function refuse_at_commit() returns trigger language plpgsql as $$ begin raise exception 'refused at commit'; end $$`,
		`create constraint trigger refuse_at_commit after insert on processed_events deferrable initially deferred for each row execute function refuse_at_commit()`,
	} {
		if _, err := r.pool.Exec(r.ctx, statement); err != nil {
			t.Fatalf("refuse the store's commits: %v", err)
		}
	}
	r.tell(worker, held)
	if lines := operatorLines(t, r.logs); len(lines) != 0 {
		t.Fatalf("the daemon wrote %d lines to the operator of a telling whose commit the store refused, want none: %v", len(lines), lines)
	}
	if warned := r.warnings(); len(warned) != 1 {
		t.Fatalf("the teller wrote %d Warn lines of the telling whose commit the store refused, want one: %v", len(warned), warned)
	}
	since := r.heldSince(worker.Token, 1)
	if r.marked(refreshHoldEventID(worker.Token, 1, since)) {
		t.Errorf("the once-only mark of the telling whose commit the store refused stayed")
	}
	r.wantHold(worker.Token, 1, tellerStart, time.Time{})

	if _, err := r.pool.Exec(r.ctx, `drop trigger refuse_at_commit on processed_events`); err != nil {
		t.Fatalf("take the commit refusal away: %v", err)
	}
	told := r.clock.Now()
	r.tell(worker, held)
	if lines := operatorLines(t, r.logs); len(lines) != 1 {
		t.Fatalf("once the store commits again the daemon wrote %d lines to the operator, want one: %v", len(lines), lines)
	}
	r.wantHold(worker.Token, 1, tellerStart, told)
	if !r.marked(refreshHoldEventID(worker.Token, 1, since)) {
		t.Errorf("the once-only mark of the telling is not written once the store commits")
	}
}

// The message of a telling its owner did not take, built at its largest as the outbox posts it (the
// telling, why the owner did not take it, the operator's commands and the outbox's own marker,
// record.LongestPost), is within Dispatch's block and body bounds: for a phase worker and a root's
// architect, with a role name and an issue key at their longest, a failed read's error past the
// daemon's cut of a far side's error text (storetext.FarSideErrorRunes), the longest delivery id,
// the longest reason the endings give, and a report that repeats the longest known kind up to the
// activity route's 1 MiB request bound or whose read failed with that error. The telling names the
// report's kinds with repeats removed, each once in the order each first appears, and reads a
// report with no repeats as it always did.
func TestAHeldRefreshTellsItsOwnerByAMessageWithinDispatchsBounds(t *testing.T) {
	t.Parallel()
	const issue = "ABCDEFGHIJ-9223372036854775807"
	huge := errors.New(strings.Repeat("e", 40000))
	var repeated []string
	for size := 0; size <= 1<<20; size += len(`"claude-background-task",`) {
		repeated = append(repeated, "claude-background-task")
	}
	whys := []string{"the architect stopped with its finished tree", "its claim has failed, retired, or is not supervised",
		"its tree lingers or has closed", "the issue has no architect the notice can reach",
		"its architect's session does not take the notice's delivery mode", "the listener's NATS grant denied the forward to its architect",
		"the notice was sent again the most times a notice is", "the listener refused the message itself", "its architect's claim is suspended"}
	longest := slices.MaxFunc(whys, func(a, b string) int { return len(a) - len(b) })
	architect, err := claim.NewToken("legion", issue, claim.RoleArchitect)
	if err != nil {
		t.Fatalf("the architect's token: %v", err)
	}
	for _, kind := range []struct {
		name string
		role claim.Role
		root bool
	}{
		{name: "a phase worker", role: claim.Role("r" + strings.Repeat("o", 31))},
		{name: "a root's architect", role: claim.RoleArchitect, root: true},
	} {
		for _, report := range []struct {
			name      string
			report    supervise.ActivityReport
			reported  bool
			reportErr error
		}{
			{name: "a report that repeats one kind", report: supervise.ActivityReport{At: tellerStart, Background: true, Kinds: repeated}, reported: true},
			{name: "a report whose read failed", reportErr: huge},
		} {
			t.Run(kind.name+", "+report.name, func(t *testing.T) {
				t.Parallel()
				held, err := claim.AgentToken("legion", issue, claim.Agent(kind.role))
				if err != nil {
					t.Fatalf("the held claim's token: %v", err)
				}
				tree := ""
				if kind.root {
					tree = issue
				}
				c := supervise.Claim{Token: held, Role: kind.role, Issue: issue, Tree: tree}
				telling := heldTelling{role: kind.role, issue: issue, since: tellerStart, limit: tellerLimit, hold: supervise.HoldReadFailed, holdErr: huge,
					report: report.report, reported: report.reported, reportErr: report.reportErr,
					task: &supervise.Delivery{ID: "outbox:9223372036854775807", Phase: phase.Implementing}, actions: heldRefreshActions(c, false)}
				words := unheardTellingWords(telling.reason(), architect, longest, heldOperatorActs(held, kind.root))
				if over := dispatchbody.Check(record.LongestPost(words)); over != nil {
					t.Fatalf("the message at its largest (%d bytes) is one Dispatch refuses: %v", len(words), over)
				}
			})
		}
	}
	t.Run("the report's kinds with repeats removed", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			kinds []string
			want  string
		}{
			{kinds: []string{"subagent", "async-job", "subagent", "claude-background-task", "async-job", "subagent"},
				want: "Last report: " + tellerStartText + ", background work runs (subagent, async-job, claude-background-task)."},
			{kinds: []string{"async-job", "subagent"}, want: "Last report: " + tellerStartText + ", background work runs (async-job, subagent)."},
			{kinds: repeated, want: "Last report: " + tellerStartText + ", background work runs (claude-background-task)."},
		} {
			telling := heldTelling{report: supervise.ActivityReport{At: tellerStart, Background: true, Kinds: tc.kinds}, reported: true}
			if got := telling.lastReport(); got != tc.want {
				t.Errorf("the telling of a report of %d kinds reads %.200q, want %q", len(tc.kinds), got, tc.want)
			}
		}
	})
}
