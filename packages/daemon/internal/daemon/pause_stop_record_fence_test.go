package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Decision 2 of dispatch://INFRA-6576/comment/6cc0f99d-20d7-4a2c-8944-f0e98955c1ef at the record of
// a replacement (store.PauseStopFence): the record is the daemon's last write before the runtime
// acts, and it reads the store's stopped rows in its own transaction, after the issue's pause lock.
// A stop whose record commits after the replacement's last reading of the stops and before the
// record refuses the record over any read but the clean read of every head of the pod's disk: no
// record is written and the runtime is asked for no deletion. Each case holds a pause's stop
// transaction open on a connection of its own, as the stop transaction takes its locks
// (projectPause.stopTx: the issue's release mark for share, then the issue's pause lock, then the
// stop's row), so the replacement's readings before the record find no stop and the record waits
// for that lock; the stop then commits. Over a drift that breaks the pod, a contract below the floor
// (floorDrift), no hold and no stop covers P before the stop, so the round reads P's disk through its
// launcher's ordinary read.

// recordFenceOtherPod is a pod Q of the issue other than P, which a control's stop names.
const recordFenceOtherPod = "5c2a9e7b-3d14-4f6a-8b0c-1e9d7f3a2c64"

// heldStop is a pause's stop transaction of the issue's reviewer on a connection of its own: the
// issue's release mark for share and the issue's pause lock taken, and the stop's row naming a pod
// written and not committed, under a pause of LEGION that has ended.
type heldStop struct {
	t  *testing.T
	tx pgx.Tx
}

// holdStopIn opens a held stop of the reviewer in pod (heldStop). The test's cleanup rolls back
// whatever it did not commit.
func holdStopIn(t *testing.T, rig *podUpdateRig, pod string) *heldStop {
	t.Helper()
	ctx := context.Background()
	at := time.Now().UTC().Truncate(time.Microsecond)
	pause := openLegionPause(t, rig.pool, at.Add(-time.Minute))
	endLegionPause(t, rig.pool, pause, at)
	records, err := rig.st.PodRecordsOf("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	tx, err := rig.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if err := records.LockReleaseMark(ctx, tx, podUpdateIssue); err != nil {
		t.Fatalf("the held stop's lock of the release mark: %v", err)
	}
	if err := store.LockIssueForPause(ctx, tx, podUpdateIssue); err != nil {
		t.Fatalf("the held stop's pause lock: %v", err)
	}
	if _, err := store.RecordPauseStoppedTx(ctx, tx, store.Pause{ID: pause, Project: "LEGION"},
		store.PauseStopClaim{Claim: mustClaimToken(t, podUpdateIssue, claim.RoleReviewer), Issue: podUpdateIssue, Role: claim.RoleReviewer},
		pod, at, false); err != nil {
		t.Fatalf("the held stop's row: %v", err)
	}
	return &heldStop{t: t, tx: tx}
}

// commit commits the held stop.
func (h *heldStop) commit() {
	h.t.Helper()
	if err := h.tx.Commit(context.Background()); err != nil {
		h.t.Fatalf("commit the held stop: %v", err)
	}
}

// awaitRecordWaitsOnTheStop waits until a session waits on the issue's pause lock that the held
// stop holds: the replacement's record, which takes that lock before it reads the stops.
func (r *podUpdateRig) awaitRecordWaitsOnTheStop() {
	r.t.Helper()
	testwait.Eventually(r.t, "the record of the replacement to wait on the issue's pause lock the held stop holds", func() bool {
		return waitingOnThePauseLock(r.t, r.pool, podUpdateIssue)
	})
}

