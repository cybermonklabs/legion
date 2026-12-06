package store

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// heldImplementer is the root issue's implementer as servingReleasedClaim seeds it, as a pause's
// stop names it.
var heldImplementer = PauseStopClaim{Claim: "legion-legion-legion-208-implementer", Tree: rootIssue, Issue: rootIssue,
	Role: claim.RoleImplementer, Generation: 1}

// heldWakeTask is the task the start of a wake of the implementer carries when it is queued, and
// retellHeldWake the words a finish that took the pod tells it in instead.
const heldWakeTask = "the wake's task"

func retellHeldWake(kind, detail, task string) string {
	return "the replacement's " + kind + " wake of " + detail + ": " + task
}

// overEveryHeadClean is the stop fence of r's record for a replacement decided over the clean read
// of every head of the disk of r's pod (PauseStopFence), which no stop refuses: the replacements
// here are of a pod a pause's stop of the implementer covers (stopAndHold names no pod), and R7
// lets such a pod go over that read alone.
func overEveryHeadClean(r PodReplacement) PauseStopFence {
	return PauseStopFence{Pod: r.PodUID, AllHeadsClean: true}
}

// stopAndHold records pause's stop of the implementer at at, with the hold of its pod, as a
// pause's stop transaction records them (LockIssueForPause, RecordPauseStopTx), and answers the
// hold's id.
func stopAndHold(t *testing.T, st *Store, pause Pause, at time.Time) int64 {
	t.Helper()
	ctx := context.Background()
	if err := Transact(ctx, st.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := LockIssueForPause(ctx, tx, rootIssue); err != nil {
			return err
		}
		_, err := RecordPauseStopTx(ctx, tx, PauseStopRecord{Pause: pause, Stop: heldImplementer, At: at, HoldPod: true})
		return err
	}); err != nil {
		t.Fatalf("record pause %d's stop of the implementer with the hold of its pod: %v", pause.ID, err)
	}
	h, found, err := st.PausePodHoldOf(ctx, pause.Project, rootIssue)
	if err != nil || !found {
		t.Fatalf("the hold of %s's pod after the stop = %+v, %t, %v; want one", rootIssue, h, found, err)
	}
	return h.ID
}

