package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// TestAnIndependentPassClearsTheHoldAndNothingElse is the one valid recovery, on the shape whose
// independent side the release-term arm already drives to a released merge. m implements its own
// work and its only own checker is its implementer, which holds m's merge. Then a later task r
// checks m and reports a pass, produced through intake.ApplyFact rather than seeded. The arms
// differ only in r's checker: the agent that implemented m, or an agent of its own.
//
// m does not merge — r, the task with no dependents, is the plan's merging task — so the hold the
// author's pass leaves on m is its completion. The independent arm must complete m; the author
// arm must leave it passed, since a second pass from the same author is not a recovery. Both arms
// must leave a done, start no merger of m and invent no pass.
func TestAnIndependentPassClearsTheHoldAndNothingElse(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		checker claim.Agent
		release bool
	}{
		{name: "r's checker is the agent that implemented m", checker: "impl-m"},
		{name: "r's checker is an agent of its own", checker: "test-r", release: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"impl-a", "rev-a"},
					state: record.TaskRunning, place: stepPlace(2)},
				planTask{id: "m", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"impl-m", "impl-m"},
					needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(2)},
				planTask{id: "r", steps: []string{"tester"}, agents: []claim.Agent{tc.checker},
					needs: []string{"m"}, state: record.TaskRunning, place: stepPlace(1)})
			records := record.NewStore()
			implemented := func(task, head string) {
				t.Helper()
				seedRecord(t, f.pool, func(tx pgx.Tx) error {
					if err := records.SetPassedHead(t.Context(), tx, f.issue.Key, 1, task, head); err != nil {
						return err
					}
					return records.PutPhase(t.Context(), tx, record.PhaseRow{Issue: f.issue.Key, Role: claim.RoleImplementer,
						StepTask: task, StepPlace: 1, HandoffCommit: head, HandoffRecord: "impl-" + task + "-report",
						HandoffVersion: 1, CompletedAt: stepClock})
				})
			}
			tested := func(task string, position int, agent claim.Agent, head string, inputs map[string]string) {
				t.Helper()
				deliverStart(t, f.pool, f.issue.Key, task, claim.RoleTester)
				run := taskRoleRun(t, f.pool, f.engine, f.issue.Key, task, claim.RoleTester)
				joined := tasksOf(t, f.pool, f.engine, f.issue.Key)[task]
				done := completedBy(t, f.issue.Key, claim.RoleTester, agent, task, "pass")
				done.Commit, done.HandoffRecord, done.Claim, done.Entry = head, "test-"+task, run.Claim, run.Entry.Entry
				done.AttestationRead = &intake.AttestationRead{Task: task, Position: position, Entry: done.Entry,
					Attempt: joined.JoinAttempt, Head: head, Inputs: inputs}
				mustTake(t, task+"'s test", completeRaw(t, f.pool, f.engine, "tested-"+task, done))
			}

			// a is implemented and checked by an agent of its own.
			deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleReviewer)
			implemented("a", "head-a")
			aRun := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "a", claim.RoleReviewer)
			aReview := completedBy(t, f.issue.Key, claim.RoleReviewer, "rev-a", "a", "")
			aReview.Commit, aReview.HandoffRecord, aReview.Claim, aReview.Entry = "head-a", "review-a", aRun.Claim, aRun.Entry.Entry
			mustTake(t, "a's review", completeRaw(t, f.pool, f.engine, "reviewed-a", aReview))
			onTask(t, f.pool, f.engine, f.issue.Key, "a", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
				row, err := f.engine.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
				if err != nil {
					return err
				}
				row.Decision = &record.ReviewDecision{State: "approved", Head: "head-a"}
				if err := records.PutPhase(ctx, tx, row); err != nil {
					return err
				}
				if _, err := f.engine.approveAttestation(ctx, tx, s, row); err != nil {
					return err
				}
				return f.engine.transition(ctx, tx, s, TriggerReviewApproved, record.TaskPlace{}, row, nil, "")
			})

			// m is implemented and tested by its own implementer: the pass that holds it.
			implemented("m", "head-m")
			tested("m", 2, "impl-m", "head-m", map[string]string{"m": "head-m"})
			for _, id := range []string{"a", "m"} {
				proveTaskHead(t, f.pool, f.engine, f.issue.Key, id)
			}
			if held := len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "m")); held != 0 {
				t.Fatalf("m started %d mergers on its implementer's own pass: this case cannot show a recovery", held)
			}

			// The recovery: r checks m, through the same route.
			tested("r", 1, tc.checker, "head-r", map[string]string{"m": "head-m"})
			proveTaskHead(t, f.pool, f.engine, f.issue.Key, "r")

			after := tasksOf(t, f.pool, f.engine, f.issue.Key)
			mergers := len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "m"))
			stored := recoveryPlan(t, f)
			var evidence []record.Attestation
			seedRecord(t, f.pool, func(tx pgx.Tx) (err error) {
				evidence, err = records.Attestations(t.Context(), tx, f.issue.Key, 1)
				return err
			})
			for _, e := range evidence {
				t.Logf("EVIDENCE %s: task %q attester %q position %d by %q verdict %q source %q read %q",
					tc.name, e.Task, e.Attester, e.Position, attesterAgent(stored, e), e.Verdict, e.SourceHead, e.ReadHead)
			}
			t.Logf("OUTCOME %s: a is %s; m is %s at %+v; r is %s; mergers of m %d; independent over m %t",
				tc.name, after["a"].State, after["m"].State, after["m"].Place, after["r"].State, mergers,
				independentPassStands(stored, "m", evidence))

			if completed := after["m"].State == record.TaskDone; completed != tc.release {
				t.Errorf("%s: m completed %t, want %t: only a pass from an agent that wrote none of m clears its hold", tc.name, completed, tc.release)
			}
			if mergers != 0 {
				t.Errorf("%s: m started %d mergers; r is the plan's merging task, so clearing m's hold releases no merge of m", tc.name, mergers)
			}
			if after["a"].State != record.TaskDone {
				t.Errorf("%s: a reads %s, want it still done: clearing m's hold re-runs no input", tc.name, after["a"].State)
			}
			for _, e := range evidence {
				if attesterAgent(stored, e) == "" {
					t.Errorf("%s: the store holds a pass of %s by %s at %d whose step names no agent: no pass may be invented",
						tc.name, e.Task, e.Attester, e.Position)
				}
			}
		})
	}
}

func recoveryPlan(t *testing.T, f *attestationFixture) *record.StoredPlan {
	t.Helper()
	var stored *record.StoredPlan
	seedRecord(t, f.pool, func(tx pgx.Tx) (err error) {
		stored, err = record.NewStore().Plan(t.Context(), tx, f.issue.Key, 1)
		return err
	})
	return stored
}
