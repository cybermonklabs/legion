package workflow

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAWalkWithNoPlanRowsAndNoPullRequestRecordEndsAtItsRetro(t *testing.T) {
	t.Parallel()
	for _, present := range []bool{false, true} {
		t.Run(map[bool]string{false: "a merged record appears after the final pass", true: "record present at the final pass"}[present], func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Accepting)
			seedAt(t, pool, root, phase.Accepting)
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				return engine.markRunStarted(ctx, tx, root)
			})
			if !present {
				removeFeaturePR(t, pool, root.Key)
			}
			if result := signsOff(t, pool, engine, root.Key); result.Refusal != nil {
				t.Fatalf("sign-off = %+v", result)
			}
			if present {
				assertWalksAt(t, pool, engine, root.Key, phase.Merging, record.TaskPlace{Kind: record.PlaceMerge})
				implementer := claim.Token(treeRoleToken(t, root.Key, claim.RoleImplementer))
				mustTake(t, "legacy parallel retro", applyFacts(t, pool, engine)("retro", intake.RetroReport{Issue: root.Key, Claim: implementer, Generation: root.Generation, PlanRating: record.PlanRating{Rating: 4, Reason: "The default steps fit."}}))
				if starts := roleStartsOf(t, pool, root.Key, claim.RoleMerger); len(starts) != 1 {
					t.Fatalf("legacy PR-present starts = %+v", starts)
				}
			} else {
				assertWalksAt(t, pool, engine, root.Key, phase.Retro, record.TaskPlace{Kind: record.PlaceRetro})
				seedPR(t, pool, record.PullRequest{Issue: root.Key, Repo: root.GitHubRepo, Branch: claim.IssueBranch(root.Key), Number: 42, State: record.PullRequestMerged, HeadSHA: stepHead, MergeSHA: "merge-42"})
				move(t, pool, engine, root.Key, TriggerRetroCompleted, record.TaskPlace{}, record.PhaseRow{})
				if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Done {
					t.Fatalf("legacy no-PR end = %+v", got)
				}
				if starts := roleStartsOf(t, pool, root.Key, claim.RoleMerger); len(starts) != 0 {
					t.Fatalf("legacy no-PR merger starts = %+v", starts)
				}
				if check := productionCheck(t, pool, root.Key); check != nil {
					t.Fatalf("legacy no-PR production check = %+v", check)
				}
			}
		})
	}
}

func TestAHandedOverTaskKeepsWhetherItHadAPullRequestAtItsLastStep(t *testing.T) {
	t.Parallel()
	pool, engine, root := featureNoPRTask(t, "tester")
	mustTake(t, "tester pass", featureReport(t, pool, engine, "tested", root.Key, "a", claim.RoleTester, 1, "pass", stepHead))
	seedPR(t, pool, record.PullRequest{Issue: root.Key, Repo: root.GitHubRepo, Branch: claim.IssueBranch(root.Key), Number: 42, State: record.PullRequestOpen, HeadSHA: stepHead})
	seedRecord(t, pool, func(tx pgx.Tx) error { return record.NewStore().CarryPlan(t.Context(), tx, root.Key, 1, 2, true) })
	execSQL(t, pool, `update issues set generation = 2 where key = $1`, root.Key)
	move(t, pool, engine, root.Key, TriggerRetroCompleted, record.TaskPlace{}, record.PhaseRow{})
	if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Done {
		t.Fatalf("carried no-PR decision ended at %+v", got)
	}
	if starts := roleStartsOf(t, pool, root.Key, claim.RoleMerger); len(starts) != 0 {
		t.Fatalf("carried no-PR task started merger %+v", starts)
	}
	if check := productionCheck(t, pool, root.Key); check != nil {
		t.Fatalf("carried no-PR task opened %+v", check)
	}
}

func TestAStepOfTheTypeReviewWithNoPullRequestEndsByItsVerdict(t *testing.T) {
	t.Parallel()
	for _, verdict := range []string{"pass", "fail"} {
		t.Run(verdict, func(t *testing.T) {
			pool, engine, root := featureNoPRTask(t, "planner", "reviewer")
			mustTake(t, "planner report", featureReport(t, pool, engine, "planned", root.Key, "a", claim.RolePlanner, 1, "", stepHead))
			mustTake(t, "reviewer verdict", featureReport(t, pool, engine, "The plan names no rollback.", root.Key, "a", claim.RoleReviewer, 2, verdict, stepHead))
			if verdict == "pass" {
				assertWalksAt(t, pool, engine, root.Key, phase.Retro, record.TaskPlace{Kind: record.PlaceRetro})
				if told := ownerSteps(t, pool, root.Key); len(told) != 1 || told[0].Phase != phase.Retro {
					t.Fatalf("reviewer pass told %+v", told)
				}
			} else {
				task := planStandingOf(t, pool, engine, root.Key, root.Generation).task(t)
				if task.State != record.TaskStopped {
					t.Fatalf("no-return review fail = %+v", task)
				}
				told := noticesOf(t, pool, root.Key, "task-stopped")
				if len(told) != 1 || told[0].Role != claim.RoleReviewer || told[0].Phase != phase.Reviewing {
					t.Fatalf("review fail told %+v", told)
				}
				for _, part := range []string{"task a of " + root.Key + " was stopped", "step 2 (reviewer) failed"} {
					if !strings.Contains(told[0].Reason, part) {
						t.Fatalf("stopped notice omits %q: %s", part, told[0].Reason)
					}
				}
			}
		})
	}
	t.Run("explicit return to planner preserves the reviewed head", func(t *testing.T) {
		pool, engine, root := featureNoPRTask(t, "planner", "reviewer")
		mustTake(t, "planner X", featureReport(t, pool, engine, "planned", root.Key, "a", claim.RolePlanner, 1, "", stepHead))
		run := featureRun(t, pool, engine, root.Key, "a", 2)
		mustTake(t, "reviewer return", applyFacts(t, pool, engine)("return", intake.HandoffComplete{Issue: root.Key, Task: "a", Generation: run.Ref.Generation(), Role: claim.RoleReviewer, Claim: run.Claim, Entry: run.Entry.Entry, Verdict: "fail", Commit: stepHead, Summary: "The rollback is missing.", ReturnTo: 1, HandoffRecord: "review-1", HandoffVersion: 1}))
		assertWalksAt(t, pool, engine, root.Key, phase.Planning, record.ReportedPlace(1))
		mustTake(t, "planner Y", featureReport(t, pool, engine, "planned-again", root.Key, "a", claim.RolePlanner, 1, "", "6666666666666666666666666666666666666666"))
		if next := lastStartOf(t, pool, root.Key, claim.RoleReviewer); !strings.Contains(next.Task, "Last reviewed commit: "+stepHead+".") {
			t.Fatalf("next review forgot actual head: %+v", next)
		}
	})
}
