package taskgraph

import (
	"reflect"
	"testing"
)

func TestIndependentStartsUseCurrentSlots(t *testing.T) {
	t.Parallel()
	slots := []Slot{
		{Key: "A", Role: "implementer", Ready: true},
		{Key: "B", Role: "implementer", Ready: true},
		{Key: "J", Role: "joiner"},
		{Key: "T", Role: "tester", TeamRun: "our-team", Attempt: "attempt-at-old-input"},
		{Key: "R", Role: "reviewer", TeamRun: "another-team", Attempt: "another-attempt", LaunchReady: true},
	}
	got := Decide(Issue{Runnable: true, Admitted: true, Approved: true, Selected: true, TeamRun: "our-team", Slots: slots})
	want := []Action{{Kind: Launch, Task: "A"}, {Kind: Launch, Task: "B"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("decisions = %+v, want starts for A and B only", got)
	}
}

func TestTaskEffectsRespectIssueStopAndLocalAdmission(t *testing.T) {
	t.Parallel()
	slots := []Slot{
		{Key: "A", TeamRun: "ours", Attempt: "a", LaunchReady: true},
		{Key: "B", TeamRun: "other", Attempt: "b", LaunchReady: true},
		{Key: "C", Ready: true},
	}
	got := Decide(Issue{Stopped: true, Selected: true, TeamRun: "ours", Slots: slots})
	want := []Action{{Kind: Release, Task: "A", Attempt: "a"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("decisions after stop = %+v, want release of A only", got)
	}
	if got := Decide(Issue{Runnable: true, Selected: true, TeamRun: "ours", Slots: slots}); len(got) != 0 {
		t.Fatalf("decisions without admission = %+v, want none", got)
	}
}

func TestDefaultGraphLeavesAcceptanceBehindBothChecks(t *testing.T) {
	t.Parallel()
	tasks := DefaultGraph([]Role{
		{Name: "planner"}, {Name: "implementer", Type: "implementation"},
		{Name: "tester", Type: "testing"}, {Name: "reviewer", Type: "review", Together: true},
		{Name: "acceptance", Agent: "owner"},
	}, false, false)
	want := []Task{
		{ID: "planner", Role: Role{Name: "planner"}},
		{ID: "implementer", Role: Role{Name: "implementer", Type: "implementation"}, Needs: []string{"planner"}},
		{ID: "tester", Role: Role{Name: "tester", Type: "testing"}, Needs: []string{"implementer"}, Attests: []string{"implementer"}},
		{ID: "reviewer", Role: Role{Name: "reviewer", Type: "review", Together: true}, Needs: []string{"implementer"}, Attests: []string{"implementer"}},
		{ID: "acceptance", Role: Role{Name: "acceptance", Agent: "owner"}, Needs: []string{"tester", "reviewer"}},
	}
	if !reflect.DeepEqual(tasks, want) {
		t.Fatalf("default tasks = %+v, want plan, implement, overlapping checks, acceptance", tasks)
	}
}

func TestAnOwnerAloneDefaultAssignsBothTasksToTheArchitect(t *testing.T) {
	t.Parallel()
	got := DefaultGraph([]Role{{Name: "reviewer", Type: "review"}}, true, false)
	want := []Task{
		{ID: "implementer", Role: Role{Name: "implementer", Type: "implementation", Agent: "owner"}},
		{ID: "acceptance", Role: Role{Name: "acceptance", Agent: "owner"}, Needs: []string{"implementer"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("owner-alone tasks = %+v, want the architect's implementation and acceptance", got)
	}
}

func TestGeneratedRolesUseTheirCanonicalSlots(t *testing.T) {
	t.Parallel()
	slots := []Slot{
		{Key: "implementation-A", Role: "implementer"},
		{Key: "merger-for-A", Role: "merger", Ready: true},
		{Key: "retro-for-A", Role: "retro", Ready: true},
		{Key: "production-after-A", Role: "tester"},
	}
	got := Decide(Issue{Runnable: true, Admitted: true, Approved: true, Selected: true, Slots: slots})
	want := []Action{{Kind: Launch, Task: "merger-for-A"}, {Kind: Launch, Task: "retro-for-A"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("generated decisions = %+v, want starts for the canonical merger and retro only", got)
	}
}

func TestAnOpeningPullRequestDefaultOmitsImplementation(t *testing.T) {
	t.Parallel()
	tester := Role{Name: "tester", Type: "testing"}
	reviewer := Role{Name: "reviewer", Type: "review", Together: true}
	defaults := []Role{{Name: "planner", Type: "planning"}, {Name: "code", Type: "implementation"}, tester, reviewer}
	got := DefaultGraph(defaults, false, true)
	want := []Task{{ID: "tester", Role: tester}, {ID: "reviewer", Role: reviewer, MergeOpeningPull: true}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("default for an opening pull request = %+v, want both checks on the existing work", got)
	}
}

func TestAnOpeningPullRequestDefaultBindsAcceptanceOnce(t *testing.T) {
	t.Parallel()
	tester := Role{Name: "tester", Type: "testing"}
	reviewer := Role{Name: "reviewer", Type: "review", Together: true}
	acceptance := Role{Name: "acceptance", Agent: "owner"}
	got := DefaultGraph([]Role{tester, reviewer, acceptance}, false, true)
	want := []Task{
		{ID: "tester", Role: tester},
		{ID: "reviewer", Role: reviewer},
		{ID: "acceptance", Role: acceptance, Needs: []string{"tester", "reviewer"}, MergeOpeningPull: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("default for an opening pull request = %+v, want parallel checks and one binding on acceptance", got)
	}
}

func TestAnUnresolvedOpeningReferenceHoldsDefaultSelection(t *testing.T) {
	t.Parallel()
	issue := Issue{Runnable: true, Admitted: true, DefaultBlocked: true}
	if got := Decide(issue); len(got) != 0 {
		t.Fatalf("decisions on an unresolved opening reference = %+v, want the default to wait", got)
	}
	issue.DefaultBlocked = false
	if got := Decide(issue); !reflect.DeepEqual(got, []Action{{Kind: SelectDefault}}) {
		t.Fatalf("decisions after resolving the opening reference = %+v, want a default plan", got)
	}
}

func TestApprovalHoldsATaskWhoseRoleNothingDefinesAndWhoseTypeNothingStates(t *testing.T) {
	t.Parallel()
	slots := []Slot{
		{Key: "undefined", Role: "checker", UndefinedRole: true, Ready: true},
		{Key: "stated", Role: "checker", Type: "review", UndefinedRole: true, Ready: true},
		{Key: "planned", Role: "fuzzer", Ready: true},
		{Key: "build", Role: "implementer", Type: "implementation", Ready: true},
	}
	issue := Issue{Runnable: true, Admitted: true, Selected: true, Slots: slots}
	if got, want := Decide(issue), []Action{{Kind: Launch, Task: "stated"}, {Kind: Launch, Task: "planned"}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("decisions with no approval = %+v, want %+v: a role nothing defines with no type is held as an implementation", got, want)
	}
	issue.Approved = true
	if got := Decide(issue); len(got) != len(slots) {
		t.Fatalf("control: decisions once approved = %+v, want a launch of each of the %d tasks", got, len(slots))
	}
}
