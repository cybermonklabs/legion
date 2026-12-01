package record

import (
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// FirstPlan takes the plan in force of the run's own generation where it is not an earlier
// owner's, else the newest plan an owner gave, else none, the project's default steps; an issue
// whose group runs the default steps takes only its own generation's plan of another source than
// an owner's. The judge of a giver is asked only of a version that can change the answer, and its
// error ends the choice. The versions come the latest given first, as FirstStepsInForce reads them.
//
// The control: the newest plan an owner gave read before the plan of the run's own generation
// fails the first row, whose newest owner's plan is of generation 0.
func TestFirstPlanTakesItsOwnGenerationThenTheNewestOwnersThenTheDefaultSteps(t *testing.T) {
	t.Parallel()
	const owner, earlier claim.Token = "owner", "earlier"
	in := func(generation uint64, source string, giver claim.Token, role string) PlanInForce {
		return PlanInForce{Version: PlanVersion{Issue: "LEGION-209", Generation: generation, Version: 2, Source: source, GivenBy: giver}, FirstRole: role}
	}
	for _, tc := range []struct {
		name        string
		inForce     []PlanInForce
		takesNoPlan bool
		// want is the generation of the plan taken, and none where the default steps are.
		want   uint64
		none   bool
		judged []uint64
	}{
		{name: "the owner's plan of its own generation", inForce: []PlanInForce{in(0, PlanSourceOwner, owner, "implementer"), in(1, PlanSourceOwner, owner, "tester")},
			want: 1, judged: []uint64{1}},
		{name: "a default of its own generation", inForce: []PlanInForce{in(0, PlanSourceOwner, owner, "implementer"), in(1, PlanSourceDefault, "", "planner")},
			want: 1},
		{name: "an earlier owner's plan of its own generation, then the owner's newest", inForce: []PlanInForce{
			in(1, PlanSourceOwner, earlier, "tester"), in(3, PlanSourceOwner, earlier, "reviewer"), in(0, PlanSourceOwner, owner, "implementer")},
			want: 0, judged: []uint64{1, 3, 0}},
		{name: "the newest an owner gave, a default of another generation passed", inForce: []PlanInForce{
			in(2, PlanSourceDefault, "", "planner"), in(0, PlanSourceOwner, owner, "implementer")},
			want: 0, judged: []uint64{0}},
		{name: "only earlier owners' plans", inForce: []PlanInForce{in(0, PlanSourceOwner, earlier, "implementer")}, none: true, judged: []uint64{0}},
		{name: "no plan", none: true},
		{name: "a group that takes no plan, the owner's plan of its own generation", inForce: []PlanInForce{in(1, PlanSourceOwner, owner, "tester")},
			takesNoPlan: true, none: true},
		{name: "a group that takes no plan, a default of its own generation", inForce: []PlanInForce{
			in(0, PlanSourceOwner, owner, "implementer"), in(1, PlanSourceDefault, "", "planner")},
			takesNoPlan: true, want: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var judged []uint64
			taken, ok, err := FirstPlan(tc.inForce, 1, tc.takesNoPlan, func(version PlanVersion) (bool, error) {
				judged = append(judged, version.Generation)
				return version.GivenBy == owner, nil
			})
			if err != nil {
				t.Fatalf("FirstPlan: %v", err)
			}
			if ok == tc.none || ok && taken.Version.Generation != tc.want {
				t.Fatalf("FirstPlan = %+v, taken %t; want the plan of generation %d, taken %t", taken, ok, tc.want, !tc.none)
			}
			if !slices.Equal(judged, tc.judged) {
				t.Fatalf("FirstPlan judged the givers of generations %v, want %v", judged, tc.judged)
			}
		})
	}

	t.Run("a judge's error ends the choice", func(t *testing.T) {
		t.Parallel()
		failed := errors.New("the tree could not be read")
		if _, _, err := FirstPlan([]PlanInForce{in(1, PlanSourceOwner, owner, "tester")}, 1, false, func(PlanVersion) (bool, error) { return false, failed }); !errors.Is(err, failed) {
			t.Fatalf("FirstPlan answered %v, want the judge's error", err)
		}
	})
}
