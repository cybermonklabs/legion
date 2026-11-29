package workflow

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// drawnInto records key as drawn into variant of experiment, an experiment of unit issue whose
// arm says how its issues are done (plan), as the draw at the issue's first record writes it
// (experiment.DrawAndRecord).
func drawnInto(t *testing.T, pool *pgxpool.Pool, key, experiment, variant, plan string) {
	t.Helper()
	at := time.Date(2026, 11, 17, 19, 7, 25, 0, time.UTC)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		_, err := record.NewStore().PutAssignments(t.Context(), tx, key, []record.Assignment{
			{Experiment: experiment, Unit: "issue", Variant: variant, Mode: "random", DrawnAt: &at, Plan: plan}})
		return err
	})
}

// inPlanningB is how a notice names the group of key in the variant b of the experiment planning,
// whose issues run the project's default steps.
func inPlanningB(key string) string {
	return key + " is in the variant b of the experiment planning, whose issues run the project's default steps."
}

// inPlanningC is how a notice names the group of key in the variant c of the experiment planning,
// whose owner does the whole issue itself in one step.
func inPlanningC(key string) string {
	return key + " is in the variant c of the experiment planning, whose owner does the whole issue itself in one step."
}

// The first step of an issue whose group runs the project's default steps takes the default steps
// and no plan of its owner: a plan given at generation 0, before the daemon recorded the child and
// drew it, is deleted rather than carried, and the child's architect is told in one plan-not-taken
// notice that names the plan and the group. The same child drawn into the arm whose owner gives
// the plan carries that plan and is told nothing. A child of the group whose owner gave no plan
// runs the default steps and is told nothing either.
func TestAPlanGivenBeforeTheDrawIsPassedOver(t *testing.T) {
	t.Parallel()
	const child = "LEGION-209"
	given := func(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
		t.Helper()
		recordedAt(t, pool, "LEGION-208", "LEGION-208")
		mustTake(t, "version 1 at generation 0", applyFacts(t, pool, engine)(planID(child, 0, 1),
			ownersPlan(t, child, 0, 1, givenTask(t, "Build the widget.", "implementer", "reviewer"))))
		recordedAt(t, pool, child, "LEGION-208")
	}

	t.Run("drawn into the default steps, the plan is passed over and told", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		given(t, pool, engine)
		drawnInto(t, pool, child, "planning", "b", "default")

		firstStep(t, pool, engine, child)

		assertDefaultPlan(t, planStandingOf(t, pool, engine, child, 1).plan, child, 1, todaysStoredSteps)
		want := walkStanding{phase.Planning, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning, []string{"0 default"}, todaysStoredSteps}
		if got := walkStandingOf(t, pool, engine, child, 1); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s after its first step stands at %+v, want %+v", child, got, want)
		}
		if got := planRowsOf(t, pool, child); got != [3]int{1, 1, len(todaysDefaultSteps)} {
			t.Fatalf("the plan rows of %s = %v, want the default plan alone: the plan of generation 0 deleted", child, got)
		}
		told := []record.Notice{{Kind: "plan-not-taken", Role: claim.RoleArchitect, Reason: "The first step of " + child +
			" took no plan: version 1 of document " + planArtifact + ", given by " + treeRoleToken(t, "LEGION-208", claim.RoleArchitect) +
			". " + inPlanningB(child)}}
		if got := noticesOf(t, pool, child, "plan-not-taken"); !reflect.DeepEqual(got, told) {
			t.Fatalf("the plan-not-taken notices = %+v, want %+v", got, told)
		}
	})

	t.Run("the control: drawn into the owner's plan, the plan is carried and nothing is told", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		given(t, pool, engine)
		drawnInto(t, pool, child, "planning", "a", "owner")

		firstStep(t, pool, engine, child)

		want := walkStanding{phase.Implementing, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning, []string{"1 owner"},
			[]string{"implementer/implementation", "reviewer/review"}}
		if got := walkStandingOf(t, pool, engine, child, 1); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s after its first step stands at %+v, want %+v, the owner's plan carried", child, got, want)
		}
		if got := noticesOf(t, pool, child, "plan-not-taken"); len(got) != 0 {
			t.Fatalf("the plan-not-taken notices = %+v, want none", got)
		}
	})

	t.Run("drawn into the default steps with no plan given, nothing is told", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		recordedAt(t, pool, "LEGION-208", "LEGION-208")
		recordedAt(t, pool, child, "LEGION-208")
		drawnInto(t, pool, child, "planning", "b", "default")

		firstStep(t, pool, engine, child)

		assertDefaultPlan(t, planStandingOf(t, pool, engine, child, 1).plan, child, 1, todaysStoredSteps)
		if got := noticesOf(t, pool, child, "plan-not-taken"); len(got) != 0 {
			t.Fatalf("the plan-not-taken notices = %+v, want none: the store held no plan of its owner", got)
		}
	})
}

