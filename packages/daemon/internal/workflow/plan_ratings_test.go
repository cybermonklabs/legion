package workflow

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

var todaysDefaultSteps = []string{"planner", "implementer", "tester", "reviewer", "acceptance:owner"}

func TestARunWithNoPlanRowsWalksTodaysDefaultSteps(t *testing.T) {
	t.Parallel()
	issue := record.Issue{Key: "LEGION-208", Generation: 1}
	if node := planNode(issue, []Walk{todaysWalk()}, nil); len(node.Tasks) != 1 || node.Tasks[0].ID != "default" || !slices.Equal(node.Tasks[0].Steps, todaysDefaultSteps) ||
		node.Source != record.PlanSourceDefault || node.PlanDocument != nil {
		t.Fatalf("the plan node of a run with no plan rows = %+v, want the task default of %q from the source default", node, todaysDefaultSteps)
	}
	if !slices.Equal(todaysWalk().Line, phase.Order) {
		t.Fatalf("today's walk runs %v, want today's line %v", todaysWalk().Line, phase.Order)
	}

	changed := config.Project{}.RunsByDefault()
	changed[0] = plan.Step{Role: "architect"}
	if again := (config.Project{}).RunsByDefault(); again[0].Role != "planner" {
		t.Fatalf("RunsByDefault() after a caller changed its answer = %q, want a fresh copy starting with the planner", plan.Words(again))
	}
}

func planWrites(t *testing.T, pool *pgxpool.Pool, issue string) []record.PlanRecord {
	t.Helper()
	var got []record.PlanRecord
	for _, row := range issueOutboxOf(t, pool, issue, string(record.OutboxKindPlanRecord)) {
		var plan record.PlanRecord
		if err := json.Unmarshal(row.payload, &plan); err != nil {
			t.Fatalf("decode a plan record row of %s: %v", issue, err)
		}
		got = append(got, plan)
	}
	return got
}

func defaultPlanNamed(name string, generation uint64) record.PlanRecord {
	namespace := uuid.NewSHA1(uuid.NameSpaceOID, []byte("legion-plan-record"))
	id := uuid.NewSHA1(namespace, []byte(name)).String()
	return record.PlanRecord{ID: id, Generation: generation, Source: "default",
		Tasks: []record.PlanRecordTask{{ID: "default", BlockID: "default:" + id, Steps: slices.Clone(todaysDefaultSteps), Needs: &[]string{}}}}
}

func retainedPlanNode(t *testing.T, pool *pgxpool.Pool, key string, generation uint64) record.PlanRecord {
	t.Helper()
	if writes := planWrites(t, pool, key); len(writes) != 0 {
		t.Fatalf("%s queued positional plans %+v over the Dispatch task plan", key, writes)
	}
	standing := planStandingOf(t, pool, stepEngine(nil), key, generation)
	if standing.plan == nil {
		t.Fatalf("no retained plan for %s generation %d", key, generation)
	}
	issue := record.Issue{Key: key, Generation: generation}
	return planNode(issue, walksOf(key, standing.plan), standing.plan)
}

func assertRetainedPlan(t *testing.T, pool *pgxpool.Pool, key string, want record.PlanRecord) {
	t.Helper()
	got := retainedPlanNode(t, pool, key, want.Generation)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("retained plan of %s = %+v, want %+v", key, got, want)
	}
}

var retroPlace = record.StepPlace{Task: "default", Kind: "retro"}

func retroEndsAndRatings(t *testing.T, pool *pgxpool.Pool, issue string) (ends, rated []record.StepRecord) {
	t.Helper()
	for _, write := range stepWrites(t, pool, issue) {
		if write.Kind == "retro" && isEnd(write) {
			ends = append(ends, write)
		}
		if write.PlanRating != nil {
			rated = append(rated, write)
		}
	}
	return ends, rated
}

