package daemon

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// A release's teardown reads the claims' machines on their published views under the runtime's pod
// lock, and then the store's stopped rows in the transaction that commits the release
// (store.Store.CommitIssueRelease's PauseStopFence). A stop whose record commits between the two
// reads is read by the commit, which cancels the release; a stop after the commit finds the release
// committed. A machine in a decision at the views' reading keeps the pod for that attempt, since the
// decision can be a stop it has not published yet. The rig is stopReadRig's, the idle release of
// P, which no stop covered when the pass marked it, so its check is the implementer's ordinary read.

// The idle release of P over the implementer's ordinary read. The teardown reads the claims' views
// under the runtime's pod lock and finds no stop and no machine in a decision; then, after that
// reading and just before the transaction that commits the release (commitWatch.before), the stop
// of a pause of LEGION lands, recorded as the stop transaction records it (stopRowIn):
//
// a_stop_row_names_P: the commit reads the row and cancels the release with the hold
// pause_stopped_after_check: the runtime asked once and refused, so it took nothing, no read
// committed the release, the mark goes, no release is recorded, and one line names the issue, P,
// the ordinary read and that hold. The next pass reads every head of P.
//
// a_stop_row_that_names_no_pod: a row written with no pod known covers whatever pod the issue has,
// so the commit cancels the release the same way.
//
// control:_a_stop_row_names_another_pod and control:_no_stop: the commit reads no stop of P, and
// the teardown takes P over the ordinary read, once, with one commit.
//
// Where the stops are read only before the commit's transaction, a stop row naming P that lands
// there is in neither read, and the release commits and takes P.
func TestAPauseStopCommittedBetweenTheTeardownsViewsAndItsCommitCancelsTheRelease(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		// stop is whether a stop row lands before the commit, and pod the pod it names, "" for none.
		stop  bool
		pod   string
		keeps bool
	}{
		{name: "a stop row names P", stop: true, pod: stoppedReleasePod, keeps: true},
		{name: "a stop row that names no pod", stop: true, pod: "", keeps: true},
		{name: "control: a stop row names another pod", stop: true, pod: stoppedReleaseOtherPod},
		{name: "control: no stop"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			rig, logs, watch := stopReadRig(t)
			landed := false
			if c.stop {
				watch.before = func() {
					if views := rig.runner.stopViewsOf(rig.issue.Key); views.deciding.token != "" || views.owed.Covers(stoppedReleasePod) {
						t.Errorf("the claims' views just before the commit = %+v, want no machine deciding and no stop owed: the stop lands in the store alone", views)
					}
					rig.stopRowIn(t, c.pod)
					landed = true
				}
			}

			queued := rig.queuedBy(t, func() { rig.w.releaseIdlePods(ctx) })
			if want := []string{"issue_bundle", "supervise:release", "issue_release"}; !slices.Equal(queued, want) {
				t.Fatalf("queued rows = %v, want the workspace check, the implementer's stop and the teardown", queued)
			}
			var teardown record.IssueRelease
			rig.queuedPayload(t, record.OutboxKindIssueRelease, &teardown)
			if teardown.PodUID != stoppedReleasePod || teardown.ReadScope != shimwire.ReadScopeOrdinary {
				t.Fatalf("the marked teardown = %+v, want one bound to P after the ordinary read: no stop covered P at the pass", teardown)
			}

			rig.drain(t)

			if c.stop && !landed {
				t.Fatal("no commit of the release reached the store, so the stop never landed between the views and the commit")
			}
			if c.keeps {
				rig.wantCancelledAfterCheck(t, logs, watch, shimwire.ReadScopeOrdinary, idleRigIdleCancel)
				rig.wantNextIdlePassReadsEveryHead(t)
				return
			}
			if asked, suspended := rig.rt.teardownsAsked(), rig.rtSuspended(); !slices.Equal(asked, []string{"ReleaseIssue"}) || suspended != 1 {
				t.Fatalf("the runtime was asked for the teardowns %v and took %d pods, want P's one release: no stop covers P", asked, suspended)
			}
			if commits := watch.commits.Load(); commits != 1 {
				t.Errorf("the runtime's read committed the release %d times, want once", commits)
			}
			if lines := loggedMessages(t, logs.String(), pauseStoppedAfterCheckLine); len(lines) != 0 {
				t.Errorf("the teardown logged %+v, want no cancel: no stop covers P", lines)
			}
			if released := loggedMessages(t, logs.String(), idleRigIdleTeardown); len(released) != 1 || released[0]["workspaceReadScope"] != shimwire.ReadScopeOrdinary {
				t.Errorf("the release was logged %+v, want once, naming the ordinary read", released)
			}
		})
	}
}

