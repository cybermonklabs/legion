package workflow

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

var ownerAloneStoredSteps = []string{"implementer:owner/implementation"}

func inPlanningC(key string) string {
	return key + " is in the variant c of the experiment planning, whose owner does the whole issue itself in one step."
}

func planNotTakenIn(group string) *intake.Refusal {
	return &intake.Refusal{Status: 409, Code: "PLAN_NOT_TAKEN", Message: group +
		" Legion takes no plan from its owner for this issue, only a version that changes nothing but the text of its running task default. This plan changed nothing."}
}

func stopNotTakenIn(group string) *intake.Refusal {
	return &intake.Refusal{Status: 409, Code: "PLAN_NOT_TAKEN", Message: group +
		" Legion takes no stop of its tasks from its owner. This stop changed nothing."}
}
func assertChosenPlan(t *testing.T, stored *record.StoredPlan, key string, generation uint64, text string, steps []string) {
	t.Helper()
	if stored == nil {
		t.Fatalf("%s generation %d holds no chosen plan", key, generation)
	}
	if v := stored.Version; v.Issue != key || v.Generation != generation || v.Version != 0 || v.Source != record.PlanSourceDefault || v.ArtifactID != "" || v.GivenBy != "" {
		t.Fatalf("chosen plan version = %+v", v)
	}
	if len(stored.Tasks) != 1 {
		t.Fatalf("chosen tasks = %+v", stored.Tasks)
	}
	if task := stored.Tasks[0]; task.Task != plan.DefaultTask || task.PlanVersion != 0 || task.BlockText != text || !task.StepsByDefault {
		t.Fatalf("chosen task = %+v, want default with text %q", task, text)
	}
	if got := stepsOfTask(stored, plan.DefaultTask); !reflect.DeepEqual(got, steps) {
		t.Fatalf("chosen steps = %v, want %v", got, steps)
	}
}
func assertOwnerAlonePlan(t *testing.T, stored *record.StoredPlan, key string, generation uint64) {
	t.Helper()
	assertChosenPlan(t, stored, key, generation, "The owner does the whole issue itself, in one step.", ownerAloneStoredSteps)
}