// An issue whose owner changed keeps the group of its first draw. Where its group runs the
// project's default steps, the plan an earlier owner gave is told in the one notice of the group,
// which names the group and never tells the owner to give the plan again with register_plan: that
// call is answered PLAN_NOT_TAKEN for this issue. Here the architect of LEGION-208 gave the plan of
// LEGION-209 at generation 0, and LEGION-209 was then recorded as a root of its own, whose owner
// is its own architect. The fault caught is the notice of an earlier owner's plan alone
// (tellPassedOver) written for an issue of the group, which offers register_plan.
func TestAnEarlierOwnersPlanIsToldWithTheGroup(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-209"
	pool := migratedPool(t)
	engine := returnEngine()
	mustTake(t, "the earlier owner's version 1 at generation 0", applyFacts(t, pool, engine)(planID(issue, 0, 1),
		ownersPlan(t, issue, 0, 1, givenTask(t, "Build the widget.", "implementer", "reviewer"))))
	recordedAt(t, pool, issue, issue)
	drawnInto(t, pool, issue, "planning", "b", "default")

	firstStep(t, pool, engine, issue)

	assertDefaultPlan(t, planStandingOf(t, pool, engine, issue, 1).plan, issue, 1, todaysStoredSteps)
	told := noticesOf(t, pool, issue, "plan-not-taken")
	want := []record.Notice{{Kind: "plan-not-taken", Role: claim.RoleArchitect, Reason: "The first step of " + issue +
		" took no plan: version 1 of document " + planArtifact + ", given by " + treeRoleToken(t, "LEGION-208", claim.RoleArchitect) +
		". " + inPlanningB(issue)}}
	if !reflect.DeepEqual(told, want) {
		t.Fatalf("the plan-not-taken notices = %+v, want %+v", told, want)
	}
}

// The first step of an issue whose group runs the project's default steps reads the plan of the
// run's own generation and passes it over only where its owner gave it. An owner's plan stored at
// that generation is one a release that reads no group took, during the roll back the migration
// of the column `plan` describes: this release answers PLAN_NOT_TAKEN to the same registration, so
// the test gives the plan before it writes the group's row. That plan is deleted, the run takes the
// default steps, and the one notice of the group names it. The control is a plan of that
// generation that no owner gave, the default a hand-over carried: it stands as it was, and nothing
// is told.
func TestTheGroupDefaultPassesOverOnlyAnOwnersPlanOfTheRunsGeneration(t *testing.T) {
	t.Parallel()
	t.Run("an owner's plan of the run's generation is passed over and told", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		mustTake(t, "version 1 at the run's generation", applyFacts(t, pool, engine)(planID(root.Key, root.Generation, 1),
			ownersPlan(t, root.Key, root.Generation, 1, givenTask(t, "Build the widget.", "implementer", "reviewer"))))
		drawnInto(t, pool, root.Key, "planning", "b", "default")

		firstStep(t, pool, engine, root.Key)

		assertDefaultPlan(t, planStandingOf(t, pool, engine, root.Key, root.Generation).plan, root.Key, root.Generation, todaysStoredSteps)
		if got := planRowsOf(t, pool, root.Key); got != [3]int{1, 1, len(todaysDefaultSteps)} {
			t.Fatalf("the plan rows of %s = %v, want the default plan alone: the owner's plan deleted", root.Key, got)
		}
		want := []record.Notice{{Kind: "plan-not-taken", Role: claim.RoleArchitect, Reason: "The first step of " + root.Key +
			" took no plan: version 1 of document " + planArtifact + ", given by " + treeRoleToken(t, "LEGION-208", claim.RoleArchitect) +
			". " + inPlanningB(root.Key)}}
		if got := noticesOf(t, pool, root.Key, "plan-not-taken"); !reflect.DeepEqual(got, want) {
			t.Fatalf("the plan-not-taken notices = %+v, want %+v", got, want)
		}
	})

	t.Run("the control: a carried default of the run's generation stands and is not told", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedDefaultPlan(t, pool, root.Key, root.Generation)
		drawnInto(t, pool, root.Key, "planning", "b", "default")
		before := planStandingOf(t, pool, engine, root.Key, root.Generation).plan.Version

		firstStep(t, pool, engine, root.Key)

		if after := planStandingOf(t, pool, engine, root.Key, root.Generation).plan.Version; !reflect.DeepEqual(after, before) {
			t.Fatalf("the version in force of %s after its first step = %+v, want the carried default %+v as it stood", root.Key, after, before)
		}
		if got := noticesOf(t, pool, root.Key, "plan-not-taken"); len(got) != 0 {
			t.Fatalf("the plan-not-taken notices = %+v, want none: no owner gave the carried default", got)
		}
	})
}

// After a way back that ran two or more generations, an issue holds a copy of its owner's plan at
// each of them: each new run carried the plan from its start (record.Store's CarryPlan), the time
// it was given with it. The first step of an issue whose group runs the project's default steps
// passes over every copy and names the version once in its one notice, so the next run's first
// step finds no plan of the owner and tells nothing. The fault caught is a pass-over of the newest
// copy alone: the next run's first step then finds the copy left and tells the same version again.
func TestTheGroupDefaultPassesOverEveryCopyOfItsOwnersPlanOnce(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedOwnersPlan(t, pool, root.Key, 1)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		if err := record.NewStore().CarryPlan(t.Context(), tx, root.Key, 1, 2, false); err != nil {
			return err
		}
		return record.NewStore().CarryPlan(t.Context(), tx, root.Key, 2, 3, false)
	})
	execSQL(t, pool, `update issues set generation = 4 where key = $1`, root.Key)
	drawnInto(t, pool, root.Key, "planning", "b", "default")

	firstStep(t, pool, engine, root.Key)
	execSQL(t, pool, `update issues set generation = generation + 1, phase = 'admitted' where key = $1`, root.Key)
	firstStep(t, pool, engine, root.Key)

	want := []record.Notice{{Kind: "plan-not-taken", Role: claim.RoleArchitect, Reason: "The first step of " + root.Key +
		" took no plan: version 2 of document plan-artifact, given by " + treeRoleToken(t, root.Key, claim.RoleArchitect) +
		". " + inPlanningB(root.Key)}}
	if got := noticesOf(t, pool, root.Key, "plan-not-taken"); !reflect.DeepEqual(got, want) {
		t.Fatalf("the plan-not-taken notices of two runs = %+v, want the one notice of the first run, naming the version once", got)
	}
	if got := planRowsOf(t, pool, root.Key); got != [3]int{2, 2, 2 * len(todaysDefaultSteps)} {
		t.Fatalf("the plan rows of %s = %v, want the default plans of the two runs alone: every copy of the owner's plan deleted", root.Key, got)
	}
}

