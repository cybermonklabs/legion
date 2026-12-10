package record_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	. "github.com/sjawhar/legion/daemon/internal/record"
)

func planSteps(t *testing.T, words string, types ...plan.Type) []PlanStep {
	t.Helper()
	parsed, err := plan.ParseSteps(words)
	if err != nil {
		t.Fatal(err)
	}
	if len(types) != len(parsed) {
		t.Fatalf("%s has %d steps and %d types", words, len(parsed), len(types))
	}
	rows := make([]PlanStep, len(parsed))
	for i, step := range parsed {
		rows[i] = PlanStep{Task: "a", Position: i + 1, Role: step.Role, AgentKey: step.Key, Type: types[i]}
	}
	return NameAgents(nil, nil, nil, rows)
}

// StepOfPlace selects the work; PlaceRoleAt and StepRunClaim select its worker.
// The merge has its merger but no plan step, unlike the retro's fallback owner.
func TestOneRuleNamesWhoWorksEachPlaceOfATask(t *testing.T) {
	t.Parallel()
	retro := TaskPlace{Kind: PlaceRetro}
	step := func(n int) TaskPlace { return TaskPlace{Kind: PlaceStep, Position: n} }
	for _, tc := range []struct {
		name, words  string
		types        []plan.Type
		place        TaskPlace
		position     int
		work, worker claim.Role
		key          string
		named        claim.Agent
	}{
		{"unkeyed step", "implementer tester", []plan.Type{plan.TypeImplementation, plan.TypeTesting}, step(2), 2, "tester", "tester", "", "tester"},
		{"owner step", "implementer:owner tester", []plan.Type{plan.TypeImplementation, plan.TypeTesting}, step(1), 1, "implementer", claim.RoleArchitect, "owner", ""},
		{"fresh acceptance", "implementer acceptance", []plan.Type{plan.TypeImplementation, plan.TypeReview}, step(2), 2, "acceptance", "acceptance", "", "acceptance"},
		{"implementer's retro", "implementer tester", []plan.Type{plan.TypeImplementation, plan.TypeTesting}, retro, 1, "implementer", "implementer", "", "implementer"},
		{"last implementation retro", "implementer:x reviewer coder", []plan.Type{plan.TypeImplementation, plan.TypeReview, plan.TypeImplementation}, retro, 3, "coder", "coder", "", "coder"},
		{"no implementation", "tester", []plan.Type{plan.TypeTesting}, retro, 0, "implementer", claim.RoleArchitect, "owner", ""},
		{"owner implementation retro", "implementer:owner reviewer", []plan.Type{plan.TypeImplementation, plan.TypeReview}, retro, 1, "implementer", claim.RoleArchitect, "owner", ""},
		{"last implementation is owner", "implementer reviewer implementer:owner", []plan.Type{plan.TypeImplementation, plan.TypeReview, plan.TypeImplementation}, retro, 3, "implementer", claim.RoleArchitect, "owner", ""},
		{"owner after coder", "coder reviewer implementer:owner", []plan.Type{plan.TypeImplementation, plan.TypeReview, plan.TypeImplementation}, retro, 3, "implementer", claim.RoleArchitect, "owner", ""},
		{"coder after owner", "implementer:owner reviewer coder", []plan.Type{plan.TypeImplementation, plan.TypeReview, plan.TypeImplementation}, retro, 3, "coder", "coder", "", "coder"},
		{"coder retro", "coder checker", []plan.Type{plan.TypeImplementation, plan.TypeTesting}, retro, 1, "coder", "coder", "", "coder"},
		{"checker only retro", "checker", []plan.Type{plan.TypeTesting}, retro, 0, "implementer", claim.RoleArchitect, "owner", ""},
		{"merge", "implementer", []plan.Type{plan.TypeImplementation}, TaskPlace{Kind: PlaceMerge}, 0, "", claim.RoleMerger, "", "merger"},
		{"no act", "implementer", []plan.Type{plan.TypeImplementation}, TaskPlace{}, 0, "", "", "", ""},
		{"step outside task", "implementer", []plan.Type{plan.TypeImplementation}, step(2), 0, "", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			steps := planSteps(t, tc.words, tc.types...)
			selected, found := StepOfPlace(steps, tc.place)
			if found != (tc.position != 0) || selected.Position != tc.position {
				t.Fatalf("selected step = %+v, %t; want position %d", selected, found, tc.position)
			}
			if got := ReportRole(steps, tc.place); got != tc.work {
				t.Fatalf("reported role = %s, want %s", got, tc.work)
			}
			if got := PlaceRoleAt(steps, tc.place); got != tc.worker {
				t.Fatalf("worker role = %s, want %s", got, tc.worker)
			}
			if tc.worker == "" {
				return
			}
			owner := tc.worker == claim.RoleArchitect
			if got := OwnerWorksPlace(steps, tc.place); got != owner {
				t.Fatalf("owner = %t, want %t", got, owner)
			}
			if found {
				want := plan.Agent{Task: "a", Place: tc.position}
				if tc.key != "" {
					want = plan.Agent{Key: tc.key}
				}
				if got := selected.PlanAgent(); got != want {
					t.Fatalf("agent = %+v, want %+v", got, want)
				}
				if got := selected.AgentName(); got != tc.named {
					t.Fatalf("agent name = %s, want %s", got, tc.named)
				}
			}
			worker, err := StepRunClaim("legion", "LEGION-1", tc.worker, selected, found)
			if err != nil {
				t.Fatal(err)
			}
			name := tc.named
			if owner {
				name = claim.Agent(claim.RoleArchitect)
			}
			want, err := claim.AgentToken("legion", "LEGION-1", name)
			if err != nil {
				t.Fatal(err)
			}
			if worker != want {
				t.Fatalf("claim = %s, want %s", worker, want)
			}
		})
	}
}

