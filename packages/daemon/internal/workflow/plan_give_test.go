package workflow

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg/testdb"
)

func settledRows(t *testing.T, pool *pgxpool.Pool, engine *Engine) map[string]string {
	t.Helper()
	bootBefore(t, pool, engine)
	return testdb.TableRows(t, pool)
}

func TestAGiveOfTheVersionInForceAppliesNothingWhateverItsID(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	recordedAt(t, pool, "LEGION-208", "LEGION-208")
	given := ownersPlan(t, "LEGION-208", 1, 1, givenTask(t, "Build the widget.", "implementer", "reviewer"))
	mustTake(t, "version 1", applyFacts(t, pool, engine)(planID("LEGION-208", 1, 1), given))
	before := settledRows(t, pool, engine)

	for _, id := range []string{planID("LEGION-208", 1, 1), planID("LEGION-208", 1, 1) + ":" + string(given.GivenBy)} {
		if result := applyFacts(t, pool, engine)(id, given); !reflect.DeepEqual(result, intake.Result{}) {
			t.Errorf("version 1 given again as %s = %+v, refusal %+v, want it answered with no refusal", id, result, result.Refusal)
		}
		if !processed(t, pool, id) {
			t.Errorf("the give %s is not marked, want it marked for a release before", id)
		}
	}
	if changed := testdb.ChangedTables(before, testdb.TableRows(t, pool)); !reflect.DeepEqual(changed, []string{"processed_events"}) {
		t.Errorf("the gives again changed the rows of %q, want processed_events alone: the one mark", changed)
	}
}

func TestAGiveIsJudgedOnTheRecordItsSecondDeliveryReads(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		move func(t *testing.T, pool *pgxpool.Pool, engine *Engine, sub, target record.Issue)
		want func(target record.Issue, given intake.PlanGiven) *intake.Refusal
	}{
		{"its giver owns the issue no more",
			func(t *testing.T, pool *pgxpool.Pool, engine *Engine, sub, target record.Issue) {
				adoptInto(t, pool, engine, sub.Key, otherRoot(t, pool))
			},
			func(target record.Issue, given intake.PlanGiven) *intake.Refusal {
				return intake.IssueOutsideTree(target.Key, given.GivenBy, "plan registration")
			}},
		{"the issue moved to a later generation",
			func(t *testing.T, pool *pgxpool.Pool, engine *Engine, sub, target record.Issue) {
				target.Generation++
				seedIssue(t, pool, target)
			},
			func(target record.Issue, given intake.PlanGiven) *intake.Refusal {
				return intake.PlanStaleGeneration(target.Key, target.Generation, target.Generation+1)
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			stepRoot(t, pool, phase.Implementing)
			sub := todoChild(t, pool, "LEGION-209")
			target := stepChild(t, pool, "LEGION-210", phase.Admitted, nil)
			given := ownersPlan(t, target.Key, target.Generation, 1, givenTask(t, "Build the widget.", "implementer", "reviewer"))
			given.GivenBy = claim.Token(treeRoleToken(t, sub.Key, claim.RoleArchitect))
			id := planID(target.Key, target.Generation, 1)
			apply := applyFacts(t, pool, engine)
			mustTake(t, "the sub-architect's version 1", apply(id, given))

			tc.move(t, pool, engine, sub, target)
			before := settledRows(t, pool, engine)
			result := apply(id, given)
			if want := tc.want(target, given); !reflect.DeepEqual(result.Refusal, want) || result.Duplicate {
				t.Errorf("the second delivery = %+v, want the refusal %+v", result, want)
			}
			if changed := testdb.ChangedTables(before, testdb.TableRows(t, pool)); len(changed) != 0 {
				t.Errorf("the refused delivery changed the rows of %q, want no table changed", changed)
			}
		})
	}
}