// planNotTakenOfB is the answer to a plan given for key, in the variant b of planning.
func planNotTakenOfB(key string) *intake.Refusal {
	return planNotTakenIn(inPlanningB(key))
}

// planNotTakenIn is the answer to a plan given for an issue of a group that takes no plan from its
// owner, which group names (inPlanningB, inPlanningC).
func planNotTakenIn(group string) *intake.Refusal {
	return &intake.Refusal{Status: 409, Code: "PLAN_NOT_TAKEN", Message: group +
		" Legion takes no plan from its owner for this issue, only a version that changes nothing but the text of its running task default. " +
		"This plan changed nothing."}
}

// drawnForMemory records key's tree as drawn into the arm memory of the `memory` experiment,
// which names no plan: a group of no experiment that sets how an issue is done.
func drawnForMemory(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	at := time.Date(2026, 11, 17, 19, 7, 25, 0, time.UTC)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		_, err := record.NewStore().PutAssignments(t.Context(), tx, key, []record.Assignment{
			{Experiment: "memory", Unit: "tree", Variant: "memory", Mode: "random", DrawnAt: &at}})
		return err
	})
}

// An issue whose group runs the project's default steps takes the project's default steps at its
// first step, from planning, under a plan whose source is the default. The control is the same
// issue drawn into the arm whose owner gives the plan, with its owner's plan stored: the plan is
// taken and its first step is the implementer's.
func TestTheGroupDefaultRunsTheDefaultSteps(t *testing.T) {
	t.Parallel()
	given := func(t *testing.T, key string, generation uint64) (string, intake.PlanGiven) {
		return planID(key, generation, 1), ownersPlan(t, key, generation, 1, givenTask(t, "Build the widget.", "implementer", "reviewer"))
	}

	t.Run("the group default runs the default steps", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		drawnInto(t, pool, root.Key, "planning", "b", "default")

		firstStep(t, pool, engine, root.Key)

		assertDefaultPlan(t, planStandingOf(t, pool, engine, root.Key, root.Generation).plan, root.Key, root.Generation, todaysStoredSteps)
		want := walkStanding{phase.Planning, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning, []string{"0 default"}, todaysStoredSteps}
		if got := walkStandingOf(t, pool, engine, root.Key, root.Generation); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s after its first step stands at %+v, want %+v", root.Key, got, want)
		}
	})

	t.Run("the control: the group owner takes the plan and starts implementing", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		drawnInto(t, pool, root.Key, "planning", "a", "owner")
		id, plan := given(t, root.Key, root.Generation)

		mustTake(t, "version 1", applyFacts(t, pool, engine)(id, plan))
		firstStep(t, pool, engine, root.Key)

		assertWalksAt(t, pool, engine, root.Key, phase.Implementing, record.TaskPlace{Kind: record.PlaceStep, Position: 1})
		if got := planStandingOf(t, pool, engine, root.Key, root.Generation).versions; !reflect.DeepEqual(got, []string{"1 owner"}) {
			t.Fatalf("the versions of %s = %v, want the owner's alone", root.Key, got)
		}
	})
}

// An issue whose group runs the project's default steps takes no plan from its owner before its
// first step: register_plan is answered 409 PLAN_NOT_TAKEN with the group's clause, the
// registration stays unspent, and nothing is recorded. The control is the same issue drawn into the
// arm whose owner gives the plan: the plan is taken.
func TestTheGroupDefaultTakesNoPlan(t *testing.T) {
	t.Parallel()
	t.Run("the group default takes no plan", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		drawnInto(t, pool, root.Key, "planning", "b", "default")
		before := planStandingOf(t, pool, engine, root.Key, root.Generation)
		id := planID(root.Key, root.Generation, 1)
		given := ownersPlan(t, root.Key, root.Generation, 1, givenTask(t, "Build the widget.", "implementer", "reviewer"))

		assertPlanRefusal(t, pool, engine, root.Key, root.Generation, id, applyFacts(t, pool, engine)(id, given), planNotTakenOfB(root.Key), before)
		if got := planRowsOf(t, pool, root.Key); got != [3]int{} {
			t.Fatalf("the plan rows of %s = %v, want none: Legion records nothing when it takes no plan", root.Key, got)
		}
	})

	t.Run("the control: the group owner takes the plan", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		drawnInto(t, pool, root.Key, "planning", "a", "owner")
		mustTake(t, "version 1", applyFacts(t, pool, engine)(planID(root.Key, root.Generation, 1),
			ownersPlan(t, root.Key, root.Generation, 1, givenTask(t, "Build the widget.", "implementer", "reviewer"))))
		if got := planStandingOf(t, pool, engine, root.Key, root.Generation).versions; !reflect.DeepEqual(got, []string{"1 owner"}) {
			t.Fatalf("the versions of %s = %v, want the owner's alone", root.Key, got)
		}
	})
}