// takeHeldWake takes, through tx, a CI settlement's wake of the implementer as the workflow takes
// one (PodRecords.PauseOfWake, then TakePodWake), and queues its start with heldWakeTask, as the
// workflow's wake queues it in the same transaction. It answers the pause the wake read as what
// stopped the role.
func takeHeldWake(t *testing.T, st *Store, tx pgx.Tx) int64 {
	t.Helper()
	ctx := context.Background()
	records, err := st.PodRecordsOf("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	held, stopping, err := records.PauseOfWake(ctx, tx, rootIssue, heldImplementer.Claim, 0)
	if err != nil {
		t.Fatalf("read which pause holds the implementer's wake: %v", err)
	}
	if taken, err := records.TakePodWake(ctx, tx, rootIssue, claim.RoleImplementer, pods.WakeChecks, time.Now().UTC(), held); err != nil || !taken {
		t.Fatalf("take the implementer's wake = %t, %v; want it taken", taken, err)
	}
	if _, err := tx.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token)
		values ('supervise', $1, jsonb_build_object('op', 'start', 'tree', $1::text, 'role', 'implementer', 'generation', 1,
			'task', $2::text, 'wakeKind', $3::text, 'wakeDetail', 'the wake''s detail'), 0, now(), '', '')`,
		rootIssue, heldWakeTask, pods.WakeChecks); err != nil {
		t.Fatalf("queue the start of the implementer's wake: %v", err)
	}
	return stopping
}

// heldWakeStartTask is the task the queued start of the implementer's wake carries.
func heldWakeStartTask(t *testing.T, st *Store) string {
	t.Helper()
	var task string
	if err := st.Pool().QueryRow(context.Background(), `select payload->>'task' from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'role' = 'implementer'`, rootIssue).Scan(&task); err != nil {
		t.Fatalf("read the start of the implementer's wake: %v", err)
	}
	return task
}

// stoppingPause is the pause a wake of the implementer reads as what stopped it (StoppingPauseTx).
func stoppingPause(t *testing.T, st *Store) int64 {
	t.Helper()
	var pause int64
	if err := Transact(context.Background(), st.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		pause, err = StoppingPauseTx(ctx, tx, "legion", rootIssue, heldImplementer.Claim)
		return err
	}); err != nil {
		t.Fatalf("read the pause that stopped the implementer: %v", err)
	}
	return pause
}

// holdEnd is why hold id ended, "" while it stands.
func holdEnd(t *testing.T, st *Store, id int64) string {
	t.Helper()
	var end string
	if err := st.Pool().QueryRow(context.Background(), `select coalesce(ended_why, '') from project_pause_pod_holds where id = $1`,
		id).Scan(&end); err != nil {
		t.Fatalf("read pod hold %d: %v", id, err)
	}
	return end
}

// standingReplacement is the one record of a pod replacement that stands.
func standingReplacement(t *testing.T, st *Store) PodReplacement {
	t.Helper()
	standing, err := st.PodReplacements(context.Background(), "legion")
	if err != nil || len(standing) != 1 {
		t.Fatalf("the records of pod replacements that stand = %+v, %v; want one", standing, err)
	}
	return standing[0]
}

// sameJSON is whether a and b encode the same JSON value: the store holds a record as jsonb, which
// keeps the value and not its spacing.
func sameJSON(t *testing.T, a, b []byte) bool {
	t.Helper()
	var x, y any
	if err := json.Unmarshal(a, &x); err != nil {
		t.Fatalf("decode %s: %v", a, err)
	}
	if err := json.Unmarshal(b, &y); err != nil {
		t.Fatalf("decode %s: %v", b, err)
	}
	return reflect.DeepEqual(x, y)
}

// A record of a pod replacement names the hold a project's pause had on the pod when the record was
// written (PodReplacement.PauseHoldID), as a column of its own: the daemon's encoding of the
// replacement (Record) is answered as the daemon wrote it, with no key of the store's in it. Two
// records of one act can be written on either side of a pause's hold of the pod: a launch's delete
// of the issue's Sandbox with the pod, and a round's call that found the pod taken. Where the
// round's call yields to the launch, the record that stands after the yield keeps the larger hold
// id of the two, whichever record carried it, and whether or not the yield writes a record of its
// own. Where it does not, the launch's finish takes both records. Either way the launch's finish
// then ends the later hold, which the record that stands names, as `deleted`.
func TestAYieldKeepsTheLaterPauseHoldOfItsTwoRecords(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// launchHeld is whether the launch's record is written under the later hold, and the round's
		// under the earlier; otherwise the launch's is written before any hold and the round's under
		// one.
		launchHeld bool
		// combined is whether the round's call yields nothing before the launch's finish, which then
		// takes both records itself.
		combined bool
		// moved is the record the yield answers, nil for none.
		moved []byte
	}{
		{name: "the_launch's_finish_takes_the_round's_record_with_its_own", combined: true},
		{name: "the_round's_record_names_the_hold,_and_the_yield_writes_no_record"},
		{name: "the_round's_record_names_the_hold,_and_the_yield_writes_a_record", moved: []byte(`{"moved":"round"}`)},
		{name: "the_launch's_record_names_the_later_hold", launchHeld: true, moved: []byte(`{"moved":"round"}`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			ctx := context.Background()
			openRunningTree(t, st)
			servingReleasedClaim(t, st, claim.RoleImplementer)
			launchRecord, roundRecord := []byte(`{"launch":{"pod":"pod-a"}}`), []byte(`{"round":"pod:pod-a"}`)
			launch := PodReplacement{Operation: "launch", Issue: rootIssue, PodUID: "pod-a", Act: runtime.VolumeAct("uid-sandbox"),
				WithPod: true, Record: launchRecord}
			round := PodReplacement{Operation: "round", Issue: rootIssue, PodUID: "pod-a", Act: runtime.PodAct("pod-a"), Record: roundRecord}
			record := func(r PodReplacement) {
				t.Helper()
				if err := st.RecordPodReplacement(ctx, "legion", r, overEveryHeadClean(r)); err != nil {
					t.Fatalf("record %s: %v", r.Operation, err)
				}
			}
			pause, _ := pauseLegion(t, st, pausedAt)
			var later int64
			if tc.launchHeld {
				earlier := stopAndHold(t, st, pause, pausedAt.Add(time.Minute))
				record(round)
				if _, err := st.EndPausePodHold(ctx, "LEGION", rootIssue, PausePodHoldReady, pausedAt.Add(2*time.Minute)); err != nil {
					t.Fatal(err)
				}
				if _, err := holdPod(st, pause, rootIssue, pausedAt.Add(3*time.Minute)); err != nil {
					t.Fatal(err)
				}
				h, _, err := st.PausePodHoldOf(ctx, "LEGION", rootIssue)
				if err != nil || h.ID <= earlier {
					t.Fatalf("the later hold = %+v, %v; want an id above the earlier hold's %d", h, err, earlier)
				}
				later = h.ID
				record(launch)
			} else {
				record(launch)
				later = stopAndHold(t, st, pause, pausedAt.Add(time.Minute))
				record(round)
			}
			if !tc.combined {
				_, err := st.FinishPodReplacement(ctx, "legion", rootIssue, round.Operation,
					func(PodReplacement, []PodReplacement) ([]byte, error) { return tc.moved, nil }, nil, nil)
				if err != nil {
					t.Fatalf("finish the round's call that took nothing: %v", err)
				}
				stands := standingReplacement(t, st)
				want := launchRecord
				if tc.moved != nil {
					want = tc.moved
				}
				if stands.Operation != launch.Operation || stands.PauseHoldID != later || !sameJSON(t, stands.Record, want) {
					t.Fatalf("the record that stands after the yield = %s holding pause hold %d and record %s; want the launch's, holding hold %d and record %s",
						stands.Operation, stands.PauseHoldID, stands.Record, later, want)
				}
			}
			if _, err := st.FinishPodReplacement(ctx, "legion", rootIssue, launch.Operation, nil, nil, nil); err != nil {
				t.Fatalf("finish the launch: %v", err)
			}
			if end := holdEnd(t, st, later); end != "deleted" {
				t.Errorf("the later hold after the launch's finish ended %q, want deleted", end)
			}
		})
	}
}

// The finish of an act that took the issue's pod ends the hold a project's pause had on it, as
// `deleted`, where that is the hold its record names and the hold still stands; it ends no other
// hold, and none where the act took no pod. It picks the hold by its id, never by the daemon's
// clock, which can run ahead of the database's or behind it: a hold that began after the
// database's now is ended all the same, and a later hold that began before the one the record
// names stands. Ending the hold is what makes a wake of a role the pause stopped read the pod as
// gone (StoppingPauseTx), and the finish retells, in the same transaction, the start of each wake
// taken while the hold stood, whose task can say that the pause kept the pod. Where the finish ends
// no hold, every wake's start keeps its task, and a wake still reads the pause.
func TestTheFinishOfAnActThatTookAPausesHeldPodEndsThatHoldAndRetellsItsWakes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// recordFirst writes the record before the pause's stop opens the hold; takesVolume makes the
		// act a delete of the issue's Sandbox and its volume with no pod; endFirst ends the hold
		// before the finish as a role's ready ends it, and holdAgain opens a later hold after that.
		// ahead stamps the stop, and so its hold and the hold's ready, an hour ahead of the
		// database's clock, as a daemon whose clock runs ahead does, so that a later hold begins
		// before the hold the record names.
		recordFirst, takesVolume, endFirst, holdAgain, ahead bool
		// end is how the stop's hold ends, "" for still standing; retold is whether the wake's start
		// is told in the replacement's words.
		end    string
		retold bool
	}{
		{name: "the_hold_the_record_names_stands", end: "deleted", retold: true},
		{name: "that_hold_ended_before_the_finish", endFirst: true, end: "ready"},
		{name: "a_later_hold_stands", endFirst: true, holdAgain: true, end: "ready"},
		{name: "the_hold_the_record_names_began_ahead_of_the_database's_clock", ahead: true, end: "deleted", retold: true},
		{name: "a_later_hold_began_before_the_hold_the_record_names", ahead: true, endFirst: true, holdAgain: true, end: "ready"},
		{name: "the_record_was_written_before_the_hold", recordFirst: true},
		{name: "the_act_took_the_volume_and_no_pod", takesVolume: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			ctx := context.Background()
			openRunningTree(t, st)
			servingReleasedClaim(t, st, claim.RoleImplementer)
			r := PodReplacement{Operation: "round", Issue: rootIssue, PodUID: "pod-a", Act: runtime.PodAct("pod-a"), Record: []byte(`{}`)}
			if tc.takesVolume {
				r = PodReplacement{Operation: "launch", Issue: rootIssue, PodUID: "pod-a", Act: runtime.VolumeAct("uid-sandbox"), Record: []byte(`{}`)}
			}
			record := func() {
				t.Helper()
				if err := st.RecordPodReplacement(ctx, "legion", r, overEveryHeadClean(r)); err != nil {
					t.Fatalf("record %s: %v", r.Operation, err)
				}
			}
			pause, _ := pauseLegion(t, st, pausedAt)
			if tc.recordFirst {
				record()
			}
			stopped := pausedAt
			if tc.ahead {
				stopped = time.Now().UTC().Add(time.Hour)
			}
			hold := stopAndHold(t, st, pause, stopped.Add(time.Minute))
			endPause(t, st, pause.ID, pausedAt.Add(2*time.Minute))
			if !tc.recordFirst {
				record()
			}
			if named, want := standingReplacement(t, st).PauseHoldID, map[bool]int64{false: hold, true: 0}[tc.recordFirst]; named != want {
				t.Fatalf("the record names pause hold %d, want %d: the hold that stood when it was written", named, want)
			}
			inTx(t, st, func(tx pgx.Tx) error {
				if stopping := takeHeldWake(t, st, tx); stopping != pause.ID {
					t.Fatalf("the wake taken while the hold stands reads pause %d as what stopped the implementer, want %d", stopping, pause.ID)
				}
				return nil
			})
			if tc.endFirst {
				if _, err := st.EndPausePodHold(ctx, "LEGION", rootIssue, PausePodHoldReady, stopped.Add(3*time.Minute)); err != nil {
					t.Fatal(err)
				}
			}
			later := int64(0)
			if tc.holdAgain {
				if _, err := holdPod(st, pause, rootIssue, pausedAt.Add(4*time.Minute)); err != nil {
					t.Fatal(err)
				}
				h, _, err := st.PausePodHoldOf(ctx, "LEGION", rootIssue)
				if err != nil {
					t.Fatal(err)
				}
				later = h.ID
			}

			if _, err := st.FinishPodReplacement(ctx, "legion", rootIssue, r.Operation, nil, nil, retellHeldWake); err != nil {
				t.Fatalf("finish %s: %v", r.Operation, err)
			}
			if end := holdEnd(t, st, hold); end != tc.end {
				t.Errorf("the stop's hold after the finish ended %q, want %q", end, tc.end)
			}
			if later != 0 && holdEnd(t, st, later) != "" {
				t.Errorf("the later hold after the finish ended %q, want it standing: no record named it", holdEnd(t, st, later))
			}
			want, stopping := heldWakeTask, pause.ID
			if tc.retold {
				want, stopping = retellHeldWake(pods.WakeChecks, "the wake's detail", heldWakeTask), 0
			}
			if task := heldWakeStartTask(t, st); task != want {
				t.Errorf("the task of the start of the wake taken before the finish = %q, want %q", task, want)
			}
			if got := stoppingPause(t, st); got != stopping {
				t.Errorf("a wake after the finish reads pause %d as what stopped the implementer, want %d", got, stopping)
			}
		})
	}
}

// A wake that read the pause's hold standing, and so the pause's words, and has not committed when
// a finish ends that hold holds the hold's row (PauseOfWake): the finish waits for the wake to
// commit, and then retells the wake's start, which it could not read before. Without the lock the
// finish commits first and the start keeps the words of a pod the pause kept.
func TestAFinishThatTakesAHeldPodWaitsForAWakeThatReadTheHold(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, st)
	servingReleasedClaim(t, st, claim.RoleImplementer)
	pause, _ := pauseLegion(t, st, pausedAt)
	hold := stopAndHold(t, st, pause, pausedAt.Add(time.Minute))
	endPause(t, st, pause.ID, pausedAt.Add(2*time.Minute))
	r := PodReplacement{Operation: "round", Issue: rootIssue, PodUID: "pod-a", Act: runtime.PodAct("pod-a"), Record: []byte(`{}`)}
	if err := st.RecordPodReplacement(ctx, "legion", r, overEveryHeadClean(r)); err != nil {
		t.Fatal(err)
	}

	wake, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = wake.Rollback(ctx) }()
	if stopping := takeHeldWake(t, st, wake); stopping != pause.ID {
		t.Fatalf("the wake reads pause %d as what stopped the implementer, want %d", stopping, pause.ID)
	}
	finished := make(chan error, 1)
	go func() {
		_, err := st.FinishPodReplacement(ctx, "legion", rootIssue, r.Operation, nil, nil, retellHeldWake)
		finished <- err
	}()
	awaitLockWaitUnless(t, st, finished,
		"the finish ended while the wake that read the hold had not committed: the wake's start, committed after its retell, keeps the pause's words")
	if err := wake.Commit(ctx); err != nil {
		t.Fatalf("commit the wake: %v", err)
	}
	if err := <-finished; err != nil {
		t.Fatalf("finish %s: %v", r.Operation, err)
	}
	if end := holdEnd(t, st, hold); end != "deleted" {
		t.Errorf("the hold after the finish ended %q, want deleted", end)
	}
	if task, want := heldWakeStartTask(t, st), retellHeldWake(pods.WakeChecks, "the wake's detail", heldWakeTask); task != want {
		t.Errorf("the task of the start of the wake that committed while the finish waited = %q, want %q", task, want)
	}
}
