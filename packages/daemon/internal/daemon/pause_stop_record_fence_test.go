package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// The stop fence at the record of a replacement (store.PauseStopFence): the record is the daemon's
// last write before the runtime acts, and it reads the store's stopped rows in its own transaction,
// after the issue's pause lock. A stop whose record commits after the replacement's last reading of
// the stops and before the record refuses the record over any read but the clean read of every head
// of the pod's disk: no record is written and the runtime is asked for no deletion. Each case holds
// a stop's row open on a connection of its own, the issue's pause lock taken as the store takes it
// for a stop's row (store.OpenPauseStopTx), so the
// replacement's readings before the record find no stop and the record waits for that lock; the
// stop then commits. Over a drift that breaks the pod, a contract below the floor (floorDrift), no
// stop covers P before the stop, so the round asks for P's disk through its launcher's ordinary
// read.

// recordFenceOtherPod is a pod Q of the issue other than P, which a control's stop names.
const recordFenceOtherPod = "5c2a9e7b-3d14-4f6a-8b0c-1e9d7f3a2c64"

// heldStopRow is a pause's stop of the issue's reviewer written on a connection of its own: the
// issue's pause lock taken, and the stop's row, ended `stopped` and naming a pod, written and not
// committed, under a pause of LEGION that has ended.
type heldStopRow struct {
	t  *testing.T
	tx pgx.Tx
}

// holdStopIn opens a held stop of the reviewer in pod (heldStopRow). The test's cleanup rolls back
// whatever it did not commit.
func holdStopIn(t *testing.T, rig *podUpdateRig, pod string) *heldStopRow {
	t.Helper()
	ctx := context.Background()
	at := time.Now().UTC().Truncate(time.Microsecond)
	pause := openLegionPause(t, rig.pool, at.Add(-time.Minute))
	endLegionPause(t, rig.pool, pause, at)
	tx, err := rig.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	reviewer := mustClaimToken(t, podUpdateIssue, claim.RoleReviewer)
	if opened, err := store.OpenPauseStopTx(ctx, tx, store.Pause{ID: pause, Project: "LEGION"},
		store.PauseStopClaim{Claim: reviewer, Issue: podUpdateIssue, Role: claim.RoleReviewer}, at); err != nil || !opened {
		t.Fatalf("the held stop's row = %t, %v; want it opened under the issue's pause lock", opened, err)
	}
	if _, err := tx.Exec(ctx, `update project_pause_stops set ended_at = $3, ended_as = $4, pod_uid = $5
		where pause_id = $1 and claim = $2`, pause, string(reviewer), at, string(store.PauseStopStopped), pod); err != nil {
		t.Fatalf("end the held stop's row stopped in %q: %v", pod, err)
	}
	return &heldStopRow{t: t, tx: tx}
}

