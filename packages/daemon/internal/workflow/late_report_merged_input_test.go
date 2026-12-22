package workflow

import (
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestALateReviewCannotAttachAReportToAnUnbackedRejection(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		merged bool
	}{
		{name: "a merged after its return", merged: true},
		{name: "a still open", merged: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
				planTask{id: "c", steps: []string{"reviewer"}, agents: []claim.Agent{"rev-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
			key, generation := f.issue.Key, f.issue.Generation
			deliverStart(t, f.pool, key, "c", claim.RoleReviewer)
			review := taskRoleRun(t, f.pool, f.engine, key, "c", claim.RoleReviewer)
			c := tasksOf(t, f.pool, f.engine, key)["c"]
			// A legacy rejection can name an entry without a recorded completion.
			decision := record.ReviewDecision{State: "changes_requested", Head: "head-c", Body: "A fails.", Entry: review.Entry.Entry}
			evidence := record.Attestation{Issue: key, Generation: generation, Task: "a", Attester: "c", Position: 1,
				Step: review.Kept.ID, Entry: review.Entry.Entry, Attempt: c.JoinAttempt, SourceHead: "head-a", ReadHead: "head-c", Verdict: "fail"}
			seedRecord(t, f.pool, func(tx pgx.Tx) error {
				ctx, records := t.Context(), record.NewStore()
				id := storedTaskID(t, tx, records, key, generation, "a")
				if err := records.MoveTask(ctx, tx, id, stepPlace(1), record.TaskRunning); err != nil {
					return err
				}
				if err := records.PutReturnCounts(ctx, tx, key, generation, "a", record.ReturnCounts{Pass: 1}); err != nil {
					return err
				}
				if err := records.SetStepWait(ctx, tx, key, generation, "c", record.StepWaitAttestation, new(stepClock)); err != nil {
					return err
				}
				if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleReviewer, Claim: review.Claim,
					StepTask: "c", StepPlace: 1, Decision: &decision}); err != nil {
					return err
				}
				if err := records.PutAttestation(ctx, tx, evidence); err != nil {
					return err
				}
				ended, found, err := records.EndRun(ctx, tx, review.Ref, decision.Head)
				if err == nil && (!found || ended.Mark != record.RunEnded) {
					t.Fatalf("the review run was not ended: %+v", ended)
				}
				return err
			})
			seedRunAt(t, f.pool, key, generation, stepPlace(1).StepPlace("a"), agentClaim(t, key, "impl-a"),
				record.RunEntry{Entry: 2, Task: "Fix A."}, stepClock, true)
			standAsRows(t, f.pool, key)
			if tc.merged {
				a := f.pulls["a"]
				a.State = record.PullRequestMerged
				seedPR(t, f.pool, a)
			}
			beforeTasks := tasksOf(t, f.pool, f.engine, key)
			beforeReview := taskRoleRow(t, f.pool, f.engine, key, "c", claim.RoleReviewer)
			beforeOutbox := lastOutboxID(t, f.pool)
			report := reviewCompletionOfRun(key, review, decision.Head, "fail")
			report.HandoffRecord, report.FailedTasks = "review-report", []string{"a"}
			result := completeRaw(t, f.pool, f.engine, "late-review", report)
			if result.Refusal == nil || result.Refusal.Status != 409 || result.Refusal.Code != "ATTESTATION_WAITING" || !result.Unspent || result.Duplicate {
				t.Fatalf("C's reviewer's late report = %+v (refusal %+v), want 409 ATTESTATION_WAITING, unspent", result, result.Refusal)
			}
			afterTasks := tasksOf(t, f.pool, f.engine, key)
			if a := afterTasks["a"]; a.Counts.Pass != 1 {
				t.Fatalf("the late report returned A again: %+v", a)
			}
			if !reflect.DeepEqual(afterTasks, beforeTasks) {
				t.Fatalf("the refused late report changed the tasks: before %+v, after %+v", beforeTasks, afterTasks)
			}
			if row := taskRoleRow(t, f.pool, f.engine, key, "c", claim.RoleReviewer); !reflect.DeepEqual(row, beforeReview) {
				t.Fatalf("the refused late report changed the saved review: before %+v, after %+v", beforeReview, row)
			}
			if afterOutbox := lastOutboxID(t, f.pool); afterOutbox != beforeOutbox {
				t.Fatalf("the refused late report queued effects: last outbox ID moved from %d to %d", beforeOutbox, afterOutbox)
			}
			seedRecord(t, f.pool, func(tx pgx.Tx) error {
				got, err := record.NewStore().Attestations(t.Context(), tx, key, generation)
				if err == nil && (len(got) != 1 || got[0] != evidence) {
					t.Fatalf("the late report changed the saved failure evidence: got %+v, want [%+v]", got, evidence)
				}
				return err
			})
		})
	}
}
