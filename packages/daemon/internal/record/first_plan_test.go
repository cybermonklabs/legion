package record_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	. "github.com/sjawhar/legion/daemon/internal/record"
)

// ReadFirstPlan takes the plan in force of the run's own generation where it is not an earlier
// owner's, else the newest plan an owner gave, else none, the steps Legion writes for the run; an
// issue whose group takes no plan takes only its own generation's plan of another source than an
// owner's, and a run of a next change takes only the plan of its own generation that an owner gave
// for it. An owner is an architect of the issue's tree now (GivenByOwner): here the root's
// architect, while LEGION-300's architect, of another tree, is an earlier owner. Each row gives
// its plans in order, a later one given later, and reads the plan the first step of a run of
// LEGION-208 at generation 1 walks.
//
// The control: the newest plan an owner gave read before the plan of the run's own generation
// fails the first two rows and the last, whose plan of generation 0, an owner's, is given after
// the plan of the run's own generation; a next change read as any run fails the row before the
// last, which then takes that plan of generation 0.
func TestFirstPlanTakesItsOwnGenerationThenTheNewestOwnersThenTheDefaultSteps(t *testing.T) {
	t.Parallel()
	// given is a plan in force of LEGION-208: of generation, at version, given by giver, the
	// project's default steps where giver is "".
	type given struct {
		generation uint64
		version    int
		giver      claim.Token
	}
	for _, tc := range []struct {
		name        string
		plans       []given
		takesNoPlan bool
		nextChange  bool
		// want is the generation of the plan taken, and none where the run takes no stored plan.
		want uint64
		none bool
	}{
		{name: "the owner's plan of its own generation", plans: []given{{1, 5, planOwner}, {0, 3, planOwner}}, want: 1},
		{name: "a default of its own generation", plans: []given{{1, 0, ""}, {0, 3, planOwner}}, want: 1},
		{name: "an earlier owner's plan of its own generation, then the owner's newest",
			plans: []given{{0, 3, planOwner}, {1, 5, otherOwner}, {3, 7, otherOwner}}, want: 0},
		{name: "the newest an owner gave, a default of another generation passed", plans: []given{{0, 3, planOwner}, {2, 0, ""}}, want: 0},
		{name: "only earlier owners' plans", plans: []given{{0, 3, otherOwner}}, none: true},
		{name: "no plan", none: true},
		{name: "a group that takes no plan, the owner's plan of its own generation", plans: []given{{1, 5, planOwner}}, takesNoPlan: true, none: true},
		{name: "a group that takes no plan, a default of its own generation", plans: []given{{0, 3, planOwner}, {1, 0, ""}}, takesNoPlan: true, want: 1},
		{name: "a next change, the owner's plan of another generation", plans: []given{{0, 3, planOwner}}, nextChange: true, none: true},
		{name: "a next change, the owner's plan given for it", plans: []given{{1, 5, planOwner}, {0, 3, planOwner}}, nextChange: true, want: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			inTx(t, st, func(tx pgx.Tx) {
				for i, plan := range tc.plans {
					at := planGivenAt.Add(time.Duration(i) * time.Hour)
					if plan.giver != "" {
						version, tasks, steps := ownersPlan(planIssue, plan.generation, plan.version, plan.giver, at)
						putPlan(t, tx, version, tasks, steps)
						continue
					}
					version := PlanVersion{Issue: planIssue, Generation: plan.generation, Version: 0, Source: PlanSourceDefault, GivenAt: at}
					tasks := []PlanTask{{Issue: planIssue, Generation: plan.generation, Task: "default", BlockText: "The project's default steps.", State: TaskWaiting}}
					steps := []PlanStep{{Issue: planIssue, Generation: plan.generation, Task: "default", Position: 1, Role: planStepOne, Type: "implementation"}}
					putPlan(t, tx, version, tasks, steps)
				}
			})
			run := issueFixture(planIssue)
			run.Generation = 1
			if tc.nextChange {
				run.NextChange = 1
			}
			var taken *StoredPlan
			inTx(t, st, func(tx pgx.Tx) {
				var err error
				taken, err = ReadFirstPlan(context.Background(), NewStore(), tx, run, tc.takesNoPlan)
				must(t, err)
			})
			if (taken == nil) != tc.none || taken != nil && taken.Version.Generation != tc.want {
				t.Fatalf("ReadFirstPlan = %+v; want the plan of generation %d, none: %t", taken, tc.want, tc.none)
			}
		})
	}
}
