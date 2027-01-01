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
	got := Decide(Issue{Runnable: true, Admitted: true, Selected: true, TeamRun: "our-team", Slots: slots})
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

func TestAnOwnerAloneDefaultForAnOpeningPullRequestIsTheArchitectsAcceptanceOfIt(t *testing.T) {
	t.Parallel()
	got := DefaultGraph([]Role{{Name: "reviewer", Type: "review"}}, true, true)
	want := []Task{{ID: "acceptance", Role: Role{Name: "acceptance", Agent: "owner"}, MergeOpeningPull: true}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("owner-alone tasks for an opening pull request = %+v, want the architect's acceptance, which merges it", got)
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
	got := Decide(Issue{Runnable: true, Admitted: true, Selected: true, Slots: slots})
	want := []Action{{Kind: Launch, Task: "merger-for-A"}, {Kind: Launch, Task: "retro-for-A"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("generated decisions = %+v, want starts for the canonical merger and retro only", got)
	}
}

func TestAHeldRetroKeepsAnOrdinaryCloseAndReleasesACancelledGrant(t *testing.T) {
	t.Parallel()
	issue := Issue{Closed: true, TeamRun: "owner", Slots: []Slot{
		{Key: "retro-for-A", Role: "retro", TeamRun: "owner", Attempt: "retro-run", LaunchReady: true},
	}}
	want := []Action{{Kind: Launch, Task: "retro-for-A", Attempt: "retro-run"}}
	if got := Decide(issue); !reflect.DeepEqual(got, want) {
		t.Fatalf("ordinary close decisions = %+v, want %+v", got, want)
	}
	issue.Slots[0].Releasing = true
	want[0].Kind = Release
	if got := Decide(issue); !reflect.DeepEqual(got, want) {
		t.Fatalf("fold decisions = %+v, want %+v", got, want)
	}
	issue.Closed, issue.Runnable, issue.Admitted, issue.Selected = false, true, true, true
	if got := Decide(issue); !reflect.DeepEqual(got, want) {
		t.Fatalf("reopened issue's decisions = %+v, want %+v for the still-selected cancelled grant", got, want)
	}
}

// TestAnOpenProductionCheckKeepsItsCheckerThroughTheClose: a closed issue keeps its slot whose claim
// works an open production check, beside a retro's, and starts nothing on it that Dispatch has not readied
// for a launch; it releases every other own slot. A stop, a cancel, a release under way or the check's close
// releases the checker's slot, and an open issue decides on it as on any other slot.
func TestAnOpenProductionCheckKeepsItsCheckerThroughTheClose(t *testing.T) {
	t.Parallel()
	checker := Slot{Key: "test", Role: "tester", TeamRun: "ours", Attempt: "t", Checking: true}
	builder := Slot{Key: "build", Role: "implementer", TeamRun: "ours", Attempt: "b", LaunchReady: true}
	retro := Slot{Key: "retro-for-A", Role: "retro", TeamRun: "ours", Attempt: "r", LaunchReady: true}
	with := func(slot Slot, change func(*Slot)) Slot {
		change(&slot)
		return slot
	}
	closed := Issue{Closed: true, Selected: true, TeamRun: "ours"}
	releaseChecker := []Action{{Kind: Release, Task: "test", Attempt: "t"}}
	for _, tc := range []struct {
		name  string
		issue Issue
		slots []Slot
		want  []Action
	}{
		{"the checker is kept and the rest released", closed, []Slot{checker, builder}, []Action{{Kind: Release, Task: "build", Attempt: "b"}}},
		{"a retro is kept and started beside the checker", closed, []Slot{retro, checker}, []Action{{Kind: Launch, Task: "retro-for-A", Attempt: "r"}}},
		{"the check's close releases the checker", closed, []Slot{with(checker, func(s *Slot) { s.Checking = false })}, releaseChecker},
		{"a stop releases the checker", Issue{Closed: true, Stopped: true, Selected: true, TeamRun: "ours"}, []Slot{checker}, releaseChecker},
		{"a cancel releases the checker", closed, []Slot{with(checker, func(s *Slot) { s.Cancelled = true })}, releaseChecker},
		{"a release under way releases the checker", closed, []Slot{with(checker, func(s *Slot) { s.Releasing = true })}, releaseChecker},
		{"another team's checker is not ours to keep or release", closed, []Slot{with(checker, func(s *Slot) { s.TeamRun = "theirs" })}, nil},
		{"an open issue starts the checker as any slot", Issue{Runnable: true, Admitted: true, Selected: true, TeamRun: "ours"},
			[]Slot{with(checker, func(s *Slot) { s.LaunchReady = true })}, []Action{{Kind: Launch, Task: "test", Attempt: "t"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			issue := tc.issue
			issue.Slots = tc.slots
			if got := Decide(issue); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("decisions = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// TestAClosedIssueStartsItsCheckerAgainWhileDispatchReadiesItsLaunch: Dispatch readies the launch of a closed
// issue's non-retro slot only for the current, unreported attempt of a production check that is still open
// (Main's ruling on INFRA-10393, option B). Decide then starts the issue's own checking slot again, as it starts
// a retro after the close. A slot ready for a take alone, a slot that is not checking, another team's slot, and
// a stopped, cancelled or released slot are not started so.
func TestAClosedIssueStartsItsCheckerAgainWhileDispatchReadiesItsLaunch(t *testing.T) {
	t.Parallel()
	checker := Slot{Key: "test", Role: "tester", TeamRun: "ours", Attempt: "t", LaunchReady: true, Checking: true}
	with := func(slot Slot, change func(*Slot)) Slot {
		change(&slot)
		return slot
	}
	closed := Issue{Closed: true, Selected: true, TeamRun: "ours"}
	startChecker := []Action{{Kind: Launch, Task: "test", Attempt: "t"}}
	releaseChecker := []Action{{Kind: Release, Task: "test", Attempt: "t"}}
	for _, tc := range []struct {
		name  string
		issue Issue
		slots []Slot
		want  []Action
	}{
		{"a checker whose launch Dispatch readies starts again", closed, []Slot{checker}, startChecker},
		{"a checker Dispatch has not readied for a launch stays as it is", closed,
			[]Slot{with(checker, func(s *Slot) { s.LaunchReady = false })}, nil},
		{"a checker ready for a take alone does not start", closed,
			[]Slot{with(checker, func(s *Slot) { s.LaunchReady, s.Ready = false, true })}, nil},
		{"a readied slot that is not checking is released", closed,
			[]Slot{with(checker, func(s *Slot) { s.Checking = false })}, releaseChecker},
		{"another team's readied checker is not ours to start", closed,
			[]Slot{with(checker, func(s *Slot) { s.TeamRun = "theirs" })}, nil},
		{"a stop releases a readied checker", Issue{Closed: true, Stopped: true, Selected: true, TeamRun: "ours"},
			[]Slot{checker}, releaseChecker},
		{"a cancel releases a readied checker", closed, []Slot{with(checker, func(s *Slot) { s.Cancelled = true })}, releaseChecker},
		{"a release under way releases a readied checker", closed,
			[]Slot{with(checker, func(s *Slot) { s.Releasing = true })}, releaseChecker},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			issue := tc.issue
			issue.Slots = tc.slots
			if got := Decide(issue); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("decisions = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// TestARetroAfterTheCloseKeepsItsWorkersSlotAndStartsNothingOnIt: a closed issue keeps its slot whose claim works
// an open retro after the close, also after the slot's check closed, and starts nothing on it, also when Dispatch
// readies its launch. A stop, a cancel or a release under way releases it, and the retro's end, which clears the
// flag, releases it.
func TestARetroAfterTheCloseKeepsItsWorkersSlotAndStartsNothingOnIt(t *testing.T) {
	t.Parallel()
	worker := Slot{Key: "test", Role: "tester", TeamRun: "ours", Attempt: "t", RetroWorker: true}
	with := func(slot Slot, change func(*Slot)) Slot {
		change(&slot)
		return slot
	}
	closed := Issue{Closed: true, Selected: true, TeamRun: "ours"}
	release := []Action{{Kind: Release, Task: "test", Attempt: "t"}}
	for _, tc := range []struct {
		name  string
		issue Issue
		slots []Slot
		want  []Action
	}{
		{"the retro's worker is kept", closed, []Slot{worker}, nil},
		{"a readied launch of the retro's worker does not start", closed, []Slot{with(worker, func(s *Slot) { s.LaunchReady, s.Ready = true, true })}, nil},
		{"the retro's end releases its worker", closed, []Slot{with(worker, func(s *Slot) { s.RetroWorker = false })}, release},
		{"a stop releases the retro's worker", Issue{Closed: true, Stopped: true, Selected: true, TeamRun: "ours"}, []Slot{worker}, release},
		{"a cancel releases the retro's worker", closed, []Slot{with(worker, func(s *Slot) { s.Cancelled = true })}, release},
		{"a release under way releases the retro's worker", closed, []Slot{with(worker, func(s *Slot) { s.Releasing = true })}, release},
		{"another team's slot is not ours to keep or release", closed, []Slot{with(worker, func(s *Slot) { s.TeamRun = "theirs" })}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			issue := tc.issue
			issue.Slots = tc.slots
			if got := Decide(issue); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("decisions = %+v, want %+v", got, tc.want)
			}
		})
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