// The tester's launch into the round's pod P, with no process in P, replaces P as the round's own
// (roundPodEndsAtLaunch) once its readings, the second after the launcher's read of P's disk
// (launchReadAgain), find nothing that keeps P. A held stop names a pod while the launch reads:
//
// a_stop_of_P_commits_while_the_record_waits: the record reads the stop and is refused, so the launch
// writes no record, the runtime deletes nothing, and the launch keeps P and says why
// (launchRecordFencedReason).
//
// control:_a_stop_of_another_pod_commits_while_the_record_waits: the record waits for the stop, reads
// it, finds P uncovered, and the launch replaces P.
//
// control:_a_clean_read_of_every_head_of_a_covered_P: a stop of an ended pause named P before the
// launch, so its launcher read every head of P's disk and found nothing; the record reads no stop
// over that read and takes no lock, so it is written while the held stop of P stands, and the launch
// replaces P.
//
// Where the record reads no stops, the first case records the replacement and the runtime replaces
// P over the ordinary read.
func TestALaunchsRecordOfTheRoundsReplacementReadsAStopThatCommittedAfterItsLastReading(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		covered bool
		pod     string
		waits   bool
		keeps   bool
	}{
		{name: "a stop of P commits while the record waits", pod: podUpdatePod, waits: true, keeps: true},
		{name: "control: a stop of another pod commits while the record waits", pod: recordFenceOtherPod, waits: true},
		{name: "control: a clean read of every head of a covered P", covered: true, pod: podUpdatePod},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			floor := floorDrift(t)
			rig, _ := newStoppedPodRig(t, podUpdateRigOptions{}, floor,
				overFloor(releasedUnasked(claim.RoleImplementer), floor), overFloor(answeredThenSuspended(claim.RoleTester), floor))
			if tc.covered {
				rig.stoppedInPod(claim.RoleImplementer, podUpdatePod)
			}
			held := holdStopIn(t, rig, tc.pod)
			tester, token := rig.machineOf(claim.RoleTester), rig.tokens[claim.RoleTester]
			rig.intoRoundPod(claim.RoleTester)
			resumed := make(chan error, 1)
			go func() {
				resumed <- tester.Handle(rig.worker(), supervise.RequestResume{Claim: token, By: supervise.SuspendedByOperator})
			}()
			if tc.waits {
				rig.awaitRecordWaitsOnTheStop()
				if made := rig.podDeletions(); len(made) != 0 {
					t.Fatalf("the runtime deleted the pod by %q while the record waited, want nothing before the record", made)
				}
			}
			held.commit()
			if err := testwait.Receive(t, "the tester's resume", resumed); err != nil {
				t.Fatalf("the tester's resume: %v", err)
			}
			testwait.Eventually(t, "the launch of the tester to answer the round over the pod", func() bool {
				return len(rig.launchKeptBecause(claim.RoleTester)) > 0 || len(rig.rt.CallsOf("ReplaceRoundPodAtLaunch")) > 0
			})

			wantRead := "launcher, ordinary"
			if tc.covered {
				wantRead = "launcher, every head"
			}
			if got := rig.readScopes(); !slices.Equal(got, []string{wantRead}) {
				t.Errorf("the pod's workspace was read %q, want %q", got, []string{wantRead})
			}
			if !tc.keeps {
				if made := rig.podDeletions(); !slices.Equal(made, []string{"ReplaceRoundPodAtLaunch"}) {
					t.Fatalf("the runtime deleted the pod by %q, want the launch's one replacement: no stop the record reads refuses it", made)
				}
				return
			}
			if made, records := rig.podDeletions(), rig.replacementRecords(); len(made) != 0 || records != 0 {
				t.Fatalf("the runtime deleted the pod by %q and the store holds %d records, want neither: the stop committed before the record covers P", made, records)
			}
			if reasons := rig.launchKeptBecause(claim.RoleTester); len(reasons) != 1 || !strings.Contains(reasons[0], launchRecordFencedReason) {
				t.Errorf("the launch kept the pod because %q, want once because %q", reasons, launchRecordFencedReason)
			}
		})
	}
}