func TestTheGroupOwnerAloneRunsOneStepOfItsOwner(t *testing.T) {
	t.Parallel()
	atStep := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
	drawn := func(t *testing.T, variant, group string) (*pgxpool.Pool, *Engine, record.Issue) {
		t.Helper()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		drawnInto(t, pool, root.Key, "planning", variant, group)
		return pool, engine, root
	}
	assertNode := func(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
		t.Helper()
		node := planNode(issueOf(t, pool, engine, key), walkOf(t, pool, engine, key))
		if node.Source != record.PlanSourceDefault || node.PlanDocument != nil || len(node.Tasks) != 1 || node.Tasks[0].ID != plan.DefaultTask || !reflect.DeepEqual(node.Tasks[0].Steps, []string{"implementer:owner"}) {
			t.Fatalf("owner-alone plan node = %+v", node)
		}
	}
	t.Run("the first step runs the owner's one step", func(t *testing.T) {
		t.Parallel()
		pool, engine, root := drawn(t, "c", "owner-alone")
		firstStep(t, pool, engine, root.Key)
		assertOwnerAlonePlan(t, planStandingOf(t, pool, engine, root.Key, root.Generation).plan, root.Key, root.Generation)
		want := walkStanding{phase.Implementing, atStep, record.TaskRunning, []string{"0 default"}, ownerAloneStoredSteps}
		if got := walkStandingOf(t, pool, engine, root.Key, root.Generation); !reflect.DeepEqual(got, want) {
			t.Fatalf("standing = %+v, want %+v", got, want)
		}
		if got := planRowsOf(t, pool, root.Key); got != [3]int{1, 1, 1} {
			t.Fatalf("plan rows = %v", got)
		}
		assertNode(t, pool, engine, root.Key)
	})
	t.Run("the owner's plan is not taken", func(t *testing.T) {
		t.Parallel()
		pool, engine, root := drawn(t, "c", "owner-alone")
		key, gen := root.Key, root.Generation
		id, given := planID(key, gen, 1), ownersPlan(t, key, gen, 1, givenTask(t, "Build the widget.", "implementer", "reviewer"))
		refused := planNotTakenIn(inPlanningC(key))
		before := planStandingOf(t, pool, engine, key, gen)
		assertPlanRefusal(t, pool, engine, key, gen, id, applyFacts(t, pool, engine)(id, given), refused, before)
		assertPlanRefusal(t, pool, engine, key, gen, id, applyFacts(t, pool, engine)(id, given), refused, before)
		if got := planRowsOf(t, pool, key); got != [3]int{} {
			t.Fatalf("refused plan wrote rows %v", got)
		}
		firstStep(t, pool, engine, key)
		inForce := planStandingOf(t, pool, engine, key, gen)
		assertPlanRefusal(t, pool, engine, key, gen, id, applyFacts(t, pool, engine)(id, given), refused, inForce)
	})
	t.Run("only the running default task's text changes", func(t *testing.T) {
		t.Parallel()
		const now = "Start with the changelog entry."
		pool, engine, root := drawn(t, "c", "owner-alone")
		key, gen := root.Key, root.Generation
		firstStep(t, pool, engine, key)
		mustTake(t, "retext default", applyFacts(t, pool, engine)(planID(key, gen, 1), ownersPlan(t, key, gen, 1, defaultBlock(t, now))))
		after := planStandingOf(t, pool, engine, key, gen)
		if v := after.plan.Version; v.Source != record.PlanSourceDefault || v.Version != 1 || v.ArtifactID != planArtifact {
			t.Fatalf("retext version = %+v", v)
		}
		if text := after.task(t).BlockText; text != now {
			t.Fatalf("retext = %q", text)
		}
		want := walkStanding{phase.Implementing, atStep, record.TaskRunning, []string{"0 default", "1 default"}, ownerAloneStoredSteps}
		if got := walkStandingOf(t, pool, engine, key, gen); !reflect.DeepEqual(got, want) {
			t.Fatalf("retext standing = %+v, want %+v", got, want)
		}
		assertNode(t, pool, engine, key)
	})
	t.Run("the owner's stop is refused and changes nothing", func(t *testing.T) {
		t.Parallel()
		pool, engine, root := drawn(t, "c", "owner-alone")
		firstStep(t, pool, engine, root.Key)
		before := planStandingOf(t, pool, engine, root.Key, root.Generation)
		result := applyFacts(t, pool, engine)("stop", ownersStop(t, root, plan.DefaultTask))
		if want := stopNotTakenIn(inPlanningC(root.Key)); !reflect.DeepEqual(result.Refusal, want) {
			t.Fatalf("stop refusal = %+v, want %+v", result.Refusal, want)
		}
		if after := planStandingOf(t, pool, engine, root.Key, root.Generation); !reflect.DeepEqual(after, before) {
			t.Fatalf("stop changed standing from %+v to %+v", before, after)
		}
	})
	t.Run("a plan given before the draw is passed over and told", func(t *testing.T) {
		t.Parallel()
		const child = "LEGION-209"
		pool := migratedPool(t)
		engine := returnEngine()
		recordedAt(t, pool, "LEGION-208", "LEGION-208")
		mustTake(t, "generation zero plan", applyFacts(t, pool, engine)(planID(child, 0, 1), ownersPlan(t, child, 0, 1, givenTask(t, "Build the widget.", "implementer", "reviewer"))))
		recordedAt(t, pool, child, "LEGION-208")
		drawnInto(t, pool, child, "planning", "c", "owner-alone")
		firstStep(t, pool, engine, child)
		assertOwnerAlonePlan(t, planStandingOf(t, pool, engine, child, 1).plan, child, 1)
		if got := planRowsOf(t, pool, child); got != [3]int{1, 1, 1} {
			t.Fatalf("plan rows = %v, want group's rows alone", got)
		}
		want := []record.Notice{{Kind: "plan-not-taken", Role: claim.RoleArchitect, Reason: "The first step of " + child + " took no plan: version 1 of document " + planArtifact + ", given by " + treeRoleToken(t, "LEGION-208", claim.RoleArchitect) + ". " + inPlanningC(child)}}
		if got := noticesOf(t, pool, child, "plan-not-taken"); !reflect.DeepEqual(got, want) {
			t.Fatalf("plan-not-taken notices = %+v, want %+v", got, want)
		}
	})
	t.Run("the owner does the step and rated retro beside the merge", func(t *testing.T) {
		t.Parallel()
		pool, engine, root := drawn(t, "c", "owner-alone")
		key := root.Key
		owner, _ := record.OwnerClaim(root)
		firstStep(t, pool, engine, key)
		assertNoClaimStarts(t, pool, key)
		run := featureRun(t, pool, engine, key, plan.DefaultTask, 1)
		if run.Claim != owner || run.Role != claim.RoleArchitect || run.Entry.Entry == 0 || run.Kept.Role != string(claim.RoleImplementer) {
			t.Fatalf("owner implementation run = %+v", run)
		}
		told := ownerSteps(t, pool, key)
		if len(told) != 1 || told[0].Role != claim.RoleImplementer || told[0].Phase != phase.Implementing || told[0].OwnerStep == nil || *told[0].OwnerStep != run.Ref.Notice() {
			t.Fatalf("implementation notice = %+v", told)
		}
		if starts := stepStartsAt(t, pool, key, record.PlaceStep, 1); len(starts) != 1 || starts[0].Agent != string(owner) {
			t.Fatalf("implementation records = %+v", starts)
		}
		mustTake(t, "owner implementation", featureReport(t, pool, engine, "owner-step", key, plan.DefaultTask, claim.RoleImplementer, 1, "", stepHead))
		assertWalksAt(t, pool, engine, key, phase.Merging, record.TaskPlace{Kind: record.PlaceMerge})
		retro := featureRun(t, pool, engine, key, plan.DefaultTask, 0)
		if retro.Claim != owner || retro.Ref.Generation() != root.Generation {
			t.Fatalf("retro run = %+v", retro)
		}
		told = ownerSteps(t, pool, key)
		if len(told) != 2 || told[1].Phase != phase.Retro || told[1].OwnerStep == nil || *told[1].OwnerStep != retro.Ref.Notice() {
			t.Fatalf("retro notice = %+v", told)
		}
		if starts := roleStartsOf(t, pool, key, claim.RoleImplementer); len(starts) != 0 {
			t.Fatalf("owner retro queued implementer starts: %+v", starts)
		}
		if starts := stepStartsAt(t, pool, key, record.PlaceRetro, 0); len(starts) != 1 || starts[0].Agent != string(owner) {
			t.Fatalf("retro start records = %+v", starts)
		}
		rating := record.PlanRating{Rating: 4, Reason: "One step left the review to the owner alone."}
		mustTake(t, "owner retro", applyFacts(t, pool, engine)("retro", intake.RetroReport{Issue: key, Claim: owner, Generation: root.Generation, OwnerRun: retro.Ref, PlanRating: rating}))
		ends, rated := retroEndsAndRatings(t, pool, key)
		if len(ends) != 1 || len(rated) != 1 || rated[0].ID != ends[0].ID || rated[0].Agent != string(owner) || !reflect.DeepEqual(rated[0].PlanRating, &rating) {
			t.Fatalf("retro ends %+v, ratings %+v", ends, rated)
		}
		assertWalksAt(t, pool, engine, key, phase.Merging, record.TaskPlace{Kind: record.PlaceMerge})
	})
	t.Run("the implementation App covers the step and retro, with exact restorations", func(t *testing.T) {
		t.Parallel()
		pool, engine, root := drawn(t, "c", "owner-alone")
		owner, _ := record.OwnerClaim(root)
		writtenBack := func(want int) {
			t.Helper()
			rows := superviseRowsOf(t, pool, root.Key, "slot_credential")
			if len(rows) != want {
				t.Fatalf("slot write-backs = %+v, want %d", rows, want)
			}
			for _, row := range rows {
				if row.Role != claim.RoleArchitect || row.Claim != "" && row.Claim != owner {
					t.Fatalf("write-back names another owner: %+v", row)
				}
			}
		}
		actsAsImplementer := func(position int) {
			t.Helper()
			run := featureRun(t, pool, engine, root.Key, plan.DefaultTask, position)
			if run.Mark != record.RunOpen || run.Claim != owner || run.Kept.Role != string(claim.RoleImplementer) {
				t.Fatalf("owner's stored act = %+v", run)
			}
			var acting claim.Role
			var acts bool
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				issue, err := engine.store.Issue(ctx, tx, root.Key)
				if err != nil {
					return err
				}
				stored, err := engine.store.Plan(ctx, tx, root.Key, run.Ref.Generation())
				if err != nil {
					return err
				}
				retro, err := engine.store.OpenRetroOfIssue(ctx, tx, root.Key)
				if err != nil {
					return err
				}
				acting, acts = record.OwnerActOfRun(*issue, owner, run, stored, retro)
				return nil
			})
			app, err := appauth.AppRoleFor(acting, nil, appauth.Planned{})
			if !acts || acting != claim.RoleImplementer || err != nil || app != appauth.Implement {
				t.Fatalf("production selector acts %t as %s with App %s, %v, want implementer and implement App for %+v", acts, acting, app, err, run.Ref)
			}
		}
		firstStep(t, pool, engine, root.Key)
		actsAsImplementer(1)
		writtenBack(0)
		mustTake(t, "owner implementation", featureReport(t, pool, engine, "owner-step", root.Key, plan.DefaultTask, claim.RoleImplementer, 1, "", stepHead))
		actsAsImplementer(0)
		writtenBack(1)
		retro := featureRun(t, pool, engine, root.Key, plan.DefaultTask, 0)
		mustTake(t, "owner retro", applyFacts(t, pool, engine)("retro", intake.RetroReport{Issue: root.Key, Claim: owner, Generation: root.Generation, OwnerRun: retro.Ref, PlanRating: record.PlanRating{Rating: 4, Reason: "One step fits the work."}}))
		applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
			runs, err := engine.store.OpenRuns(ctx, tx, []string{root.Key})
			for _, run := range runs {
				if run.Claim == owner {
					t.Fatalf("ended retro still owns open work: %+v", run)
				}
			}
			return err
		})
		writtenBack(2)
		rows := superviseRowsOf(t, pool, root.Key, "slot_credential")
		app, err := appauth.AppRoleFor(rows[len(rows)-1].Role, nil, appauth.Planned{})
		if err != nil || app != appauth.Review {
			t.Fatalf("restored App = %s, %v", app, err)
		}
	})
	t.Run("arm b keeps the project's default steps", func(t *testing.T) {
		t.Parallel()
		pool, engine, root := drawnAndPlanning(t)
		want := walkStanding{phase.Planning, atStep, record.TaskRunning, []string{"0 default"}, todaysStoredSteps}
		if got := walkStandingOf(t, pool, engine, root.Key, root.Generation); !reflect.DeepEqual(got, want) {
			t.Fatalf("control standing = %+v, want %+v", got, want)
		}
	})
}