func TestTheWorkStartsWithTheDefaultPlan(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := stepRoot(t, pool, phase.Admitted)
	engine := stepEngine(nil)
	firstStep(t, pool, engine, root.Key)

	first := defaultPlanNamed("LEGION-208/1", 1)
	assertRetainedPlan(t, pool, root.Key, first)

	move(t, pool, engine, root.Key, TriggerPlannerCompleted, record.TaskPlace{}, record.PhaseRow{})
	assertRetainedPlan(t, pool, root.Key, first)

	readmitted := *issueRecord(t, pool, root.Key)
	readmitted.Generation = 2
	seedAt(t, pool, readmitted, phase.Admitted)
	openTheGate := func() {
		t.Helper()
		engine := stepEngine(nil)
		applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
			issue, err := engine.store.Issue(ctx, tx, root.Key)
			if err != nil {
				return err
			}
			return engine.StartFirstPhase(ctx, tx, *issue, nil)
		})
	}
	openTheGate()
	second := defaultPlanNamed("LEGION-208/2", 2)
	assertRetainedPlan(t, pool, root.Key, first)
	assertRetainedPlan(t, pool, root.Key, second)
	openTheGate()
	assertRetainedPlan(t, pool, root.Key, first)
	assertRetainedPlan(t, pool, root.Key, second)
}

func TestAChildsPlanIsNamedByItsOwnKey(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	stepRoot(t, pool, phase.Implementing)
	engine := stepEngine(nil)
	for _, child := range []struct{ key, name string }{{"LEGION-210", "LEGION-210/3"}, {"LEGION-209", "LEGION-209/3"}} {
		stepChild(t, pool, child.key, phase.Admitted, nil)
		firstStep(t, pool, engine, child.key)
		want := defaultPlanNamed(child.name, 3)
		assertRetainedPlan(t, pool, child.key, want)
	}
	if plans := planWrites(t, pool, "LEGION-208"); len(plans) != 0 {
		t.Errorf("the children's starts wrote the plans %+v under their root, want none", plans)
	}
}

func TestTheRetrosRatingReachesItsRecord(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		rating *record.PlanRating
	}{
		{name: "a retro that rates the plan", rating: &record.PlanRating{Rating: 2, Reason: "The plan put the tests after the review."}},
		{name: "a retro of a plugin before the rating"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			root := stepRoot(t, pool, phase.Accepting)
			seedAt(t, pool, root, phase.Accepting)
			implementer := wakeTokenOf(t, root.Key, claim.RoleImplementer)
			seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, Claim: implementer})
			engine := stepEngine(nil)
			move(t, pool, engine, root.Key, TriggerSignOff, record.TaskPlace{}, record.PhaseRow{})
			applyRefusingNothing(t, pool, engine, intake.HandoffComplete{Generation: 1, Issue: root.Key, Role: claim.RoleImplementer,
				Claim: implementer, Summary: "retro done", Commit: "head", PlanRating: tc.rating})
			assertPhase(t, pool, phase.Merging)

			ends, rated := retroEndsAndRatings(t, pool, root.Key)
			if len(ends) != 1 {
				t.Fatalf("the retro's completion wrote the retro ends %+v, want one", ends)
			}
			if plans := planWrites(t, pool, root.Key); len(plans) != 0 {
				t.Fatalf("the retro of a run that started before this release wrote the plans %+v, want none: a plan is written at the start of a run's work alone",
					plans)
			}
			if tc.rating == nil {
				if len(rated) != 0 {
					t.Fatalf("a retro with no rating wrote the ratings %+v, want none", rated)
				}
				return
			}
			if len(rated) != 1 {
				t.Fatalf("the retro's completion wrote %d ratings (%+v), want one", len(rated), rated)
			}
			want := record.StepRecord{ID: StepID(root.Key, 1, retroPlace, 1), Task: "default", Step: 0, Kind: "retro", Role: "implementer",
				Type: "", Agent: treeRoleToken(t, root.Key, claim.RoleImplementer), Generation: 1,
				PlanRating: &record.PlanRating{Rating: tc.rating.Rating, Reason: tc.rating.Reason}}
			if rating := rated[0]; !reflect.DeepEqual(rating, want) || rating.ID != ends[0].ID {
				t.Fatalf("the rating = %+v (rating %v), want %+v, the implementer's, on the record of the retro's first run, whose end is %s",
					rating, deref(rating.PlanRating), want, ends[0].ID)
			}
		})
	}
}