// A plan given at generation 0 is the route's registration for an issue it found unrecorded. Given
// for an issue the daemon recorded since, in the group that runs the project's default steps, it
// is answered by what the issue's run holds. Where the run holds no plan but one no giver of which
// owns the issue now (an earlier owner's, record.GivenByEarlierOwners), the issue's first step
// would pass that plan over and take the plan of generation 0, so the plan given is of the run, and
// answered PLAN_NOT_TAKEN. Where the run holds a plan one of whose givers owns the issue, the run
// went on without the plan of generation 0, which is answered PLAN_STALE_GENERATION. Where the run
// holds no plan, the plan given would wait at generation 0 for a first step that passes it over,
// and is answered PLAN_NOT_TAKEN. So is the same version given again where it waits at generation
// 0 already, given there by the architect of LEGION-209, a child of the tree and so an owner of
// the issue (record.ArchitectOfTree): it is the owner's version, not one the group stores as its
// own (record.PlanSourceDefault). None stores or changes anything, at the run's generation or at
// generation 0. The plans are written as the store keeps them: the run's given by the architect of
// LEGION-300's tree, which owns nothing of LEGION-208, or by LEGION-208's own architect.
//
// The faults it catches: a run holding an earlier owner's plan read as having taken it (its
// control: waitsAtZero keeping every plan of the run, whoever gave it, under which the first row
// answers PLAN_STALE_GENERATION), a run holding its owner's plan read as still waiting (its
// control: waitsAtZero reading no row of the run, under which the second row answers
// PLAN_NOT_TAKEN), and an owner's version given again taken as the group's own (its control:
// versionRefusal taking every version in force given again, under which the fourth row is
// answered taken and adds LEGION-208's architect to the givers of the version at generation 0).
func TestAPlanGivenAtGenerationZeroForAnIssueOfTheGroupDefaultIsJudgedByItsRunsPlan(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		giver   string
		waiting string
		want    func(root record.Issue) *intake.Refusal
	}{
		{"the run holds an earlier owner's plan", "LEGION-300", "",
			func(root record.Issue) *intake.Refusal { return planNotTakenOfB(root.Key) }},
		{"the run holds its owner's plan", "LEGION-208", "",
			func(root record.Issue) *intake.Refusal {
				return intake.PlanStaleGeneration(root.Key, 0, root.Generation)
			}},
		{"the run holds no plan", "", "",
			func(root record.Issue) *intake.Refusal { return planNotTakenOfB(root.Key) }},
		{"the same version waits at generation 0", "", "LEGION-209",
			func(root record.Issue) *intake.Refusal { return planNotTakenOfB(root.Key) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Admitted)
			drawnInto(t, pool, root.Key, "planning", "b", "default")
			seedVersion := func(generation uint64, giver string) {
				seedRecord(t, pool, func(tx pgx.Tx) error {
					return record.NewStore().PutPlan(t.Context(), tx, record.PlanVersion{Issue: root.Key, Generation: generation, Version: 1,
						ArtifactID: planArtifact, Source: record.PlanSourceOwner, GivenBy: claim.Token(treeRoleToken(t, giver, claim.RoleArchitect)),
						GivenAt: time.Date(2026, 11, 17, 19, 7, 25, 0, time.UTC)},
						[]record.PlanTask{{Issue: root.Key, Generation: generation, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: record.TaskWaiting}}, nil)
				})
			}
			if tc.giver != "" {
				seedVersion(root.Generation, tc.giver)
			}
			if tc.waiting != "" {
				recordedAt(t, pool, tc.waiting, root.Key)
				seedVersion(0, tc.waiting)
			}
			before := planStandingOf(t, pool, engine, root.Key, root.Generation)
			atZero := planStandingOf(t, pool, engine, root.Key, 0)
			id := planID(root.Key, 0, 1)
			given := ownersPlan(t, root.Key, 0, 1, givenTask(t, "Build the widget.", "implementer", "reviewer"))

			result := applyFacts(t, pool, engine)(id, given)
			if after := planStandingOf(t, pool, engine, root.Key, 0); !reflect.DeepEqual(after, atZero) {
				t.Errorf("the plan given changed %s at generation 0:\n before %v %+v\n after  %v %+v", root.Key, atZero.versions, atZero.plan, after.versions, after.plan)
			}
			assertPlanRefusal(t, pool, engine, root.Key, root.Generation, id, result, tc.want(root), before)
		})
	}
}

// An issue of no group runs as it did before any experiment set how an issue is done: an issue
// the daemon recorded before any experiment set how an issue is done holds no row, and one whose
// rows name no plan — the `memory` experiment's alone here — is of no group either. Each takes the
// plan its owner gives, a plan an earlier owner gave is told as it always was (tellPassedOver), and
// its owner stops a task of it.
func TestAnIssueWithNoGroupRunsAsBuilt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		drawn func(t *testing.T, pool *pgxpool.Pool, key string)
	}{
		{"no row", func(*testing.T, *pgxpool.Pool, string) {}},
		{"a row of memory alone", drawnForMemory},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The earlier owner's plan is the plan of LEGION-208's architect, given while the child
			// stood in that tree; the child is then recorded as a root of its own, whose architect
			// gives its plan at generation 0 (first_step_test.go's earlier owner, as built).
			const child = "LEGION-209"
			pool := migratedPool(t)
			engine := returnEngine()
			owner := claim.Token(treeRoleToken(t, child, claim.RoleArchitect))
			recordedAt(t, pool, child, "LEGION-208")
			mustTake(t, "the earlier owner's version 1", applyFacts(t, pool, engine)(planID(child, 1, 1),
				ownersPlan(t, child, 1, 1, givenTask(t, "Build the widget.", "implementer", "tester"))))
			recordedAt(t, pool, child, child)
			tc.drawn(t, pool, child)
			given := ownersPlan(t, child, 0, 2, givenTask(t, "Build the widget.", "implementer", "reviewer"))
			given.GivenBy = owner
			mustTake(t, "the owner's version 2 at generation 0", applyFacts(t, pool, engine)(planID(child, 0, 2), given))
			firstStep(t, pool, engine, child)

			assertWalksAt(t, pool, engine, child, phase.Implementing, record.TaskPlace{Kind: record.PlaceStep, Position: 1})
			told := noticesOf(t, pool, child, "plan-not-taken")
			if len(told) != 1 || !strings.Contains(told[0].Reason, "took no plan of an earlier owner") ||
				!strings.Contains(told[0].Reason, "give it again with register_plan as your own.") {
				t.Fatalf("the plan-not-taken notices = %+v, want the one notice of an earlier owner's plan, as built", told)
			}
			stop := intake.TaskStopped{Issue: child, Task: "a", By: owner, Generation: 1}
			if result := applyFacts(t, pool, engine)("stop", stop); result.Refusal != nil {
				t.Fatalf("the owner's stop of a = %+v, want it taken", result.Refusal)
			}
			if got := walkStandingOf(t, pool, engine, child, 1).state; got != record.TaskStopped {
				t.Fatalf("task a after its owner's stop is %s, want stopped", got)
			}
		})
	}
}