func TestARedeliveredPlanGiveWritesNothingASecondTime(t *testing.T) {
	t.Parallel()
	widget := func(t *testing.T) plan.Task { return givenTask(t, "Build the widget.", "implementer", "reviewer") }
	type delivery struct {
		writes bool
		want   *intake.Refusal
	}
	for _, tc := range []struct {
		name       string
		setup      func(t *testing.T, pool *pgxpool.Pool, engine *Engine) (string, intake.PlanGiven)
		deliveries []delivery
	}{
		{"refused for good: an issue recorded past admitted with no plan rows",
			func(t *testing.T, pool *pgxpool.Pool, engine *Engine) (string, intake.PlanGiven) {
				root := stepRoot(t, pool, phase.Done)
				seedAt(t, pool, root, phase.Done)
				return planID(root.Key, root.Generation, 1), ownersPlan(t, root.Key, root.Generation, 1, widget(t))
			},
			[]delivery{{false, intake.PlanRefused([]plan.Refusal{intake.StartedBeforePlans("LEGION-208")})},
				{false, intake.PlanRefused([]plan.Refusal{intake.StartedBeforePlans("LEGION-208")})}}},
		{"PLAN_REFUSED: the issue's group takes no plan from its owner",
			func(t *testing.T, pool *pgxpool.Pool, engine *Engine) (string, intake.PlanGiven) {
				root := stepRoot(t, pool, phase.Admitted)
				drawnInto(t, pool, root.Key, "planning", "b", "default")
				return planID(root.Key, root.Generation, 1), ownersPlan(t, root.Key, root.Generation, 1, widget(t))
			},
			[]delivery{{false, defaultGroupPlanRefused()}, {false, defaultGroupPlanRefused()}}},
		{"a plan given in a lingering tree",
			func(t *testing.T, pool *pgxpool.Pool, engine *Engine) (string, intake.PlanGiven) {
				root := stepRoot(t, pool, phase.Implementing)
				seedAt(t, pool, root, phase.Implementing)
				member := stepChild(t, pool, "LEGION-209", phase.Admitted, nil)
				leaveAs(t, pool, engine, root.Key, "done")
				return planID(member.Key, member.Generation, 1), ownersPlan(t, member.Key, member.Generation, 1, widget(t))
			},
			[]delivery{{false, lingeringPlan()}, {false, lingeringPlan()}}},
		{"a plan whose first apply failed",
			func(t *testing.T, pool *pgxpool.Pool, engine *Engine) (string, intake.PlanGiven) {
				root := stepRoot(t, pool, phase.Admitted)
				id, given := planID(root.Key, root.Generation, 1), ownersPlan(t, root.Key, root.Generation, 1, widget(t))
				before := settledRows(t, pool, engine)
				if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "api", id, given, historicalPlanWriter{engine}, laterHandlerFails{}); err == nil {
					t.Fatal("premise: the apply with a failing handler succeeded, want it failed")
				}
				if changed := testdb.ChangedTables(before, testdb.TableRows(t, pool)); len(changed) != 0 {
					t.Fatalf("premise: the failed apply changed the rows of %q, want no table changed", changed)
				}
				return id, given
			},
			[]delivery{{true, nil}, {false, nil}}},
		{"a plan taken",
			func(t *testing.T, pool *pgxpool.Pool, engine *Engine) (string, intake.PlanGiven) {
				root := stepRoot(t, pool, phase.Admitted)
				return planID(root.Key, root.Generation, 1), ownersPlan(t, root.Key, root.Generation, 1, widget(t))
			},
			[]delivery{{true, nil}, {false, nil}, {false, nil}}},
		{"a plan taken before its tree began to linger",
			func(t *testing.T, pool *pgxpool.Pool, engine *Engine) (string, intake.PlanGiven) {
				root := stepRoot(t, pool, phase.Implementing)
				member := stepChild(t, pool, "LEGION-209", phase.Admitted, nil)
				id, given := planID(member.Key, member.Generation, 1), ownersPlan(t, member.Key, member.Generation, 1, widget(t))
				mustTake(t, "version 1", applyFacts(t, pool, engine)(id, given))
				leaveAs(t, pool, engine, root.Key, "done")
				return id, given
			},
			[]delivery{{false, lingeringPlan()}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			id, given := tc.setup(t, pool, engine)
			for i, want := range tc.deliveries {
				before := settledRows(t, pool, engine)
				result := applyFacts(t, pool, engine)(id, given)
				if !reflect.DeepEqual(result.Refusal, want.want) || result.Duplicate {
					t.Fatalf("delivery %d = %+v, want the refusal %+v", i+1, result, want.want)
				}
				if changed := testdb.ChangedTables(before, testdb.TableRows(t, pool)); (len(changed) != 0) != want.writes {
					t.Fatalf("delivery %d changed the rows of %q, want it to write: %v", i+1, changed, want.writes)
				}
			}
		})
	}
}

func lingeringPlan() *intake.Refusal {
	return &intake.Refusal{Status: 409, Code: "TREE_LINGERING",
		Message: "the tree LEGION-208 is lingering after it left the workflow, so version 1 of the owner's plan of LEGION-209 changed nothing"}
}