func TestASecondRetroOfARunRatesItsOwnRecord(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := stepRoot(t, pool, phase.Accepting)
	root.Generation = 3
	seedAt(t, pool, root, phase.Accepting)
	implementer := wakeTokenOf(t, root.Key, claim.RoleImplementer)
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, Claim: implementer})
	retro := func(rating int, reason string) {
		t.Helper()
		engine := stepEngine(nil)
		move(t, pool, engine, root.Key, TriggerSignOff, record.TaskPlace{}, record.PhaseRow{})
		applyRefusingNothing(t, pool, engine, intake.HandoffComplete{Generation: 3, Issue: root.Key, Role: claim.RoleImplementer,
			Claim: implementer, Summary: "retro done", Commit: "head", PlanRating: &record.PlanRating{Rating: rating, Reason: reason}})
		assertPhase(t, pool, phase.Merging)
	}
	retro(2, "The plan put the tests after the review.")
	engine := stepEngine(nil)
	move(t, pool, engine, root.Key, TriggerBackward, stepPlace(2), record.PhaseRow{})
	for _, trigger := range []TriggerKind{TriggerImplementationReady, TriggerTesterPassed, TriggerReviewApproved} {
		move(t, pool, engine, root.Key, trigger, record.TaskPlace{}, record.PhaseRow{})
	}
	assertPhase(t, pool, phase.Accepting)
	retro(4, "The plan left the migration to its last step.")

	ends, rated := retroEndsAndRatings(t, pool, root.Key)
	agent := treeRoleToken(t, root.Key, claim.RoleImplementer)
	want := []record.StepRecord{
		{ID: StepID(root.Key, 3, retroPlace, 1), Task: "default", Kind: "retro", Role: "implementer", Agent: agent,
			Generation: 3, PlanRating: &record.PlanRating{Rating: 2, Reason: "The plan put the tests after the review."}},
		{ID: StepID(root.Key, 3, retroPlace, 2), Task: "default", Kind: "retro", Role: "implementer", Agent: agent,
			Generation: 3, PlanRating: &record.PlanRating{Rating: 4, Reason: "The plan left the migration to its last step."}},
	}
	if len(ends) != 2 || len(rated) != 2 {
		t.Fatalf("two retros wrote the retro ends %+v and the ratings %+v, want two of each", ends, rated)
	}
	for i := range want {
		if !reflect.DeepEqual(rated[i], want[i]) || rated[i].ID != ends[i].ID {
			t.Errorf("rating %d = %+v (rating %v), want %+v on the record of retro %d, whose end is %s", i+1, rated[i],
				deref(rated[i].PlanRating), want[i], i+1, ends[i].ID)
		}
	}
}

func TestARetroRunningAtTheDeployRatesTheRecordItsEndMakes(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := stepRoot(t, pool, phase.Retro)
	seedAt(t, pool, root, phase.Retro)
	startedUncounted(t, pool, root.Key, retroPlace)
	implementer := wakeTokenOf(t, root.Key, claim.RoleImplementer)
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, Claim: implementer})
	place := retroPlace
	var ran bool
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		_, ran, err = record.NewStore().LatestRun(t.Context(), tx, root.Key, place)
		return err
	})
	if ran || len(stepWrites(t, pool, root.Key)) != 0 {
		t.Fatalf("before its completion the retro's place holds a run (%t) and the outbox the step writes %+v, want neither: the case is a retro begun before the deploy",
			ran, stepWrites(t, pool, root.Key))
	}

	applyRefusingNothing(t, pool, stepEngine(nil), intake.HandoffComplete{Generation: 1, Issue: root.Key, Role: claim.RoleImplementer,
		Claim: implementer, Summary: "retro done", Commit: "head",
		PlanRating: &record.PlanRating{Rating: 3, Reason: "The plan split the work where the review could see it."}})
	assertPhase(t, pool, phase.Merging)

	id, agent := StepID(root.Key, 1, place, 0), treeRoleToken(t, root.Key, claim.RoleImplementer)
	ends, rated := retroEndsAndRatings(t, pool, root.Key)
	if len(ends) != 1 || ends[0].ID != id || ends[0].Agent != agent {
		t.Fatalf("the retro's completion wrote the retro ends %+v, want one, of the run counted 0 (%s) under the implementer's agent %s", ends, id, agent)
	}
	want := record.StepRecord{ID: id, Task: "default", Step: 0, Kind: "retro", Role: "implementer", Type: "", Agent: agent, Generation: 1,
		PlanRating: &record.PlanRating{Rating: 3, Reason: "The plan split the work where the review could see it."}}
	if len(rated) != 1 || !reflect.DeepEqual(rated[0], want) {
		t.Fatalf("the retro's completion wrote the ratings %+v, want the one %+v (rating %v) on the record its end made", rated, want, deref(want.PlanRating))
	}
	if plans := planWrites(t, pool, root.Key); len(plans) != 0 {
		t.Fatalf("the retro wrote the plans %+v, want none: a plan is written at the start of a run's work alone", plans)
	}
}

func deref[T any](value *T) any {
	if value == nil {
		return "<absent>"
	}
	return *value
}
