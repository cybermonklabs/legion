package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// While m, the merge task, verifies, nothing re-attests (LEGION's (B')). On a run that
// attests m walks through real moves to its merge step (walkedMergeBesideTasks), and a person's merge
// of m's own pull request takes the issue into verifying beside the other tasks. Then a's passed head
// moves, so the join of its attester is stale, and a fact runs the settle (applyInTx, which writes only
// the issue's record). The copy states the hold in LackingRules.lean (RejoinRecordsHold,
// HeldRecorded), and Faults/HeldWithoutWait.lean refutes a hold that records no wait.
//
//   - t, a passed tester of a: the guard holds its rejoin, and t records why: its step waits for the
//     verifying (record.StepWaitVerifying), saved by the apply and loaded back as the core's wait.
//   - k, a done tester of a: finished, it records no wait.
//
// When the verifying ends (the issue's own state no longer verifying, so the loader reads m done),
// the next settle rejoins the held attester, which then waits for its join; the done tester stays
// done, since this release reruns no done attester.
func TestATaskTheVerifyingHoldsWaitsForItAndMovesWhenItEnds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		state    record.TaskState
		wantWait record.StepWait
		rejoins  bool
	}{
		{name: "a passed attester records the verifying", state: record.TaskPassed, wantWait: record.StepWait("verifying"), rejoins: true},
		{name: "a done attester records no wait", state: record.TaskDone, wantWait: record.StepWaitNone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// a and t are done for m's merge, the issue's last (the core's final move counts only done
			// tasks, R24); once m verifies a stands passed again, and t as the case stands it.
			rig, _, gen := walkedMergeBesideTasks(t, []planTask{
				{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
				{id: "t", steps: []string{"tester"}, agents: []claim.Agent{"test-t"}, needs: []string{"a"}, attests: []string{"a"}, state: record.TaskDone, place: stepPlace(1)},
			}, []string{"t"})
			seedRecord(t, rig.pool, func(tx pgx.Tx) error {
				ctx, store := t.Context(), record.NewStore()
				if err := store.SetJoinedHeads(ctx, tx, waitRoot, gen, "t", "head-t", map[string]string{"a": "head-a"}); err != nil {
					return err
				}
				return store.PutAttestation(ctx, tx, record.Attestation{Issue: waitRoot, Generation: gen, Task: "a", Attester: "t",
					Position: 1, Entry: 1, SourceHead: "head-a", ReadHead: "head-t", Verdict: "pass"})
			})

			mergeOwnPullRequest(rig)
			standPassed(t, rig, gen, "a")
			if tc.state == record.TaskPassed {
				standPassed(t, rig, gen, "t")
			}
			if issue := rig.issue(waitRoot); issue.OwnState != record.IssueVerifying {
				t.Fatalf("after the person's merge of m's own pull request the issue's own state = %q, want verifying", issue.OwnState)
			}
			seedRecord(t, rig.pool, func(tx pgx.Tx) error {
				return record.NewStore().SetPassedHead(t.Context(), tx, waitRoot, gen, "a", "head-a2")
			})
			settleFact(t, rig)

			stored, loaded := tasksOf(t, rig.pool, rig.engine, waitRoot)["t"], loadedTasks(t, rig)
			t.Logf("while m verifies: stored t = %s waiting for %q; loaded t = %+v; m = %s", stored.State, stored.StepWait, loaded["t"], loaded["m"].State)
			if loaded["m"].State != coreworkflow.TaskVerifying {
				t.Fatalf("loaded m = %+v, want verifying", loaded["m"])
			}
			if stored.State != tc.state || stored.StepWait != tc.wantWait || loaded["t"].Wait != string(tc.wantWait) ||
				len(joinRowAttempts(t, rig.pool, waitRoot, "t")) != 0 {
				t.Fatalf("while m verifies t is %s waiting for %q (loaded %q), joins %v; want %s waiting for %q, not rejoined",
					stored.State, stored.StepWait, loaded["t"].Wait, joinRowAttempts(t, rig.pool, waitRoot, "t"), tc.state, tc.wantWait)
			}

			seedRecord(t, rig.pool, func(tx pgx.Tx) error {
				_, err := tx.Exec(t.Context(), `update issues set issue_state = '' where key = $1`, waitRoot)
				return err
			})
			settleFact(t, rig)
			stored = tasksOf(t, rig.pool, rig.engine, waitRoot)["t"]
			switch {
			case tc.rejoins && (stored.State != record.TaskRunning || stored.StepWait != record.StepWaitJoin ||
				len(joinRowAttempts(t, rig.pool, waitRoot, "t")) != 1):
				t.Errorf("after the verifying ended t is %s waiting for %q, joins %v; want t rejoined, waiting for its join",
					stored.State, stored.StepWait, joinRowAttempts(t, rig.pool, waitRoot, "t"))
			case !tc.rejoins && (stored.State != tc.state || stored.StepWait != record.StepWaitNone ||
				len(joinRowAttempts(t, rig.pool, waitRoot, "t")) != 0):
				t.Errorf("after the verifying ended t is %s waiting for %q, joins %v; want it %s with no wait, not rejoined",
					stored.State, stored.StepWait, joinRowAttempts(t, rig.pool, waitRoot, "t"), tc.state)
			}
		})
	}
}

// settleFact applies a fact that writes only the issue's record, which runs the settle
// (held_release_test.go).
func settleFact(t *testing.T, rig *waitRig) {
	t.Helper()
	applyInTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
		return rig.engine.store.DeleteHandover(ctx, tx, waitRoot)
	})
}
