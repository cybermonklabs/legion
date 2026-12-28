package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// TestTheEngineGateReadsWhoAttested drives a task to its merge through the engine's own release
// decision, on the sequence TestFailedAttestedInputReturnsOnceToItsLastImplementationAndRejoins
// already drives to done, and changes one thing between its arms: the agent of c's checkers. On
// the author arm they are the agent that implemented a, the work they attest; on the independent
// arm they are agents of their own. Everything else — the plan, the heads, the reads, the approval
// — is identical, so an outcome can be attributed to who attested.
//
// It reports release and completion separately: a task reaching done on its author's own pass is
// not the same finding as a merge released on it.
func TestTheEngineGateReadsWhoAttested(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name             string
		tester, reviewer claim.Agent
		wantRelease      bool
	}{
		{name: "the checkers are the agent that implemented the input", tester: "implementer", reviewer: "implementer"},
		{name: "the checkers are agents of their own", tester: "tester", reviewer: "reviewer", wantRelease: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"planner", "implementer"}, agents: []claim.Agent{"planner", "implementer"},
					state: record.TaskPassed, place: stepPlace(2)},
				planTask{id: "c", steps: []string{"tester", "reviewer"}, agents: []claim.Agent{tc.tester, tc.reviewer},
					needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
			records := record.NewStore()
			inputs := map[string]string{"a": "head-a"}

			deliverStart(t, f.pool, f.issue.Key, "c", claim.RoleTester)
			c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
			run := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "c", claim.RoleTester)
			passed := completedBy(t, f.issue.Key, claim.RoleTester, tc.tester, "c", "pass")
			passed.Commit, passed.HandoffRecord, passed.Claim = "head-c", "test-report-c", run.Claim
			passed.Entry = run.Entry.Entry
			passed.AttestationRead = &intake.AttestationRead{Task: "c", Position: 1, Entry: passed.Entry,
				Attempt: c.JoinAttempt, Head: passed.Commit, Inputs: inputs}
			mustTake(t, "c's test of a", completeRaw(t, f.pool, f.engine, "passed-c", passed))
			t.Logf("STAGE %s: after c's test, a is %s", tc.name, tasksOf(t, f.pool, f.engine, f.issue.Key)["a"].State)

			deliverStart(t, f.pool, f.issue.Key, "c", claim.RoleReviewer)
			reviewRun := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "c", claim.RoleReviewer)
			reviewed := completedBy(t, f.issue.Key, claim.RoleReviewer, tc.reviewer, "c", "")
			reviewed.Commit, reviewed.HandoffRecord, reviewed.Claim = "head-c", "review-report-c", reviewRun.Claim
			reviewed.Entry = reviewRun.Entry.Entry
			mustTake(t, "c's review", completeRaw(t, f.pool, f.engine, "reviewed-c", reviewed))
			t.Logf("STAGE %s: after c's review, a is %s", tc.name, tasksOf(t, f.pool, f.engine, f.issue.Key)["a"].State)
			onTask(t, f.pool, f.engine, f.issue.Key, "c", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
				row, err := f.engine.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
				if err != nil {
					return err
				}
				row.Decision = &record.ReviewDecision{State: "approved", Head: "head-c"}
				if err := records.PutPhase(ctx, tx, row); err != nil {
					return err
				}
				ready, err := f.engine.approveAttestation(ctx, tx, s, row)
				if err != nil {
					return err
				}
				if !ready {
					t.Logf("%s: the reviewer could not attest its joined head", tc.name)
				}
				return f.engine.transition(ctx, tx, s, TriggerReviewApproved, record.TaskPlace{}, row, nil, "")
			})
			t.Logf("STAGE %s: after the approval's transition, a is %s", tc.name, tasksOf(t, f.pool, f.engine, f.issue.Key)["a"].State)
			for _, id := range []string{"a", "c"} {
				proveTaskHead(t, f.pool, f.engine, f.issue.Key, id)
				t.Logf("STAGE %s: after proving %s's head, a is %s", tc.name, id, tasksOf(t, f.pool, f.engine, f.issue.Key)["a"].State)
			}
			seedRecord(t, f.pool, func(tx pgx.Tx) error {
				stored, err := records.Plan(t.Context(), tx, f.issue.Key, 1)
				if err != nil {
					return err
				}
				rows, err := records.Attestations(t.Context(), tx, f.issue.Key, 1)
				if err != nil {
					return err
				}
				authors, known := stored.ImplementationAuthors("a")
				var agents []string
				for _, row := range rows {
					agents = append(agents, stored.AttesterAgent(row))
				}
				t.Logf("ADAPTER %s: a's authors %v (known %t); attesting agents %v; independentPassStands(a) %t",
					tc.name, authors, known, agents, stored.IndependentPassStands("a", rows))
				return nil
			})

			tasks := tasksOf(t, f.pool, f.engine, f.issue.Key)
			var evidence []record.Attestation
			seedRecord(t, f.pool, func(tx pgx.Tx) (err error) {
				evidence, err = records.Attestations(t.Context(), tx, f.issue.Key, 1)
				return err
			})
			merger := len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "c"))
			t.Logf("MEASUREMENT %s: a is %s at %+v; c is %s at %+v waiting %q; mergers started for c: %d",
				tc.name, tasks["a"].State, tasks["a"].Place, tasks["c"].State, tasks["c"].Place, tasks["c"].StepWait, merger)
			for _, a := range evidence {
				t.Logf("EVIDENCE %s: task %q attester %q position %d entry %d attempt %d source %q read %q verdict %q step %q",
					tc.name, a.Task, a.Attester, a.Position, a.Entry, a.Attempt, a.SourceHead, a.ReadHead, a.Verdict, a.Step)
			}
			// Which term refuses, read from the engine's own conjuncts rather than guessed.
			onTask(t, f.pool, f.engine, f.issue.Key, "c", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
				stored, err := records.Plan(ctx, tx, f.issue.Key, 1)
				if err != nil {
					return err
				}
				onMain, err := f.engine.onMainTasks(ctx, tx, s.issue, stored)
				if err != nil {
					return err
				}
				task, _ := stored.TaskOf("c")
				done, err := f.engine.inputsDone(ctx, tx, s.issue, stored, task)
				if err != nil {
					return err
				}
				current, err := f.engine.passedHeadCurrent(ctx, tx, s.issue, stored, task, evidence)
				if err != nil {
					return err
				}
				t.Logf("TERMS %s: joinedCurrent %t, taskAttested %t, attesterCovered %t, containsAttestationHeads %t, inputsDone %t, passedHeadCurrent %t",
					tc.name, joinedCurrent(stored, task), taskAttested(stored, "c", evidence, onMain),
					attesterCovered(stored, "c", "c", evidence, onMain), containsAttestationHeads(stored, task, evidence), done, current)
				ready, err := f.engine.mergeAttested(ctx, tx, &s)
				if err != nil {
					return err
				}
				if ready != tc.wantRelease {
					t.Errorf("merge gate = %t, want %t", ready, tc.wantRelease)
				}
				return nil
			})
			t.Logf("OUTCOME %s: released %t; a completed %t", tc.name, merger > 0, tasks["a"].State == record.TaskDone)
		})
	}
}