// Legion takes no stop of its tasks from the owner of an issue whose group runs the project's
// default steps: its stop_task is answered 409 PLAN_NOT_TAKEN with the sentence that names the
// group and that reason, and the task goes on running. The control is the
// same issue drawn into the arm whose owner gives the plan, whose owner gave none: it runs the
// default task, which its owner did not write, and its owner's stop of that task is taken.
func TestTheGroupDefaultStopsNoTask(t *testing.T) {
	t.Parallel()
	t.Run("the group default refuses the stop, and the task runs on", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		drawnInto(t, pool, root.Key, "planning", "b", "default")
		firstStep(t, pool, engine, root.Key)

		result := applyFacts(t, pool, engine)("stop", ownersStop(t, root, plan.DefaultTask))
		want := stopNotTakenIn(inPlanningB(root.Key))
		if !reflect.DeepEqual(result.Refusal, want) {
			t.Fatalf("the owner's stop of default = %+v, want the refusal %+v", result.Refusal, want)
		}
		if got := walkStandingOf(t, pool, engine, root.Key, root.Generation); got.state != record.TaskRunning || got.phase != phase.Planning {
			t.Fatalf("%s after the refused stop stands at %+v, want default running at planning", root.Key, got)
		}
	})

	t.Run("the control: the group owner stops its task", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		drawnInto(t, pool, root.Key, "planning", "a", "owner")
		firstStep(t, pool, engine, root.Key)

		if result := applyFacts(t, pool, engine)("stop", ownersStop(t, root, plan.DefaultTask)); result.Refusal != nil {
			t.Fatalf("the owner's stop of default = %+v, want it taken", result.Refusal)
		}
		if got := walkStandingOf(t, pool, engine, root.Key, root.Generation).state; got != record.TaskStopped {
			t.Fatalf("default after its owner's stop is %s, want stopped", got)
		}
	})
}

// stopNotTakenIn is the answer to the owner's stop of a task of an issue of a group that takes no
// plan from its owner, which group names (inPlanningB, inPlanningC).
func stopNotTakenIn(group string) *intake.Refusal {
	return &intake.Refusal{Status: 409, Code: "PLAN_NOT_TAKEN", Message: group + " Legion takes no stop of its tasks from its owner. This stop changed nothing."}
}

// ownerAloneStoredSteps is the one step of an issue whose group is owner-alone
// (plan.OwnerAloneSteps), as the walk stores it.
var ownerAloneStoredSteps = []string{"implementer:owner/implementation"}

// assertOwnerAlonePlan fails unless key's run at generation holds the plan of the group owner-alone
// alone (assertChosenPlan): one task, default, whose block text says that its owner does the whole
// issue, run by default on the one step implementer:owner.
func assertOwnerAlonePlan(t *testing.T, stored *record.StoredPlan, key string, generation uint64) {
	t.Helper()
	assertChosenPlan(t, stored, key, generation, "The owner does the whole issue itself, in one step.", ownerAloneStoredSteps)
}

// ownersRetro is the owner's report of the retro of key's task, as the route complete_step applies
// it (intake.HandoffComplete): step 0, of the role implementer, whose step's agent runs the retro,
// under claimed, at entry, the entry the retro's start raised on the implementer's row, with the
// owner's rating of the plan. A retro ends with no handoff record. The fact names no task, as
// ownersReport's names none: the route holds the report to the task it names, and the engine to
// the place.
func ownersRetro(key string, claimed claim.Token, entry int64, rating record.PlanRating) intake.HandoffComplete {
	return intake.HandoffComplete{Issue: key, Role: claim.RoleImplementer, Claim: claimed, Generation: 1, Entry: entry, Step: 0,
		Summary: "retro done", Commit: stepHead, PlanRating: &rating}
}