func TestAFailedStepReturnsToTheFirstImplementationStepBeforeIt(t *testing.T) {
	t.Parallel()
	steps := planSteps(t, "checker coder reviewer coder:x tester", plan.TypeTesting, plan.TypeImplementation, plan.TypeReview, plan.TypeImplementation, plan.TypeTesting)
	for _, tc := range []struct {
		position, want int
		ok             bool
	}{{5, 2, true}, {3, 2, true}, {2, 0, false}, {1, 0, false}, {0, 0, false}, {6, 0, false}} {
		if got, ok := ReturnTarget(steps, tc.position); got != tc.want || ok != tc.ok {
			t.Errorf("ReturnTarget(%d) = %d,%t, want %d,%t", tc.position, got, ok, tc.want, tc.ok)
		}
	}
}

func TestTheOwnersStepRunsOnlyWhereTheOwnerDoesThePlaceTheTaskRunsAt(t *testing.T) {
	t.Parallel()
	owned := planSteps(t, "implementer:owner tester", plan.TypeImplementation, plan.TypeTesting)
	checked := planSteps(t, "checker", plan.TypeTesting)
	for _, tc := range []struct {
		name   string
		phase  phase.Phase
		hold   *Hold
		stored bool
		state  TaskState
		step   int
		place  TaskPlace
		steps  []PlanStep
		want   bool
	}{
		{"owner step", phase.Implementing, nil, true, TaskRunning, 1, ReportedPlace(1), owned, true},
		{"other agent", phase.Testing, nil, true, TaskRunning, 2, ReportedPlace(2), owned, false},
		{"other place", phase.Testing, nil, true, TaskRunning, 1, ReportedPlace(2), owned, false},
		{"held", phase.Held, &Hold{From: phase.Implementing}, true, TaskRunning, 1, ReportedPlace(1), owned, false},
		{"stopped", phase.Implementing, nil, true, TaskStopped, 1, ReportedPlace(1), owned, false},
		{"no plan implementing", phase.Implementing, nil, false, "", 1, TaskPlace{}, nil, false},
		{"no plan acceptance", phase.Accepting, nil, false, "", 5, TaskPlace{}, nil, true},
		{"no plan wrong place", phase.Accepting, nil, false, "", 4, TaskPlace{}, nil, false},
		{"no plan held acceptance", phase.Held, &Hold{From: phase.Accepting}, false, "", 5, TaskPlace{}, nil, false},
		{"admitted, which the architect works as itself", phase.Admitted, nil, false, "", 5, TaskPlace{}, nil, false},
		{"checker-only owner retro", phase.Retro, nil, true, TaskRunning, 0, ReportedPlace(0), checked, true},
		{"merge", phase.Merging, nil, true, TaskRunning, 0, TaskPlace{Kind: PlaceMerge}, checked, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			refusal, runs := OwnerStepRuns(Issue{Key: "LEGION-1", Tree: "LEGION-1", Phase: tc.phase, Hold: tc.hold}, "a", tc.stored, tc.state, tc.step, tc.place, tc.steps)
			if runs != tc.want {
				t.Fatalf("running = %t, want %t", runs, tc.want)
			}
			if (refusal == "") != tc.want {
				t.Fatalf("running %t, refusal %q", runs, refusal)
			}
		})
	}
}