// The round's replacement by issue of P, with no process in P (the implementer suspended unasked,
// the tester answered and suspended), reads P's disk through its launcher, the ordinary read, which
// counts no commit that no working copy and no bookmark reaches, and finds nothing. A held stop
// names a pod while the replacement reads:
//
// a_stop_of_P_commits_while_the_record_waits: the record reads the stop and is refused, so no
// record is written and the runtime is asked for no replacement at all, and the daemon says why
// (replacementFencedLine). The round stays open, and the next sweep, whose reading of the stops
// finds the stop, reads every head of P's disk, finds the commit no bookmark names and keeps P.
//
// control:_a_stop_of_another_pod_commits_while_the_record_waits: the record waits for the stop,
// finds P uncovered, and the runtime replaces P by issue.
//
// Where the record reads no stops, the replacement is recorded and the runtime is asked to replace
// P, which only its last word under the pod's launch turn refuses.
func TestARoundsRecordOfAReplacementByIssueReadsAStopThatCommittedAfterItsLastReading(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		pod   string
		keeps bool
	}{
		{name: "a stop of P commits while the record waits", pod: podUpdatePod, keeps: true},
		{name: "control: a stop of another pod commits while the record waits", pod: recordFenceOtherPod},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			floor := floorDrift(t)
			rig, disk := newStoppedPodRig(t, podUpdateRigOptions{}, floor,
				overFloor(releasedUnasked(claim.RoleImplementer), floor), overFloor(answeredThenSuspended(claim.RoleTester), floor))
			disk.holdUnbookmarked(podUpdatePod, stoppedPodCommit)
			held := holdStopIn(t, rig, tc.pod)
			swept := make(chan error, 1)
			go func() {
				ctx := rig.worker()
				claims, err := rig.sup.Claims(ctx)
				if err == nil {
					rig.s.reconcilePodUpdates(ctx, claims)
				}
				swept <- err
			}()
			rig.awaitRecordWaitsOnTheStop()
			held.commit()
			if err := testwait.Receive(t, "the sweep whose replacement by issue waited on the stop", swept); err != nil {
				t.Fatalf("the sweep's read of the claims: %v", err)
			}

			if !tc.keeps {
				if asked := rig.byIssueAsks(); len(asked) != 1 || asked[0].Method != "ReplaceIssuePod" {
					t.Fatalf("the runtime was asked to replace the pod by issue %+v, want once: no stop the record reads refuses it", asked)
				}
				return
			}
			if asked, records := rig.byIssueAsks(), rig.replacementRecords(); len(asked) != 0 || records != 0 {
				t.Fatalf("the runtime was asked to replace the pod by issue %+v and the store holds %d records, want neither: the stop committed before the record covers P", asked, records)
			}
			if lines := loggedMessages(t, rig.logs.String(), replacementFencedLine); len(lines) != 1 || lines[0]["pod"] != podUpdatePod {
				t.Fatalf("the daemon logged %+v, want one line of the record the stop refused, naming P", lines)
			}
			rig.awaitSwept(claim.RoleTester, "the update round to end", func(c supervise.Claim) bool { return c.UpdateRound == "" })
			rig.wantStoppedPodKept("found work", "launcher, ordinary", "launcher, every head")
		})
	}
}

// The record of a launch's own replacement of P (recordLaunchTakes), over a read that found a
// commit origin lacks, reads the stops in its own transaction: a stop that names P refuses it with
// runtime.ErrPauseStopCovers, which the launch reads as a keep and a wait for P's update round, and
// no record is written; a stop of another pod, or none, lets the record be written.
func TestTheRecordOfALaunchsOwnReplacementRefusesAPodAPauseStopCovers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		stop    bool
		pod     string
		refused bool
	}{
		{name: "a stop of the pod", stop: true, pod: podUpdatePod, refused: true},
		{name: "control: a stop of another pod", stop: true, pod: recordFenceOtherPod},
		{name: "control: no stop"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
			if tc.stop {
				rig.stoppedInPod(claim.RoleImplementer, tc.pod)
			}
			err := rig.s.recordLaunchTakes(rig.ctx, movedFacetTaken(rig, "launch-op", roundUnpushed, nil))
			records := rig.replacementRecords()
			if !tc.refused {
				if err != nil || records != 1 {
					t.Fatalf("the record = %v with %d records standing, want it written: no stop covers the pod", err, records)
				}
				return
			}
			if !errors.Is(err, runtime.ErrPauseStopCovers) || records != 0 {
				t.Fatalf("the record = %v with %d records standing, want runtime.ErrPauseStopCovers and no record", err, records)
			}
		})
	}
}

