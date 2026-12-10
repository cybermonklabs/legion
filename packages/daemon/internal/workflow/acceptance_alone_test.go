package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A plan whose one task is the owner's acceptance alone, needing no other task, is taken, and the
// task ends at the commit the owner read, with no merge, on LEGION-208 with no pull request record
// (acceptingFirst):
//
//  1. plan.Refusals gives the plan no refusal; the same task with `needs` naming another task is
//     not taken.
//  2. The owner's sign_off naming no commit is refused 409 OWNER_COMMIT_REQUIRED: no step before
//     the acceptance reported one. The task stays at accepting, step 1, and no commit is recorded.
//  3. The owner's sign_off naming commit X is taken, and the acceptance's row records X as its
//     reviewed commit and the commit of its report.
//  4. The task then runs its retro, the owner's, told as one owner-step; the owner's rated report of
//     it is taken and the issue is done. No merger start is queued and no merge forward is asked at
//     any point.
func TestAnAcceptanceAloneTaskEndsAtTheCommitTheOwnerReadWithNoMerge(t *testing.T) {
	t.Parallel()
	steps, err := plan.ParseSteps("acceptance:owner")
	if err != nil {
		t.Fatal(err)
	}
	alone := plan.Plan{Tasks: []plan.Task{{ID: "a", Steps: steps}}}
	if refusals := plan.Refusals(alone, record.BuiltinDeployment); len(refusals) != 0 {
		t.Fatalf("the plan acceptance:owner alone is refused %+v, want it taken", refusals)
	}
	implementer, err := plan.ParseSteps("implementer")
	if err != nil {
		t.Fatal(err)
	}
	needing := plan.Plan{Tasks: []plan.Task{{ID: "a", Needs: []string{"b"}, Steps: steps}, {ID: "b", Steps: implementer}}}
	if refusals := plan.Refusals(needing, record.BuiltinDeployment); len(refusals) == 0 {
		t.Fatal("the task acceptance:owner needing task b is taken, want it refused")
	}

	pool, engine := migratedPool(t), returnEngine()
	root := acceptingFirst(t, pool, engine, "acceptance:owner")
	owner := subArchitect(t, root.Key)

	refusedWith(t, applyFacts(t, pool, engine)("sign-off-no-commit", signOffWith(t, pool, engine, root.Key, owner, "", true)), "OWNER_COMMIT_REQUIRED")
	assertWalksAt(t, pool, engine, root.Key, phase.Accepting, stepPlace(1))
	noCommitRecorded(t, pool, engine, root.Key)

	takenEnd(t, pool, engine, "the owner's sign_off naming X", signOffWith(t, pool, engine, root.Key, owner, commitX, true))
	var accepted record.PhaseRow
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := engine.store.Phases(ctx, tx, root.Key)
		for _, row := range rows {
			if row.Role == claim.RoleAcceptance && row.StepTask == "a" && row.StepPlace == 1 {
				accepted = row
			}
		}
		return err
	})
	if accepted.ReviewedHead != commitX || accepted.HandoffCommit != commitX {
		t.Fatalf("the acceptance's row after the sign_off naming X = %+v, want X recorded as its reviewed commit and its report's", accepted)
	}

	assertWalksAt(t, pool, engine, root.Key, phase.Retro, record.TaskPlace{Kind: record.PlaceRetro})
	run := featureRun(t, pool, engine, root.Key, "a", 0)
	if run.Claim != owner || run.Role != claim.RoleArchitect {
		t.Fatalf("the retro's run = %+v, want the owner's", run)
	}
	if told := ownerSteps(t, pool, root.Key); len(told) == 0 || told[len(told)-1].OwnerStep == nil || told[len(told)-1].OwnerStep.Kind != record.PlaceRetro {
		t.Fatalf("the owner-steps after the sign_off = %+v, want the newest of the retro", told)
	}
	rating := record.PlanRating{Rating: 4, Reason: "The acceptance alone fit the work."}
	takenEnd(t, pool, engine, "the owner's retro report", intake.HandoffComplete{
		Issue: root.Key, Task: "a", Claim: owner, Role: claim.RoleImplementer, Generation: run.Ref.Generation(),
		Entry: run.Entry.Entry, OwnerRun: run.Ref, Summary: "retro done", PlanRating: &rating, MustRate: true})
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Done {
		t.Fatalf("after the owner's retro report %s stands in %s, want done", root.Key, issue.Phase)
	}
	if starts := roleStartsOf(t, pool, root.Key, claim.RoleMerger); len(starts) != 0 {
		t.Fatalf("the task queued merger starts %+v, want none", starts)
	}
	if asked := mergeForwardMessages(t, pool); len(asked) != 0 {
		t.Fatalf("the task asked merge forwards %+v, want none", asked)
	}
}
