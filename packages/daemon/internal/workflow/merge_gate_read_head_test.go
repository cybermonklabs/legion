package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// T merges and implements nothing: its one step tests W, and it needs W and V. W implements and is
// done at head-w. V tests W and is done at head-v, and its tester's pass of W was read at r, a commit
// V's branch no longer holds, so T's join holds V at head-v and not r. V does not read T, so the read
// of T's own head must find r (attestation:w:v:1, record.StoredPlan.NeededAttestationHeads). T's
// tester passes W at head-t, and T waits at its merge's gate for the read of head-t. The read's answer
// holds head-t and the joined W and V, but not r: the outbox puts an expected head in its answer only
// where GitHub finds T's head ahead of it or identical to it (daemon/outbox_task_attestations.go), and
// the engine takes an answer that lacks an expected head. The gate cannot open then
// (containsAttestationHeads), and T must still have a next move: its join asked again, a read asked
// again, or a return. The control is the answer that holds r too, under which T moves into its merge.
//
// The fault it catches is a merge task left at its gate, with nothing owed, on a read that lacks an
// attestation head: ProgressProof's MergeMissingAttestationHead, reached in the Lean copy by the same
// two facts (infra-6532/progress-g2's scratch/ReachCheck/MergeMissing.lean).
func TestAMergeTaskWhoseReadLacksAnAttestationHeadHasANextMove(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		holdsR bool
	}{
		{name: "answer_lacks_the_attestation_head"},
		{name: "control_answer_holds_it", holdsR: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "w", steps: []string{"implementer"}, agents: []claim.Agent{"impl-w"}, state: record.TaskDone, place: stepPlace(1)},
				planTask{id: "v", steps: []string{"tester"}, agents: []claim.Agent{"test-v"}, needs: []string{"w"}, state: record.TaskDone, place: stepPlace(1)},
				planTask{id: "t", steps: []string{"tester"}, agents: []claim.Agent{"test-t"}, needs: []string{"w", "v"}, state: record.TaskRunning, place: stepPlace(1)})
			seedRecord(t, f.pool, func(tx pgx.Tx) error {
				return f.engine.store.PutAttestation(t.Context(), tx, record.Attestation{Issue: f.issue.Key, Generation: 1, Task: "w", Attester: "v",
					Position: 1, Entry: 1, SourceHead: "head-w", ReadHead: "r", Verdict: "pass", Report: "test-v-report"})
			})
			mustTake(t, "T's tester passing W", f.complete("t", claim.RoleTester, "test-t", "pass", "t-tested"))
			read, queued := f.queuedRead("t")
			if !queued {
				t.Fatalf("no read of T's head was queued at its merge's gate: T = %+v", tasksOf(t, f.pool, f.engine, f.issue.Key)["t"])
			}
			if _, err := f.pool.Exec(t.Context(), `delete from outbox where issue = $1 and kind = $2`, f.issue.Key, string(record.OutboxKindTaskBranch)); err != nil {
				t.Fatal(err)
			}
			before := tasksOf(t, f.pool, f.engine, f.issue.Key)["t"]
			sources := map[string]string{"w": "head-w", "v": "head-v", "attestation:w:v:1": "r"}
			found := map[string]string{"w": "head-w", "v": "head-v", record.HeadReadKey("t"): "head-t"}
			if tc.holdsR {
				found["attestation:w:v:1"] = "r"
			}
			f.answerRead(read, "head-t", sources, found)
			after := tasksOf(t, f.pool, f.engine, f.issue.Key)["t"]
			_, readAgain := f.queuedRead("t")
			at := issueAt(t, f.pool, f.issue.Key)
			t.Logf("T before the answer: state=%s place=%+v wait=%q pass=%d joinAttempt=%d; after: state=%s place=%+v wait=%q pass=%d joinAttempt=%d joined=%v; read asked again %t; issue in %s",
				before.State, before.Place, before.StepWait, before.Counts.Pass, before.JoinAttempt,
				after.State, after.Place, after.StepWait, after.Counts.Pass, after.JoinAttempt, after.JoinedInputs, readAgain, at)
			if tc.holdsR {
				if at != phase.Merging || after.StepWait == record.StepWaitAttestation {
					t.Fatalf("control: the answer that holds r left T = %+v and the issue in %s; want T moved into its merge", after, at)
				}
				return
			}
			if after.State == record.TaskRunning && after.StepWait == record.StepWaitAttestation && !readAgain &&
				after.Counts.Pass == before.Counts.Pass && after.JoinAttempt == before.JoinAttempt {
				t.Fatalf("T waits at its merge's gate with nothing owed: its read lacks r and no read, join or return follows "+
					"(T = state %s, place %+v, wait %q, joined %v)", after.State, after.Place, after.StepWait, after.JoinedInputs)
			}
		})
	}
}