// A launch into the round's pod P reads the claims' machines again after the launcher's read of
// P's disk (launchReadAgain): while a pause of the project is in force, a sibling whose machine is in
// a decision keeps P, since that decision can be the pause's stop of it, which publishes nothing
// until its write has answered, so no stop is owed or recorded yet. The launching claim's own
// machine is in its launch's decision and keeps nothing. As in
// TestALaunchUnderARoundReadsThePauseHoldsAgainAfterItsWorkspaceRead, the tester launches into P and,
// while the launcher reads P's disk, a pause of LEGION opens; in the first case the pause's stop of
// the reviewer, whose launch the wake pacing parked with no process, holds the reviewer's machine in
// its decision (its transaction is held), and the tester keeps P, writes no record, deletes nothing
// and says the reviewer's decision kept P. In the control no sibling decides, and the same launch,
// under the same pause, replaces P.
func TestALaunchWhilePausedKeepsThePodForASiblingInADecision(t *testing.T) {
	t.Parallel()
	for _, deciding := range []bool{true, false} {
		name := "a sibling in a decision"
		if !deciding {
			name = "control: no sibling in a decision"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const launched, parked = claim.RoleTester, claim.RoleReviewer
			flag := &orderPause{}
			held, entered, gate := gatedBrokenStop()
			rig := newPodUpdateRigWith(t, podUpdateRigOptions{wakePace: pacedUntil(podUpdateStart.Add(4 * time.Hour)), paused: flag.Paused, pauseStopped: held},
				answeredThenSuspended(launched), podUpdateRole{role: parked, state: supervise.StateQueued})
			rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
			rig.parkLaunch(parked)

			// The hook runs on the launching machine's goroutine, inside its decision and under the
			// pod's launch turn, so it fails nothing itself: it hands what went wrong to the test.
			m, token, ctx := rig.machineOf(parked), rig.tokens[parked], rig.worker()
			stopped, hooked := make(chan error, 1), make(chan error, 1)
			rig.rt.OnWorkspaceWork(func() {
				rig.rt.OnWorkspaceWork(nil)
				pause, err := rig.pauseLegion(flag)
				if err != nil || !deciding {
					hooked <- err
					return
				}
				go func() { stopped <- stopForPause(ctx, m, token, pause) }()
				select {
				case <-entered:
					hooked <- nil
				case err := <-stopped:
					hooked <- fmt.Errorf("the reviewer's pause stop answered %v before its transaction held the decision open", err)
				case <-time.After(time.Minute):
					hooked <- errors.New("the reviewer's pause stop did not reach its transaction within a minute")
				}
			})
			rig.intoRoundPod(launched)
			rig.handle(launched, supervise.RequestResume{Claim: rig.tokens[launched], By: supervise.SuspendedByOperator})
			if err := testwait.Receive(t, "the pause and the reviewer's stop inside the launch's read of the workspace", hooked); err != nil {
				t.Fatal(err)
			}
			testwait.Eventually(t, "the launch of the tester to answer the round over the pod", func() bool {
				return len(rig.launchKeptBecause(launched)) > 0 || len(rig.rt.CallsOf("ReplaceRoundPodAtLaunch")) > 0
			})
			close(gate)
			if deciding {
				if err := testwait.Receive(t, "the reviewer's pause stop to answer once its transaction failed", stopped); err == nil {
					t.Error("the reviewer's pause stop answered nil, want the failure of its held transaction")
				}
			}

			if !deciding {
				if made := rig.podDeletions(); !slices.Equal(made, []string{"ReplaceRoundPodAtLaunch"}) {
					t.Fatalf("the runtime deleted the pod by %q, want the launch's one replacement: no sibling decides, and the launching claim's own decision keeps nothing", made)
				}
				return
			}
			if made, records := rig.podDeletions(), rig.replacementRecords(); len(made) != 0 || records != 0 {
				t.Fatalf("the runtime deleted the pod by %q and the store holds %d records, want neither: the reviewer's machine was deciding", made, records)
			}
			if reasons := rig.launchKeptBecause(launched); len(reasons) != 1 || !strings.Contains(reasons[0], "the machine of the reviewer is in a decision") {
				t.Errorf("the launch kept the pod because %q, want once because the reviewer's machine is in a decision", reasons)
			}
		})
	}
}