// The idle release of P over the launcher's clean read of every head of its disk, since a stop of
// a pause that stopped the implementer covered P when the pass marked it (stoppedInReleasePod).
// Another stop row naming P lands after the teardown's views and before its commit. A clean read of
// every head counts whatever a stopped role left, so the commit reads no stop at all and the
// teardown takes P, with one commit, and its lines name the read of every head.
func TestAPauseStopCommittedBeforeTheCommitLetsAReleaseOverACleanReadOfEveryHeadGo(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig, _, watch := stopReadRig(t)
	logs := stoppedInReleasePod(t, rig, stoppedReleaseCase{name: "a clean read of every head"})
	landed := false
	watch.before = func() {
		rig.stopRowIn(t, stoppedReleasePod)
		landed = true
	}

	rig.queuedBy(t, func() { rig.w.releaseIdlePods(ctx) })
	rig.wantEveryHeadMarked(t)
	rig.drain(t)

	if !landed {
		t.Fatal("no commit of the release reached the store, so the stop never landed between the views and the commit")
	}
	rig.wantReadOnceWhole(t)
	rig.wantReleasedAfterEveryHead(t, logs, idleRigIdleTeardown)
	if commits := watch.commits.Load(); commits != 1 {
		t.Errorf("the runtime's read committed the release %d times, want once", commits)
	}
	if lines := loggedMessages(t, logs.String(), pauseStoppedAfterCheckLine); len(lines) != 0 {
		t.Errorf("the teardown logged %+v, want no cancel: the read of every head was clean", lines)
	}
}

// The idle release's teardown commits the release and takes P, and a later step of the runtime
// fails, so its row runs again (failsAfterAuthorize). A stop row naming P lands between the two
// attempts. The release was committed before the stop, which cannot undo it: the next attempt reads
// the release committed, asks the runtime again, records the release once and cancels nothing.
func TestAPauseStopAfterTheCommitFindsTheReleaseCommitted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig, logs, watch := stopReadRig(t)
	rig.rt.failsAfterAuthorize = 1
	teardown := rig.heldTeardown(t)
	if err := rig.runner.execute(ctx, teardown); err == nil {
		t.Fatal("the teardown's first attempt succeeded, want the runtime's error after it took the pod")
	}
	if commits := watch.commits.Load(); commits != 1 || !rig.marked(t) || len(rig.records(t).Releases) != 0 {
		t.Fatalf("after the first attempt the release was committed %d times, the mark stands = %t and the releases = %+v; want one commit, the mark left and no record",
			commits, rig.marked(t), rig.records(t).Releases)
	}
	rig.stopRowIn(t, stoppedReleasePod)

	if err := rig.runner.execute(ctx, teardown); err != nil {
		t.Fatalf("the teardown's next attempt: %v", err)
	}
	records := rig.records(t)
	if asked := rig.rt.teardownsAsked(); rig.marked(t) || len(records.Releases) != 1 || len(records.Holds) != 0 ||
		!slices.Equal(asked, []string{"ReleaseIssue", "ReleaseIssue"}) {
		t.Fatalf("after the next attempt the mark stands = %t, the releases = %+v, the holds = %+v and the runtime was asked %v; want the release finished: no mark, one release, no hold, and the runtime asked again",
			rig.marked(t), records.Releases, records.Holds, asked)
	}
	if lines := loggedMessages(t, logs.String(), pauseStoppedAfterCheckLine); len(lines) != 0 {
		t.Errorf("the teardown logged %+v, want no cancel of a committed release", lines)
	}
}

