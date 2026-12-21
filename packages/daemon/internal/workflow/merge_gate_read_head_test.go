package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// T merges and implements nothing. W implements at head-w, and V tested W
// at r. T's read compared r but found only head-t, head-v and head-w. The
// merge must not wait forever for the missing attestation head. The control
// gives the same read an answer containing r and expects the merge to start.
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
			t.Logf("T before: state=%s place=%+v wait=%q pass=%d joinAttempt=%d; after: state=%s place=%+v wait=%q pass=%d joinAttempt=%d joined=%v; read again %t; issue in %s",
				before.State, before.Place, before.StepWait, before.Counts.Pass, before.JoinAttempt,
				after.State, after.Place, after.StepWait, after.Counts.Pass, after.JoinAttempt, after.JoinedInputs, readAgain, at)
			if tc.holdsR {
				if at != phase.Merging || after.StepWait == record.StepWaitAttestation ||
					after.Counts.Pass != before.Counts.Pass || after.JoinAttempt != before.JoinAttempt {
					t.Fatalf("control: the answer that holds r left T = %+v and the issue in %s; want T moved into its merge without a rejoin", after, at)
				}
				return
			}
			if after.State != record.TaskRunning || after.StepWait != record.StepWaitJoin ||
				after.Counts.Pass != before.Counts.Pass+1 || after.JoinAttempt != before.JoinAttempt+1 {
				t.Fatalf("T after a read lacking r = state %s, place %+v, wait %q, pass %d, join attempt %d, joined %v; want it rejoined once", after.State, after.Place, after.StepWait, after.Counts.Pass, after.JoinAttempt, after.JoinedInputs)
			}
		})
	}
}

func TestAChangedAttestationRequeuesTheCapturedJoinAndItsFactReplayDoesNot(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "w", steps: []string{"implementer"}, agents: []claim.Agent{"impl-w"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "v", steps: []string{"tester"}, agents: []claim.Agent{"test-v"}, needs: []string{"w"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "t", steps: []string{"tester"}, agents: []claim.Agent{"test-t"}, needs: []string{"w", "v"}, state: record.TaskRunning, place: stepPlace(1)})
	ctx := context.Background()
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		return f.engine.store.PutAttestation(ctx, tx, record.Attestation{Issue: f.issue.Key, Generation: 1, Task: "w",
			Attester: "v", Position: 1, Entry: 1, SourceHead: "head-w", ReadHead: "r", Verdict: "pass"})
	})
	mustTake(t, "T's tester passing W", f.complete("t", claim.RoleTester, "test-t", "pass", "t-tested"))
	read, queued := f.queuedRead("t")
	if !queued {
		t.Fatal("T's merge gate did not queue its ancestry read")
	}
	f.answerRead(read, "head-t", map[string]string{"w": "head-w", "v": "head-v", "attestation:w:v:1": "r"},
		map[string]string{"w": "head-w", "v": "head-v", record.HeadReadKey("t"): "head-t"})
	before := tasksOf(t, f.pool, f.engine, f.issue.Key)["t"]
	var source map[string]string
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		stored, err := f.engine.store.Plan(ctx, tx, f.issue.Key, 1)
		if err != nil {
			return err
		}
		var ready bool
		source, ready = stored.JoinInputs("t")
		if !ready || source["attestation:w:v:1"] != "r" {
			t.Fatalf("the first join captured %v, ready %t; want attestation:w:v:1=r", source, ready)
		}
		return f.engine.store.PutAttestation(ctx, tx, record.Attestation{Issue: f.issue.Key, Generation: 1, Task: "w",
			Attester: "v", Position: 1, Entry: 2, SourceHead: "head-w", ReadHead: "r2", Verdict: "pass"})
	})
	fact := intake.TaskJoined{Issue: f.issue.Key, Generation: 1, Task: "t", Branch: before.BranchOf(f.issue.Key),
		Needs: before.Needs, Attempt: before.JoinAttempt, Head: "old-joined-head", SourceHeads: source, Inputs: source}
	apply := applyFactsRaw(t, f.pool, f.engine)
	first := apply("old-join-answer", fact)
	if first.Duplicate {
		t.Fatal("the first join answer was treated as a replay")
	}
	after := tasksOf(t, f.pool, f.engine, f.issue.Key)["t"]
	if after.StepWait != record.StepWaitJoin || after.JoinAttempt != before.JoinAttempt+1 {
		t.Fatalf("the stale join left T at wait %q, attempt %d; want a fresh join after %d", after.StepWait, after.JoinAttempt, before.JoinAttempt)
	}
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		stored, err := f.engine.store.Plan(ctx, tx, f.issue.Key, 1)
		if err != nil {
			return err
		}
		inputs, ready := stored.JoinInputs("t")
		if !ready || inputs["attestation:w:v:1"] != "r2" {
			t.Fatalf("the replacement join captured %v, ready %t; want attestation:w:v:1=r2", inputs, ready)
		}
		return nil
	})
	replay := apply("old-join-answer", fact)
	if !replay.Duplicate {
		t.Fatalf("the same join fact was not classified as a replay: %+v", replay)
	}
	if got := tasksOf(t, f.pool, f.engine, f.issue.Key)["t"]; got.JoinAttempt != after.JoinAttempt {
		t.Fatalf("replaying the same fact changed join attempt from %d to %d", after.JoinAttempt, got.JoinAttempt)
	}
}