// A launch's own replacement or relabel of P asks the daemon at each of its readings of the stops
// what a stop of a project's pause says of P (pauseStopCovers). While a pause of LEGION is in force,
// the pause's stop of the reviewer holds the reviewer's machine in its decision (gatedBrokenStop:
// its transaction is held, and then fails), so the stop is neither owed nor recorded, and no
// stopped row names P. The daemon has the tester's launch keep P now, with no read, and says that
// the reviewer's decision keeps it: that stop's write can fail and leave no row for the record of
// the launch's replacement to read. The controls are answered that no stop covers P: the
// reviewer's own launch, whose machine is the one deciding; and the tester's, once the pause has
// ended with the stop still in its decision. When the stop's transaction then fails, the reviewer's
// machine owes the stop, which names P, and the daemon has a launcher read every head of P first.
//
// Where the answer reads no sibling in a decision, the tester's launch is answered that no stop
// covers P while the pause is in force, and would replace P over its ordinary read.
func TestALaunchsReadingOfTheStopsKeepsThePodForASiblingInADecisionWhilePaused(t *testing.T) {
	t.Parallel()
	const launching, deciding = claim.RoleTester, claim.RoleReviewer
	flag := &orderPause{}
	held, entered, gate := gatedBrokenStop()
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{paused: flag.Paused, pauseStopped: held}, readyWorker(launching), readyWorker(deciding))
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	release := sync.OnceFunc(func() { close(gate) })
	t.Cleanup(release)
	ask := func(role claim.Role) runtime.PauseStopAnswer {
		t.Helper()
		answer, err := rig.s.pauseStopCovers(rig.ctx, rig.tokens[role], podUpdateIssue, podUpdatePod)
		if err != nil {
			t.Fatalf("the daemon's reading of the stops for the %s's launch: %v", role, err)
		}
		return answer
	}

	pause := rig.mustPause(flag)
	m := rig.machineOf(deciding)
	stopped := make(chan error, 1)
	go func() { stopped <- stopForPause(rig.worker(), m, rig.tokens[deciding], pause) }()
	testwait.Receive(t, "the reviewer's pause stop to reach its transaction, inside its machine's decision", entered)
	if m.Deciding() == nil || len(m.OwedPauseStops()) != 0 {
		t.Fatalf("the reviewer's machine decides %v and owes %+v, want it deciding the stop and owing nothing yet", m.Deciding(), m.OwedPauseStops())
	}

	if answer := ask(launching); answer.Outcome != runtime.PauseStopKeepNow || !strings.Contains(answer.Why, "the machine of the reviewer is in a decision") {
		t.Fatalf("the daemon answered the tester's launch %+v while the pause is in force, want P kept now because the reviewer's machine is in a decision", answer)
	}
	if answer := ask(deciding); answer.Outcome != runtime.PauseStopNone {
		t.Errorf("the daemon answered the reviewer's own launch %+v, want no stop: the launching claim's own decision keeps nothing", answer)
	}
	rig.resumeLegion(flag, pause)
	if answer := ask(launching); answer.Outcome != runtime.PauseStopNone {
		t.Errorf("the daemon answered the tester's launch %+v once the pause ended, want no stop: no pause is in force, and the stop is neither owed nor recorded yet", answer)
	}

	release()
	if err := testwait.Receive(t, "the reviewer's pause stop to answer once its transaction failed", stopped); err == nil {
		t.Fatal("the pause's stop of the reviewer answered nil, want the failure of its transaction")
	}
	testwait.Eventually(t, "the reviewer's machine to decide nothing", func() bool { return m.Deciding() == nil })
	if owed := m.OwedPauseStops(); len(owed) != 1 || owed[0].PodUID != podUpdatePod {
		t.Fatalf("the reviewer's machine owes the stops %+v, want the one stop in P", owed)
	}
	if answer := ask(launching); answer.Outcome != runtime.PauseStopReadEveryHead {
		t.Errorf("the daemon answered the tester's launch %+v once the reviewer owes the stop of P, want a read of every head of P", answer)
	}
}