// gatedBrokenStop is a project pause's stop transaction (supervise.Deps.PauseStopped) that holds
// the machine that runs it in its decision: it signals entered, without waiting, as it begins,
// waits until gate is closed, and then fails with a connection failure (brokenConnection), as the
// store failed the stop in the reproduction, so the machine owes the stop.
func gatedBrokenStop() (stop func(context.Context, supervise.Claim, supervise.PauseStop) error, entered <-chan struct{}, gate chan struct{}) {
	began := make(chan struct{}, 1)
	gate = make(chan struct{})
	stop = func(context.Context, supervise.Claim, supervise.PauseStop) error {
		select {
		case began <- struct{}{}:
		default:
		}
		<-gate
		return brokenConnection()
	}
	return stop, began, gate
}

// decidingStop stages the tester's machine running in P beside the implementer, whose pause stop
// is held inside the machine's decision: the stop's transaction waits until it is let go, and then
// fails with a connection failure (brokenConnection), as the store failed it in the reproduction,
// so the machine owes the stop, naming P. The tester's machine writes its claim to a store of its
// own (outboxClaimStore), as owedStopDuringCheck's does, so the rig's store holds no row of the
// tester. start opens a pause of LEGION, has its stop reach the tester on a goroutine of its own,
// waits until the stop's transaction holds the decision open, and ends the pause: the machine is
// in that decision, owes nothing yet and the store holds no row of the stop. finish lets the
// transaction fail and waits for the decision to end with the stop owed.
func decidingStop(t *testing.T, rig *idleRig) (start, finish func()) {
	t.Helper()
	flag := &orderPause{}
	held, entered, gate := gatedBrokenStop()
	machine, tester := launchedTesterWith(t, rig, flag.Paused, held)
	stopped := make(chan error, 1)
	start = func() {
		t.Helper()
		pause := openLegionPause(t, rig.pool, time.Now().UTC())
		flag.id.Store(pause)
		go func() { stopped <- stopForPause(context.Background(), machine, tester, pause) }()
		testwait.Receive(t, "the tester's pause stop to reach its transaction, inside the machine's decision", entered)
		endLegionPause(t, rig.pool, pause, time.Now().UTC())
		flag.id.Store(0)
		if machine.Deciding() == nil || len(machine.OwedPauseStops()) != 0 {
			t.Fatalf("the tester's machine decides %v and owes %+v, want it deciding the stop and owing nothing yet", machine.Deciding(), machine.OwedPauseStops())
		}
	}
	finish = func() {
		t.Helper()
		close(gate)
		if err := testwait.Receive(t, "the tester's pause stop to answer once its transaction failed", stopped); err == nil {
			t.Fatal("the pause's stop of the tester answered nil, want the failure of its transaction")
		}
		testwait.Eventually(t, "the tester's machine to decide nothing", func() bool { return machine.Deciding() == nil })
		if owed := machine.OwedPauseStops(); len(owed) != 1 || owed[0].PodUID != stoppedReleasePod {
			t.Fatalf("the tester's machine owes the stops %+v, want the one stop in P", owed)
		}
	}
	return start, finish
}