// An issue whose group is owner-alone runs one step, its owner's. Its first step writes version 0
// of the source default, with no document, whose one task default says that the owner does the
// whole issue itself, in one step, and runs on the one step implementer:owner: the issue stands
// implementing at step 1, and its plan node names that step. Its owner's plan is answered 409
// PLAN_NOT_TAKEN with the sentence of the group, given once or again, before the first step or
// after it, and changes nothing. The one version taken changes nothing but the text of the
// running task default: it keeps the source default and the one step, and the task runs on at
// step 1. A stop of the task is answered PLAN_NOT_TAKEN too, and the task runs on. A plan given
// before the daemon recorded the issue is passed over at its first step, and the one notice that
// tells it names the group. The control is the same issue drawn into the arm b, whose first step
// plans on the project's default steps.
//
// The owner does that step and the retro, and the merge follows. The first step tells the owner,
// the architect of the issue, one owner-step of step 1 of the task default, writes the owner's
// claim on the implementer's row at step 1, and starts no claim. The owner's report of step 1
// (complete_step) moves the task to its retro, which is told to the owner as one more owner-step,
// with the owner's claim on the implementer's row at the retro and no start of the implementer's
// claim. The owner's report of the retro, with its rating of the plan, is taken: the rating lands
// on the record of the retro's run under the owner's agent, and the issue stands merging. While the
// owner does that step and its retro its slot acts as the implementer, whose App is the implement
// App that holds the workflows permission, and not as the review App, and after the retro as the
// owner's own App, the review App, again.
//
// The faults it catches: a first step that runs the project's default steps for owner-alone
// (defaultRows), takesNoPlan true for default alone, under which the owner's plan and stop are
// taken, a refusal or a notice that names the sentence of the group default, the step or the retro
// given to an implementer's claim, and the owner's report of the retro refused.
func TestTheGroupOwnerAloneRunsOneStepOfItsOwner(t *testing.T) {
	t.Parallel()
	atStep := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
	// drawn is LEGION-208 at admitted, drawn into variant of planning, whose arm's plan is group.
	drawn := func(t *testing.T, variant, group string) (*pgxpool.Pool, *Engine, record.Issue) {
		t.Helper()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		drawnInto(t, pool, root.Key, "planning", variant, group)
		return pool, engine, root
	}
	// assertNode fails unless the plan node of key's run names the source default, no document, and
	// the one task default on the step implementer:owner.
	assertNode := func(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
		t.Helper()
		node := planNode(issueOf(t, pool, engine, key), walkOf(t, pool, engine, key))
		if node.Source != record.PlanSourceDefault || node.PlanDocument != nil || len(node.Tasks) != 1 ||
			node.Tasks[0].ID != plan.DefaultTask || !reflect.DeepEqual(node.Tasks[0].Steps, []string{"implementer:owner"}) {
			t.Fatalf("the plan node of %s = %+v, want the source default with no document and the task default on implementer:owner", key, node)
		}
	}

	t.Run("the first step runs the owner's one step", func(t *testing.T) {
		pool, engine, root := drawn(t, "c", "owner-alone")

		firstStep(t, pool, engine, root.Key)

		assertOwnerAlonePlan(t, planStandingOf(t, pool, engine, root.Key, root.Generation).plan, root.Key, root.Generation)
		want := walkStanding{phase.Implementing, atStep, record.TaskRunning, []string{"0 default"}, ownerAloneStoredSteps}
		if got := walkStandingOf(t, pool, engine, root.Key, root.Generation); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s after its first step stands at %+v, want %+v", root.Key, got, want)
		}
		if got := planRowsOf(t, pool, root.Key); got != [3]int{1, 1, 1} {
			t.Fatalf("the plan rows of %s = %v, want one version, one task and one step", root.Key, got)
		}
		assertNode(t, pool, engine, root.Key)
	})

	t.Run("the owner's plan is not taken", func(t *testing.T) {
		pool, engine, root := drawn(t, "c", "owner-alone")
		key, gen := root.Key, root.Generation
		id, given := planID(key, gen, 1), ownersPlan(t, key, gen, 1, givenTask(t, "Build the widget.", "implementer", "reviewer"))
		refused := planNotTakenIn(inPlanningC(key))
		before := planStandingOf(t, pool, engine, key, gen)

		assertPlanRefusal(t, pool, engine, key, gen, id, applyFacts(t, pool, engine)(id, given), refused, before)
		assertPlanRefusal(t, pool, engine, key, gen, id, applyFacts(t, pool, engine)(id, given), refused, before)
		if got := planRowsOf(t, pool, key); got != [3]int{} {
			t.Fatalf("the plan rows of %s = %v, want none: Legion records nothing when it takes no plan", key, got)
		}

		firstStep(t, pool, engine, key)
		inForce := planStandingOf(t, pool, engine, key, gen)
		assertPlanRefusal(t, pool, engine, key, gen, id, applyFacts(t, pool, engine)(id, given), refused, inForce)
	})

	t.Run("a change of the text of default alone is taken", func(t *testing.T) {
		const now = "Start with the changelog entry."
		pool, engine, root := drawn(t, "c", "owner-alone")
		key, gen := root.Key, root.Generation
		firstStep(t, pool, engine, key)

		mustTake(t, "version 1, which changes only the text of default",
			applyFacts(t, pool, engine)(planID(key, gen, 1), ownersPlan(t, key, gen, 1, defaultBlock(t, now))))

		after := planStandingOf(t, pool, engine, key, gen)
		if v := after.plan.Version; v.Source != record.PlanSourceDefault || v.Version != 1 || v.ArtifactID != planArtifact {
			t.Fatalf("the version in force after version 1 = %+v, want version 1 of %s with the source default", v, planArtifact)
		}
		if text := after.task(t).BlockText; text != now {
			t.Fatalf("the text of default after version 1 = %q, want %q", text, now)
		}
		want := walkStanding{phase.Implementing, atStep, record.TaskRunning, []string{"0 default", "1 default"}, ownerAloneStoredSteps}
		if got := walkStandingOf(t, pool, engine, key, gen); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s after version 1 stands at %+v, want %+v: default running at step 1 on the owner's one step", key, got, want)
		}
		assertNode(t, pool, engine, key)
	})

	t.Run("the owner's stop is not taken, and the task runs on", func(t *testing.T) {
		pool, engine, root := drawn(t, "c", "owner-alone")
		firstStep(t, pool, engine, root.Key)

		result := applyFacts(t, pool, engine)("stop", ownersStop(t, root, plan.DefaultTask))
		want := stopNotTakenIn(inPlanningC(root.Key))
		if !reflect.DeepEqual(result.Refusal, want) {
			t.Fatalf("the owner's stop of default = %+v, want the refusal %+v", result.Refusal, want)
		}
		runs := walkStanding{phase.Implementing, atStep, record.TaskRunning, []string{"0 default"}, ownerAloneStoredSteps}
		if got := walkStandingOf(t, pool, engine, root.Key, root.Generation); !reflect.DeepEqual(got, runs) {
			t.Fatalf("%s after the refused stop stands at %+v, want %+v", root.Key, got, runs)
		}
	})

	t.Run("a plan given before the draw is passed over and told", func(t *testing.T) {
		const child = "LEGION-209"
		pool := migratedPool(t)
		engine := returnEngine()
		recordedAt(t, pool, "LEGION-208", "LEGION-208")
		mustTake(t, "version 1 at generation 0", applyFacts(t, pool, engine)(planID(child, 0, 1),
			ownersPlan(t, child, 0, 1, givenTask(t, "Build the widget.", "implementer", "reviewer"))))
		recordedAt(t, pool, child, "LEGION-208")
		drawnInto(t, pool, child, "planning", "c", "owner-alone")

		firstStep(t, pool, engine, child)

		assertOwnerAlonePlan(t, planStandingOf(t, pool, engine, child, 1).plan, child, 1)
		if got := planRowsOf(t, pool, child); got != [3]int{1, 1, 1} {
			t.Fatalf("the plan rows of %s = %v, want the group's alone: the plan of generation 0 deleted", child, got)
		}
		told := []record.Notice{{Kind: "plan-not-taken", Role: claim.RoleArchitect, Reason: "The first step of " + child +
			" took no plan: version 1 of document " + planArtifact + ", given by " + treeRoleToken(t, "LEGION-208", claim.RoleArchitect) +
			". " + inPlanningC(child)}}
		if got := noticesOf(t, pool, child, "plan-not-taken"); !reflect.DeepEqual(got, told) {
			t.Fatalf("the plan-not-taken notices = %+v, want %+v", got, told)
		}
	})

	t.Run("the owner does the step and the retro, then the merge", func(t *testing.T) {
		pool, engine, root := drawn(t, "c", "owner-alone")
		key := root.Key
		owner := claim.Token(treeRoleToken(t, key, claim.RoleArchitect))

		firstStep(t, pool, engine, key)

		assertNoClaimStarts(t, pool, key)
		if row := roleRowOf(t, pool, engine, key, claim.RoleImplementer); row.Claim != owner || row.StepTask != plan.DefaultTask || row.StepPlace != 1 || row.Entry == 0 {
			t.Fatalf("the implementer's row after the first step = %+v, want the owner's claim %s at an entry of step 1 of task default", row, owner)
		}
		told := ownerSteps(t, pool, key)
		if len(told) != 1 || told[0].Role != claim.RoleImplementer || told[0].Phase != phase.Implementing {
			t.Fatalf("the first step told %+v, want one owner-step of the implementer's step in implementing", told)
		}
		if step := told[0].OwnerStep; step == nil || step.Task != plan.DefaultTask || step.Kind != "step" || step.Place != 1 {
			t.Fatalf("the first step's owner-step names the run %+v, want step 1 of task default", told[0].OwnerStep)
		}
		if starts := stepStartsAt(t, pool, key, "step", 1); len(starts) != 1 || starts[0].Agent != string(owner) {
			t.Fatalf("the start records of step 1 = %+v, want one naming the owner %s", starts, owner)
		}

		ownerReportsStep1(t, pool, engine, key)

		assertWalksAt(t, pool, engine, key, phase.Retro, record.TaskPlace{Kind: record.PlaceRetro})
		told = ownerSteps(t, pool, key)
		if len(told) != 2 || told[1].Role != "" || told[1].Phase != phase.Retro {
			t.Fatalf("the owner's report of step 1 told %+v, want a second owner-step, of the retro", told)
		}
		if step := told[1].OwnerStep; step == nil || step.Task != plan.DefaultTask || step.Kind != "retro" || step.Place != 0 {
			t.Fatalf("the retro's owner-step names the run %+v, want the retro of task default", told[1].OwnerStep)
		}
		row := roleRowOf(t, pool, engine, key, claim.RoleImplementer)
		if row.Claim != owner || row.StepPlace != 0 || row.Entry == 0 {
			t.Fatalf("the implementer's row at the retro = %+v, want the owner's claim %s at an entry of the retro", row, owner)
		}
		if starts := roleStartsOf(t, pool, key, claim.RoleImplementer); len(starts) != 0 {
			t.Fatalf("the retro wrote the implementer's starts %+v, want none: the owner does it", starts)
		}
		if starts := stepStartsAt(t, pool, key, "retro", 0); len(starts) != 1 || starts[0].Agent != string(owner) {
			t.Fatalf("the start records of the retro = %+v, want one naming the owner %s", starts, owner)
		}

		rating := record.PlanRating{Rating: 4, Reason: "One step left the review to the owner alone."}
		if result := applyFacts(t, pool, engine)("retro", ownersRetro(key, owner, row.Entry, rating)); result.Refusal != nil {
			t.Fatalf("the owner's report of the retro was refused: %+v", result.Refusal)
		}

		merging := walkStanding{phase.Merging, record.TaskPlace{Kind: record.PlaceMerge}, record.TaskRunning, []string{"0 default"}, ownerAloneStoredSteps}
		if got := walkStandingOf(t, pool, engine, key, root.Generation); !reflect.DeepEqual(got, merging) {
			t.Fatalf("%s after the owner's retro stands at %+v, want %+v", key, got, merging)
		}
		ends, rated := retroEndsAndRatings(t, pool, key)
		if len(ends) != 1 || len(rated) != 1 || rated[0].ID != ends[0].ID || rated[0].Agent != string(owner) || !reflect.DeepEqual(rated[0].PlanRating, &rating) {
			t.Fatalf("the owner's retro wrote the retro ends %+v and the ratings %+v, want one of each, the rating %+v on the record of its end under the owner %s",
				ends, rated, rating, owner)
		}
	})

	// While the owner of an issue of owner-alone does its one step implementer:owner, and while it
	// does the retro of that step, its slot acts as the implementer, whose App is the implement App,
	// the App of a step of the type implementation, and not as the review App of the architect; after
	// the retro it acts as the owner's own App, the review App, again. At each of the three points the
	// subtest reads the issue and the plan rows of its run as the store holds them and asks the rule
	// of the owner's place (record.OwnerActsAs, the rule internal/daemon's ownerActsAs reads for the
	// slot), then the App of the role it gives, the architect's where it gives none
	// (appauth.AppRoleFor, asked with no deployment and no plan as workflow's actsAsOwnApp asks it:
	// both roles are Legion's names, whose App neither overrides). The implement App's write set
	// holds workflows and the review App's does not (writePermissions in
	// packages/daemon/internal/appauth/permissions.go), so the owner can push each change an
	// implementer can push, a change under .github/workflows among them. The end of the step and the
	// end of the retro each queue one supervise slot_credential of the owner, which writes its slot
	// back to its own App (ownerSlotCredential). The fault it catches is an owner's place whose slot
	// keeps the review App at the step or at the retro, so a push of a workflow file is refused.
	t.Run("the owner's slot acts as the implement App at the step and at the retro, then as its own", func(t *testing.T) {
		pool, engine, root := drawn(t, "c", "owner-alone")
		key := root.Key
		owner := claim.Token(treeRoleToken(t, key, claim.RoleArchitect))
		if app, err := appauth.AppRoleFor(claim.RoleImplementer, nil, appauth.Planned{}); err != nil || app != appauth.Implement {
			t.Fatalf("the App of a fresh implementer = %q (%v), want the implement App: this case proves nothing", app, err)
		}
		// slotActs is the role the owner's slot acts as at point, whether it acts as another role than
		// its own, and the App of that role, the architect's where it acts as none.
		slotActs := func(t *testing.T, point string) (claim.Role, bool, appauth.AppRole) {
			t.Helper()
			var issue *record.Issue
			var steps []record.PlanStep
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				if issue, err = engine.store.Issue(ctx, tx, key); err != nil || issue == nil {
					return fmt.Errorf("read %s: %v (recorded %t)", key, err, issue != nil)
				}
				stored, err := engine.store.Plan(ctx, tx, key, issue.Generation)
				if err != nil || stored == nil {
					return fmt.Errorf("read the plan of %s: %v (stored %t)", key, err, stored != nil)
				}
				task, err := stored.Task()
				if err != nil {
					return err
				}
				steps = stored.Steps[task.Task]
				return nil
			})
			role, acts := record.OwnerActsAs(*issue, steps)
			appOf := role
			if !acts {
				appOf = claim.RoleArchitect
			}
			app, err := appauth.AppRoleFor(appOf, nil, appauth.Planned{})
			if err != nil {
				t.Fatalf("%s: the App of the role %q the owner's slot acts as: %v", point, appOf, err)
			}
			return role, acts, app
		}
		// actsAsImplementer fails unless the owner's slot acts as the implementer at point, whose App
		// is the implement App.
		actsAsImplementer := func(t *testing.T, point string) {
			t.Helper()
			if role, acts, app := slotActs(t, point); role != claim.RoleImplementer || !acts || app != appauth.Implement {
				t.Fatalf("%s the owner's slot acts as the role %q (acting as another role: %v), whose App is the %s App; want the implementer, whose App is the implement App, which holds workflows",
					point, role, acts, app)
			}
		}
		// writtenBack fails unless key's outbox holds want supervise slot_credential rows, each of the
		// owner, at point.
		writtenBack := func(t *testing.T, point string, want int) {
			t.Helper()
			rows := superviseRowsOf(t, pool, key, "slot_credential")
			if len(rows) != want {
				t.Fatalf("%s %s's outbox holds the slot_credential rows %+v, want %d of the owner %s", point, key, rows, want, owner)
			}
			assertOwnersSlotCredentials(t, rows, root)
		}

		firstStep(t, pool, engine, key)
		assertWalksAt(t, pool, engine, key, phase.Implementing, atStep)
		actsAsImplementer(t, "at step 1, implementing,")
		writtenBack(t, "at step 1, implementing,", 0)

		ownerReportsStep1(t, pool, engine, key)
		assertWalksAt(t, pool, engine, key, phase.Retro, record.TaskPlace{Kind: record.PlaceRetro})
		actsAsImplementer(t, "at the retro")
		writtenBack(t, "at the retro, the end of step 1 queued,", 1)

		entry := roleRowOf(t, pool, engine, key, claim.RoleImplementer).Entry
		rating := record.PlanRating{Rating: 4, Reason: "One step left the review to the owner alone."}
		if result := applyFacts(t, pool, engine)("retro", ownersRetro(key, owner, entry, rating)); result.Refusal != nil {
			t.Fatalf("the owner's report of the retro was refused: %+v", result.Refusal)
		}
		if got := issueOf(t, pool, engine, key); got.Phase != phase.Merging || got.Hold != nil {
			t.Fatalf("%s stands in %s (hold %+v) after the owner's retro, want merging", key, got.Phase, got.Hold)
		}
		if role, acts, app := slotActs(t, "after the retro"); acts || app != appauth.Review {
			t.Fatalf("after the retro, merging, the owner's slot acts as the role %q (acting as another role: %v), whose App is the %s App; want no other role, so the owner's own App, the review App",
				role, acts, app)
		}
		writtenBack(t, "after the retro, the end of the retro queued,", 2)
	})

	t.Run("the control: drawn into the arm b, the first step plans on the default steps", func(t *testing.T) {
		pool, engine, root := drawn(t, "b", "default")

		firstStep(t, pool, engine, root.Key)

		want := walkStanding{phase.Planning, atStep, record.TaskRunning, []string{"0 default"}, todaysStoredSteps}
		if got := walkStandingOf(t, pool, engine, root.Key, root.Generation); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s after its first step stands at %+v, want %+v", root.Key, got, want)
		}
	})
}