// commit commits the held stop.
func (h *heldStopRow) commit() {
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
				resumed <- tester.Handle(rig.worker(), supervise.RequestSpawn{Claim: token})
			}()
			if tc.waits {
				rig.awaitRecordWaitsOnTheStop()
				if made := rig.podDeletions(); len(made) != 0 {
					t.Fatalf("the runtime deleted the pod by %q while the record waited, want nothing before the record", made)
				}
			}
			held.commit()
			if err := testwait.Receive(t, "the tester's start", resumed); err != nil && !wait.OnlyRoutine(err) {
				t.Fatalf("the tester's start: %v", err)
			}
			testwait.Eventually(t, "the launch of the tester to answer the round over the pod", func() bool {
				return len(rig.launchKeptBecause(claim.RoleTester)) > 0 || len(rig.rt.CallsOf("ReplaceRoundPodAtLaunch")) > 0
			})

			// On A every launcher read counts every head; the read is the launcher's either way.
			if got := rig.readScopes(); !slices.Equal(got, []string{"launcher"}) {
				t.Errorf("the pod's workspace was read %q, want the launcher's one read", got)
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

// The round's replacement by issue of P, with no process in P (the implementer's session ended
// unasked, the tester answered and its session ended), reads P's disk through its launcher, the ordinary read, which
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
				claims, err := rig.sup.EveryClaimOfProject(ctx)
				if err == nil {
					rig.s.walkNow(ctx, claims)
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
			rig.wantStoppedPodKept("found work", "launcher", "launcher")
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
// a decision keeps P, since that decision can end with a stop whose record has not landed yet. The
// launching claim's own machine is in its launch's decision and keeps nothing. The tester launches
// into P and, while the launcher reads P's disk, a pause of LEGION opens; in the first case the
// reviewer's machine is then held in a decision (decisionHeld: the close of its connection, whose
// probe of its process, in another pod, waits inside the runtime), and the tester keeps P, writes no
// record, deletes nothing and says the reviewer's decision kept P. In the control no sibling
// decides, and the same launch, under the same pause, replaces P. sg6 held the reviewer's pause
// stop transaction in its machine, which A does not have.
func TestALaunchWhilePausedKeepsThePodForASiblingInADecision(t *testing.T) {
	t.Parallel()
	for _, deciding := range []bool{true, false} {
		name := "a sibling in a decision"
		if !deciding {
			name = "control: no sibling in a decision"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const launched, sibling = claim.RoleTester, claim.RoleReviewer
			flag := &orderPause{}
			rig := newPodUpdateRigWith(t, podUpdateRigOptions{paused: flag.Paused},
				answeredThenSuspended(launched), elsewhereWorker(sibling))
			rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)

			// The hook runs on the launching machine's goroutine, inside its decision and under the
			// pod's launch turn, so it fails nothing itself: it hands what went wrong to the test.
			hooked := make(chan error, 1)
			var held *decisionHeld
			rig.rt.OnWorkspaceWork(func() {
				rig.rt.OnWorkspaceWork(nil)
				if _, err := rig.pauseLegion(flag); err != nil || !deciding {
					hooked <- err
					return
				}
				held = holdDecision(rig.rt, rig.machineOf(sibling), rig.tokens[sibling])
				hooked <- held.wait(time.Minute)
			})
			rig.intoRoundPod(launched)
			rig.handle(launched, supervise.RequestSpawn{Claim: rig.tokens[launched]})
			if err := testwait.Receive(t, "the pause and the reviewer's decision inside the launch's read of the workspace", hooked); err != nil {
				t.Fatal(err)
			}
			testwait.Eventually(t, "the launch of the tester to answer the round over the pod", func() bool {
				return len(rig.launchKeptBecause(launched)) > 0 || len(rig.rt.CallsOf("ReplaceRoundPodAtLaunch")) > 0
			})
			if held != nil {
				if err := held.release(time.Minute); err != nil {
					t.Error(err)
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

// elsewhereWorker is a claim of role ready with its process in a pod other than the issue's, so no
// role process of it runs in the round's pod and the round's launch may replace that pod.
func elsewhereWorker(role claim.Role) podUpdateRole {
	worker := readyWorker(role)
	worker.inPod = false
	return worker
}

// decisionHeld is a machine's decision held open from a goroutine that may not fail the test: the
// close of the claim's connection, whose probe of the claim's process waits inside the runtime
// (fake's HoldProbe) until release. The probe then finds the process alive, so the decision changes
// nothing of the claim.
type decisionHeld struct {
	inside, held chan struct{}
	decided      chan error
}

// holdDecision posts the close of token's connection to m and holds its probe inside the runtime.
func holdDecision(rt *fake.Runtime, m *supervise.Machine, token claim.Token) *decisionHeld {
	h := &decisionHeld{inside: make(chan struct{}), held: make(chan struct{}), decided: make(chan error, 1)}
	rt.HoldProbe(func(loc runtime.Locator) {
		if loc.Claim != token {
			return
		}
		rt.HoldProbe(nil)
		close(h.inside)
		<-h.held
	})
	go func() { h.decided <- m.Handle(context.Background(), supervise.StreamClosed{Claim: token}) }()
	return h
}

// wait answers nil once the decision holds, or why it does not within bound.
func (h *decisionHeld) wait(bound time.Duration) error {
	select {
	case <-h.inside:
		return nil
	case err := <-h.decided:
		return fmt.Errorf("the held decision ended (%v) before its probe was held", err)
	case <-time.After(bound):
		return errors.New("the held decision's probe did not reach the runtime within its bound")
	}
}

// release lets the probe answer and waits for the decision to end, or answers why it did not
// within bound.
func (h *decisionHeld) release(bound time.Duration) error {
	close(h.held)
	select {
	case <-h.decided:
		return nil
	case <-time.After(bound):
		return errors.New("the held decision did not end within its bound once released")
	}
}

// A launch's own replacement or relabel of P asks the daemon at each of its readings of the stops
// what a stop of a project's pause says of P (pauseStopCovers). While a pause of LEGION is in force,
// the reviewer's machine is held in a decision (holdInDecision), and no stopped row names P. The
// daemon has the tester's launch keep P now, with no read, and says that the reviewer's decision
// keeps it: that decision can end with a stop whose record has not landed for the record of the
// launch's replacement to read. The controls are answered that no stop covers P: the reviewer's own
// launch, whose machine is the one deciding; and the tester's, once the pause has ended with the
// decision still held. When a stop of the reviewer in P is then recorded and the decision ends, the
// daemon has a launcher read every head of P first. sg6 held the reviewer's pause stop transaction
// in its machine, which A does not have.
func TestALaunchsReadingOfTheStopsKeepsThePodForASiblingInADecisionWhilePaused(t *testing.T) {
	t.Parallel()
	const launching, deciding = claim.RoleTester, claim.RoleReviewer
	flag := &orderPause{}
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{paused: flag.Paused}, readyWorker(launching), readyWorker(deciding))
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	ask := func(role claim.Role) runtime.PauseStopAnswer {
		t.Helper()
		answer, err := rig.s.pauseStopCovers(rig.ctx, rig.tokens[role], podUpdateIssue, podUpdatePod)
		if err != nil {
			t.Fatalf("the daemon's reading of the stops for the %s's launch: %v", role, err)
		}
		return answer
	}

	pause := rig.mustPause(flag)
	release := rig.holdInDecision(deciding)
	if m := rig.machineOf(deciding); m.Deciding() == nil {
		t.Fatal("the reviewer's machine decides nothing, want it held in its decision")
	}

	if answer := ask(launching); answer.Outcome != runtime.PauseStopKeepNow || !strings.Contains(answer.Why, "the machine of the reviewer is in a decision") {
		t.Fatalf("the daemon answered the tester's launch %+v while the pause is in force, want P kept now because the reviewer's machine is in a decision", answer)
	}
	if answer := ask(deciding); answer.Outcome != runtime.PauseStopNone {
		t.Errorf("the daemon answered the reviewer's own launch %+v, want no stop: the launching claim's own decision keeps nothing", answer)
	}
	rig.resumeLegion(flag, pause)
	if answer := ask(launching); answer.Outcome != runtime.PauseStopNone {
		t.Errorf("the daemon answered the tester's launch %+v once the pause ended, want no stop: no pause is in force, and no stop is recorded yet", answer)
	}

	rig.stoppedInPod(deciding, podUpdatePod)
	release()
	if answer := ask(launching); answer.Outcome != runtime.PauseStopReadEveryHead {
		t.Errorf("the daemon answered the tester's launch %+v once a stop of the reviewer in P is recorded, want a read of every head of P", answer)
	}
}

// waitingOnThePauseLock is whether a session of the rig's database waits on an advisory lock: the
// record of a replacement waiting on the issue's pause lock that a held stop's row holds
// (store.LockIssueForPause). The rig's database holds no other advisory lock that a session waits
// on while the held row stands.
func waitingOnThePauseLock(t *testing.T, pool *store.Pool, issue string) bool {
	t.Helper()
	var waiting bool
	if err := pool.QueryRow(context.Background(), `select exists (select 1 from pg_locks l
		where l.locktype = 'advisory' and not l.granted
		and l.database = (select oid from pg_database where datname = current_database()))`).Scan(&waiting); err != nil {
		t.Fatalf("read whether a session waits on the pause lock of %s: %v", issue, err)
	}
	return waiting
}