// A machine of the issue's claims in a decision at the teardown's reading of the claims' views
// keeps P for that attempt, whatever the release's check read: the decision here is the pause's
// stop of the tester, whose transaction has not answered, so the machine owes nothing yet, its view
// does not show the stop, and the store holds no row of it. The teardown takes nothing, commits
// nothing, records no hold and leaves the mark, and its row waits (wait.ErrWaiting), logged as such
// with why. The machine's decision then ends with the stop owed, naming P, and the row's next
// attempt reads it on the views:
//
// over_the_ordinary_read: the owed stop covers P, so the teardown cancels the release with the hold
// pause_stopped_after_check and takes nothing.
//
// over_a_clean_read_of_every_head: the read counted whatever a stopped role left, so the owed stop
// keeps nothing and the teardown takes P; the decision kept P all the same at the first attempt.
//
// Where the teardown reads no machine's decision, the first attempt commits the release and takes
// P while the tester's stop is in flight.
func TestAMachineInADecisionAtTheTeardownsViewsKeepsThePod(t *testing.T) {
	t.Parallel()
	for _, everyHead := range []bool{false, true} {
		name := "over the ordinary read"
		if everyHead {
			name = "over a clean read of every head"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			rig, logs, watch := stopReadRig(t)
			if everyHead {
				logs = stoppedInReleasePod(t, rig, stoppedReleaseCase{name: "a clean read of every head"})
			}
			start, finish := decidingStop(t, rig)
			rig.w.releaseIdlePods(ctx)
			var teardown record.IssueRelease
			rig.queuedPayload(t, record.OutboxKindIssueRelease, &teardown)
			if want := shimwire.ReadScope(everyHead); teardown.ReadScope != want {
				t.Fatalf("the marked teardown = %+v, want the scope %s", teardown, want)
			}
			holdTeardownBack(t, rig)
			rig.drain(t)
			if got := rig.machine.Claim(); !got.Released() || !rig.marked(t) {
				t.Fatalf("the implementer = %s by %s and the mark stands = %t; want the release checked and stopped, its teardown to come", got.State, got.SuspendedBy, rig.marked(t))
			}

			start()
			teardownDueAgain(t, rig, false)
			rig.drain(t)

			if asked, suspended := rig.rt.teardownsAsked(), rig.rtSuspended(); !slices.Equal(asked, []string{"ReleaseIssue"}) || rig.rt.refusals() != 0 || suspended != 0 {
				t.Fatalf("the runtime was asked for the teardowns %v, refused %d and took %d pods; want one teardown that took nothing and was answered no act at all: a machine of the issue was deciding",
					asked, rig.rt.refusals(), suspended)
			}
			if commits := watch.commits.Load(); commits != 0 || !rig.marked(t) {
				t.Fatalf("the release was committed %d times and the mark stands = %t, want no commit and the mark left", commits, rig.marked(t))
			}
			if records := rig.records(t); len(records.Releases) != 0 || len(records.Holds) != 0 {
				t.Fatalf("releases = %+v and holds = %+v, want neither: the teardown waits", records.Releases, records.Holds)
			}
			waited := false
			for _, line := range loggedMessages(t, logs.String(), "outbox row waits") {
				why, _ := line["error"].(string)
				waited = waited || (line["kind"] == string(record.OutboxKindIssueRelease) && strings.Contains(why, teardownDecidingWait))
			}
			if !waited {
				t.Errorf("the teardown's row was logged waiting %+v, want once with why: %q", loggedMessages(t, logs.String(), "outbox row waits"), teardownDecidingWait)
			}

			finish()
			teardownDueAgain(t, rig, false)
			rig.drain(t)

			if asked := rig.rt.teardownsAsked(); !slices.Equal(asked, []string{"ReleaseIssue", "ReleaseIssue"}) {
				t.Fatalf("the runtime was asked for the teardowns %v, want the teardown asked again once the decision ended", asked)
			}
			if everyHead {
				if rig.rtSuspended() != 1 || watch.commits.Load() != 1 || rig.marked(t) {
					t.Fatalf("the runtime took %d pods, the release was committed %d times and the mark stands = %t; want P taken once over the clean read of every head",
						rig.rtSuspended(), watch.commits.Load(), rig.marked(t))
				}
				return
			}
			hold := workflow.IdleHoldPauseStoppedAfterCheck
			if rig.rtSuspended() != 0 || rig.rt.refusals() != 1 || watch.commits.Load() != 0 || rig.marked(t) {
				t.Fatalf("the runtime took %d pods and was refused %d times, the release was committed %d times and the mark stands = %t; want the teardown refused once, nothing taken or committed, and the mark gone",
					rig.rtSuspended(), rig.rt.refusals(), watch.commits.Load(), rig.marked(t))
			}
			if records := rig.records(t); len(records.Releases) != 0 || len(records.Holds) != 1 || records.Holds[0].Reason != hold.String() {
				t.Errorf("releases = %+v and holds = %+v, want no release and the one %s", records.Releases, records.Holds, hold)
			}
			if lines := loggedMessages(t, logs.String(), pauseStoppedAfterCheckLine); len(lines) != 1 || lines[0]["pod"] != stoppedReleasePod ||
				lines[0]["hold"] != hold.String() {
				t.Errorf("the teardown logged %+v, want one line naming P and the hold %s", lines, hold)
			}
		})
	}
}

