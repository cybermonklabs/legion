package workflow

import (
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestADismissedRequestLeavesWithTheAttestationWait(t *testing.T) {
	t.Parallel()
	for _, exit := range []string{"stop", "verifying"} {
		for _, dismissed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s dismissed=%t", exit, dismissed), func(t *testing.T) {
				t.Parallel()
				f := newAttestationFixture(t,
					planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
					planTask{id: "c", steps: []string{"reviewer"}, agents: []claim.Agent{"rev-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)},
					planTask{id: "z", steps: []string{"implementer"}, agents: []claim.Agent{"impl-z"}, needs: []string{"c"}, state: record.TaskWaiting})
				key, pr := f.issue.Key, f.pulls["c"]
				row := reviewerRowOf(t, f.pool, key, "c")
				if row.Role == "" {
					row = record.PhaseRow{Issue: key, Role: claim.RoleReviewer, StepTask: "c", StepPlace: 1}
				}
				row.Decision = &record.ReviewDecision{State: "changes_requested", ReviewID: 42, Head: pr.HeadSHA, Person: true}
				seedRecord(t, f.pool, func(tx pgx.Tx) error { return f.engine.store.PutPhase(t.Context(), tx, row) })
				report := completedBy(t, key, claim.RoleReviewer, "rev-c", "c", "fail")
				report.Commit, report.HandoffRecord, report.FailedTasks = pr.HeadSHA, "c-fails-a", []string{"a"}
				report.Entry = taskRoleRun(t, f.pool, f.engine, key, "c", claim.RoleReviewer).Entry.Entry
				mustTake(t, "C's reviewer failing A under request 42", completeRaw(t, f.pool, f.engine, "c-fails-a", report))
				if tasks := tasksOf(t, f.pool, f.engine, key); tasks["a"].State != record.TaskRunning || tasks["c"].StepWait != record.StepWaitAttestation {
					t.Fatalf("setup: after C failed A, A = %+v and C = %+v; want A back at its implementation and C waiting for its attestation", tasks["a"], tasks["c"])
				}
				if held := reviewerRowOf(t, f.pool, key, "c"); held.StepPlace != 1 || held.Decision == nil || held.Decision.ReviewID != 42 {
					t.Fatalf("setup: C's reviewer's row at step %d holds %+v; want request 42 at step 1", held.StepPlace, held.Decision)
				}
				if dismissed {
					pr.DismissedReviewIDs = []int64{42}
					seedPR(t, f.pool, pr)
				}
				switch exit {
				case "stop":
					mustTake(t, "the owner's stop of C", applyFactsRaw(t, f.pool, f.engine)("stop-c", ownersStop(t, f.issue, "c")))
				case "verifying":
					seedRecord(t, f.pool, func(tx pgx.Tx) error {
						ctx, records := t.Context(), record.NewStore()
						if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, key, 1, "z"), record.TaskPlace{Kind: record.PlaceMerge}, record.TaskDone); err != nil {
							return err
						}
						_, err := tx.Exec(ctx, `update issues set issue_state = 'verifying' where key = $1`, key)
						return err
					})
					deliverStart(t, f.pool, key, "a", claim.RoleImplementer)
					again := completedBy(t, key, claim.RoleImplementer, "impl-a", "a", "")
					again.Commit, again.HandoffRecord = "head-a1", "a-again"
					again.Entry = taskRoleRun(t, f.pool, f.engine, key, "a", claim.RoleImplementer).Entry.Entry
					pullA := f.pulls["a"]
					pullA.HeadSHA = again.Commit
					seedPR(t, f.pool, pullA)
					mustTake(t, "A's implementation again at head-a1", completeRaw(t, f.pool, f.engine, "a-again", again))
					if c := tasksOf(t, f.pool, f.engine, key)["c"]; c.StepWait != record.StepWaitVerifying {
						t.Fatalf("setup: after A passed again while Z verifies, C = %+v; want it waiting for the verifying", c)
					}
				}
				c := tasksOf(t, f.pool, f.engine, key)["c"]
				if c.StepWait == record.StepWaitAttestation {
					t.Fatalf("C still waits for its attestation after the %s: %+v", exit, c)
				}
				d := reviewerRowOf(t, f.pool, key, "c").Decision
				if kept := d != nil && d.ReviewID == 42; kept == dismissed {
					t.Errorf("after C left its attestation wait (state %s, wait %q) its reviewer's row holds %+v; want request 42 only while GitHub has not dismissed it",
						c.State, c.StepWait, d)
				}
			})
		}
	}
}
