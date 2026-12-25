package workflow

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

func TestATesterFirstJoinEndClearsADismissedRequest(t *testing.T) {
	t.Parallel()
	for _, dismissed := range []bool{false, true} {
		t.Run(fmt.Sprintf("dismissed=%t", dismissed), func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
				planTask{id: "c", steps: []string{"tester", plan.JoinMark + "reviewer"}, agents: []claim.Agent{"test-c", "rev-c"}, needs: []string{"a"},
					state: record.TaskWaiting})
			key, gen, pr := f.issue.Key, f.issue.Generation, f.pulls["c"]
			if dismissed {
				pr.DismissedReviewIDs = []int64{42}
				seedPR(t, f.pool, pr)
			}
			seedRecord(t, f.pool, func(tx pgx.Tx) error {
				ctx, records := t.Context(), f.engine.store
				if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, key, gen, "c"), stepPlace(1), record.TaskRunning); err != nil {
					return err
				}
				if err := records.SetJoinedHeads(ctx, tx, key, gen, "c", "", nil); err != nil {
					return err
				}
				row := record.PhaseRow{Issue: key, Role: claim.RoleReviewer, StepTask: "c", StepPlace: 2,
					Decision: &record.ReviewDecision{State: "changes_requested", ReviewID: 42, Head: pr.HeadSHA, Person: true}}
				if err := records.PutPhase(ctx, tx, row); err != nil {
					return err
				}
				if _, err := recordtest.SeedLegacyJoinWait(ctx, tx, key, gen, "c", stepClock); err != nil {
					return err
				}
				return records.KeepWaitedStart(ctx, tx, key, gen, "c", record.WaitedStart{StepWaitFrom: phase.Implementing, StartFirst: true})
			})
			standAsRows(t, f.pool, key)
			assertNothingStarted(t, f.pool, key, "c", stepPlace(1))
			assertNothingStarted(t, f.pool, key, "c", stepPlace(2))
			onTask(t, f.pool, f.engine, key, "c", func(_ context.Context, _ pgx.Tx, s TaskScope) error {
				if s.walk.Wait != record.StepWaitJoin || !s.reviewRoundStands() ||
					s.walk.endingRole(s.walk.placePhase()) != claim.RoleTester || s.walk.joinedPlace(claim.RoleReviewer) != 2 {
					return fmt.Errorf("setup: C's join is no review round that ends at its tester's step")
				}
				return nil
			})
			if row := reviewerRowOf(t, f.pool, key, "c"); row.StepPlace != 2 || row.Decision == nil || row.Decision.ReviewID != 42 {
				t.Fatalf("setup: C's reviewer at step 2 did not hold request 42: %+v", row)
			}
			settleOnce(t, f.pool, f.engine, key)
			if c := tasksOf(t, f.pool, f.engine, key)["c"]; c.State != record.TaskRunning || c.Place != stepPlace(1) ||
				c.StepWait != record.StepWaitNone || c.JoinAttempt != 1 || c.JoinedHead != "" || c.JoinedInputs["a"] != "head-a" {
				t.Fatalf("C after settling the saved start = %+v; want its tester-first step running at attempt 1 with A pinned and no proved head", c)
			}
			for _, role := range []claim.Role{claim.RoleTester, claim.RoleReviewer} {
				if starts := startsOfTask(t, f.pool, key, role, "c"); len(starts) != 1 {
					t.Fatalf("C's %s starts after the settle = %+v; want one", role, starts)
				}
			}
			row := reviewerRowOf(t, f.pool, key, "c")
			if d := row.Decision; row.StepPlace != 2 || dismissed && d != nil ||
				!dismissed && (d == nil || d.ReviewID != 42 || d.State != "changes_requested" || d.Head != pr.HeadSHA || !d.Person) {
				t.Errorf("C's reviewer at step %d after the settle holds %+v; want request 42 only while GitHub has not dismissed it", row.StepPlace, d)
			}
		})
	}
}

func reportAtTheGate(t *testing.T, f *attestationFixture, apply func(string, intake.Fact) intake.Result, pr record.PullRequest) {
	t.Helper()
	report := completedBy(t, f.issue.Key, claim.RoleReviewer, "rev-m", "m", "")
	report.Commit, report.HandoffRecord = pr.HeadSHA, "m-review"
	report.Entry = taskRoleRun(t, f.pool, f.engine, f.issue.Key, "m", claim.RoleReviewer).Entry.Entry
	apply("m-review", report)
}

func answerTheGate(t *testing.T, f *attestationFixture, pr record.PullRequest) record.PlanTask {
	t.Helper()
	if read, queued := f.queuedRead("m"); queued && tasksOf(t, f.pool, f.engine, f.issue.Key)["m"].StepWait == record.StepWaitAttestation {
		f.answerRead(read, pr.HeadSHA, map[string]string{"a": "head-a"}, map[string]string{"a": "head-a", "head:m": pr.HeadSHA})
	}
	return tasksOf(t, f.pool, f.engine, f.issue.Key)["m"]
}