// A release's teardown row that binds no pod (record.IssueRelease.PodUID ""), as a release a daemon
// before the row's pod field wrote, or a pass whose runtime could not name the pod, still fences
// the pod: the teardown hands the commit's stop fence the pod the runtime holds now (livePod). A
// row older than its scope field names no scope either, and the idle release reads it as its
// ordinary read (teardownScope). The pass marks the idle release of P over the implementer's
// ordinary read, and the rig rewrites the queued teardown row as such a row; a stop row naming P
// lands after the release's check and before its teardown (stopRowIn):
//
// a_row_that_binds_no_pod and a_row_older_than_its_scope_field: the commit reads the stop over P
// and cancels the release with the hold pause_stopped_after_check, and the teardown takes nothing
// (wantCancelledAfterCheck).
//
// control:_no_stop: the teardown commits the release and takes P once.
//
// Where the teardown hands the fence the row's own pod, "", the fence reads no stop, and the
// teardown takes P over an ordinary read that a stopped role's work on another head escapes.
func TestATeardownRowThatBindsNoPodFencesThePodTheRuntimeHolds(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name      string
		dropScope bool
		stop      bool
	}{
		{name: "a row that binds no pod", stop: true},
		{name: "a row older than its scope field", dropScope: true, stop: true},
		{name: "control: no stop"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			rig, logs, watch := stopReadRig(t)
			queued := rig.queuedBy(t, func() { rig.w.releaseIdlePods(ctx) })
			if want := []string{"issue_bundle", "supervise:release", "issue_release"}; !slices.Equal(queued, want) {
				t.Fatalf("queued rows = %v, want the workspace check, the implementer's stop and the teardown", queued)
			}
			dropped := `payload - 'podUid'`
			if c.dropScope {
				dropped = `payload - 'podUid' - 'readScope'`
			}
			if _, err := rig.pool.Exec(ctx, `update outbox set payload = `+dropped+` where issue = $1 and kind = 'issue_release'`, rig.issue.Key); err != nil {
				t.Fatalf("rewrite the queued teardown as a row that binds no pod: %v", err)
			}
			var teardown record.IssueRelease
			rig.queuedPayload(t, record.OutboxKindIssueRelease, &teardown)
			if teardown.PodUID != "" || (teardown.ReadScope == "") != c.dropScope {
				t.Fatalf("the rewritten teardown = %+v, want it to bind no pod and to name its scope %t", teardown, !c.dropScope)
			}
			holdTeardownBack(t, rig)
			rig.drain(t)
			if got := rig.machine.Claim(); !got.Released() || !rig.marked(t) {
				t.Fatalf("the implementer = %s by %s and the mark stands = %t; want the release checked and stopped, its teardown to come", got.State, got.SuspendedBy, rig.marked(t))
			}

			if c.stop {
				rig.stopRowIn(t, stoppedReleasePod)
			}
			teardownDueAgain(t, rig, false)
			rig.drain(t)

			if c.stop {
				rig.wantCancelledAfterCheck(t, logs, watch, shimwire.ReadScopeOrdinary, idleRigIdleCancel)
				return
			}
			if asked, suspended := rig.rt.teardownsAsked(), rig.rtSuspended(); !slices.Equal(asked, []string{"ReleaseIssue"}) || suspended != 1 {
				t.Fatalf("the runtime was asked for the teardowns %v and took %d pods, want P's one release: no stop covers P", asked, suspended)
			}
			if commits := watch.commits.Load(); commits != 1 {
				t.Errorf("the runtime's read committed the release %d times, want once", commits)
			}
			if released := loggedMessages(t, logs.String(), idleRigIdleTeardown); len(released) != 1 || released[0]["workspaceReadScope"] != shimwire.ReadScopeOrdinary {
				t.Errorf("the release was logged %+v, want once, naming the ordinary read", released)
			}
		})
	}
}
