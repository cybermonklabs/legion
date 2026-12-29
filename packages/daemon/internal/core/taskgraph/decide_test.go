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

func TestConfirmedChecksReturnOnlyTheNamedContributor(t *testing.T) {
	t.Parallel()
	for _, order := range [][]string{{"T", "R"}, {"R", "T"}} {
		t.Run(order[0]+" first", func(t *testing.T) {
			first, last := order[0], order[1]
			attempts := []ReturnAttempt{
				{ID: "a1", Task: "A"},
				{ID: "b1", Task: "B"},
				{ID: "j1", Task: "J"},
				{ID: first, Receipt: first + "-finding", Decision: "fail",
					Attested: []string{"a1", "b1", "j1"}, FailedTasks: []string{"A"}},
				{ID: last, Attested: []string{"a1", "b1", "j1"}},
			}
			issue := Issue{
				Runnable: true, Admitted: true, Approved: true, Selected: true, TeamRun: "ours",
				Slots: []Slot{
					{Key: "A", Attempt: "a1", TeamRun: "ours"},
					{Key: "B", Attempt: "b1", TeamRun: "ours"},
					{Key: "J", Attempt: "j1", TeamRun: "ours"},
				},
				ReturnAttempts: attempts,
				FailureRounds:  []FailureRound{{ID: "round", Members: order}},
			}
			if got := Decide(issue); len(got) != 0 {
				t.Fatalf("one checker still owes a report, got %+v", got)
			}
			attempts[4].Receipt, attempts[4].Decision = last+"-finding", "fail"
			attempts[4].FailedTasks = []string{"A"}
			want := []Action{{Kind: Retry, Task: "A", Attempt: "a1", Return: &ReturnBasis{
				Round: "round", Reports: []string{"R-finding", "T-finding"},
			}}}
			if got := Decide(issue); !reflect.DeepEqual(got, want) {
				t.Fatalf("two findings naming only A, got %+v, want %+v", got, want)
			}
			issue.Slots[0].TeamRun = "other"
			if got := Decide(issue); len(got) != 0 {
				t.Fatalf("another team owns A, got %+v", got)
			}
			issue.Slots[0].TeamRun = "ours"
			attempts[0].Delivered = true
			if got := Decide(issue); len(got) != 0 {
				t.Fatalf("already delivered A, got %+v", got)
			}
			attempts[0].Delivered = false
			issue.Slots[0].Attempt = "a2"
			if got := Decide(issue); len(got) != 0 {
				t.Fatalf("A already has its replacement, got %+v", got)
			}
		})
	}
}

func TestCIFailureUsesTheBoundProducer(t *testing.T) {
	t.Parallel()
	issue := Issue{
		Runnable: true, Admitted: true, Approved: true, Selected: true, TeamRun: "ours",
		Slots: []Slot{
			{Key: "A", Attempt: "a1", TeamRun: "ours"},
			{Key: "B", Attempt: "b1", TeamRun: "ours"},
		},
		LiveCI:        []string{"b1"},
		FailureRounds: []FailureRound{{ID: "unrelated", Members: []string{"R"}}},
	}
	if got, want := Decide(issue), []Action{{Kind: NotifyCI, Task: "B", Attempt: "b1"}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("live failed CI on B = %+v, want %+v", got, want)
	}
	issue.LiveCI, issue.FailedCI = nil, []string{"b1"}
	if got, want := Decide(issue), []Action{{Kind: Retry, Task: "B", Attempt: "b1", Return: &ReturnBasis{CI: true}}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("failed CI on reported B = %+v, want %+v", got, want)
	}
	issue.ReturnAttempts = []ReturnAttempt{
		{ID: "b1", Receipt: "producer", Decision: "pass"},
		{ID: "test", Receipt: "tester", Decision: "fail", FailedInputs: []string{"a1"}},
		{ID: "review"}, {ID: "a1"},
	}
	issue.FailureRounds = []FailureRound{{
		ID: "frozen", Members: []string{"b1", "test", "review"}, Failed: []string{"a1"},
		CITargets: []string{"b1"},
	}}
	want := []Action{{Kind: Retry, Task: "B", Attempt: "b1", Return: &ReturnBasis{
		Round: "frozen", Reports: []string{"producer", "tester"}, CI: true,
	}}}
	if got := Decide(issue); !reflect.DeepEqual(got, want) {
		t.Fatalf("the CI repair starts beside the owed reviewer while the manual return waits: got %+v, want %+v", got, want)
	}
	issue.FailureRounds[0].CITargets = nil
	issue.Slots[1].Attempt = "b2"
	if got := Decide(issue); len(got) != 0 {
		t.Fatalf("B already has its CI repair, got %+v", got)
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
	got := Decide(Issue{Runnable: true, Admitted: true, Selected: true, Slots: slots})
	want := []Action{{Kind: Launch, Task: "merger-for-A"}, {Kind: Launch, Task: "retro-for-A"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("generated decisions = %+v, want starts for the canonical merger and retro only", got)
	}
}

func TestAHeldRetroLaunchesAfterItsExactJoinedInputIsDelivered(t *testing.T) {
	t.Parallel()
	issue := Issue{Runnable: true, Admitted: true, Selected: true, TeamRun: "owner", Attempts: map[string]AttemptState{
		"J": {Found: true, PassStands: true},
		"T": {Found: true, PassStands: true},
		"R": {Found: true, PassStands: true},
		"retro-run": {
			Found: true, Current: true, Inputs: []Input{{Attempt: "R"}, {Attempt: "J"}, {Attempt: "T"}},
		},
	}}
	facts := &Scheduling{HeldDependencyMatch: true, DependenciesStand: true, InputGraphComplete: true, ResultAttempt: "retro-run",
		Generated: &GeneratedDuty{Duty: "retro", Source: "J", CurrentPull: true},
		Inputs:    []InputFact{{Attempt: "J"}, {Attempt: "T"}, {Attempt: "R"}},
	}
	issue.Slots = []Slot{{Key: "retro-for-J", Role: "retro", TeamRun: "owner", Attempt: "retro-run", Scheduling: facts}}
	want := []Action{{Kind: Launch, Task: "retro-for-J", Attempt: "retro-run"}}
	if got := Decide(issue); !reflect.DeepEqual(got, want) {
		t.Fatalf("unmerged joined input gave decisions %+v, want the held launch %+v", got, want)
	}

	issue.Attempts["J"] = AttemptState{Found: true, Delivered: true}
	facts.Generated.CurrentPull = false
	facts.Inputs = []InputFact{{Attempt: "J"}}
	for _, active := range []bool{false, true} {
		held := issue.Attempts["retro-run"]
		held.LatestActive = active
		issue.Attempts["retro-run"] = held
		if got := Decide(issue); !reflect.DeepEqual(got, want) {
			t.Errorf("delivered joined input (launch active %t) gave decisions %+v, want the same held launch %+v", active, got, want)
		}
	}
	facts.HeldDependencyMatch = false
	held := issue.Attempts["retro-run"]
	held.LatestActive = true
	issue.Attempts["retro-run"] = held
	if got := Decide(issue); len(got) != 0 {
		t.Fatalf("changed held dependencies gave decisions %+v, want no launch", got)
	}
	facts.HeldDependencyMatch = true
	held.Inputs = []Input{{Attempt: "another-J"}, {Attempt: "T"}, {Attempt: "R"}}
	issue.Attempts["retro-run"] = held
	if got := Decide(issue); len(got) != 0 {
		t.Fatalf("another joined input gave decisions %+v, want no launch", got)
	}
	issue.Stopped = true
	want[0].Kind = Release
	if got := Decide(issue); !reflect.DeepEqual(got, want) {
		t.Fatalf("stopped issue gave decisions %+v, want release %+v", got, want)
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

func TestStructuredInputsChooseTheJoinAndGeneratedRoles(t *testing.T) {
	t.Parallel()
	inputs := func(ids ...string) *Scheduling {
		facts := &Scheduling{DependenciesStand: true, HeldDependencyMatch: true, InputGraphComplete: true}
		for _, id := range ids {
			facts.Inputs = append(facts.Inputs, InputFact{Attempt: id})
		}
		return facts
	}
	standing := func(task string) AttemptState {
		return AttemptState{TaskKey: task, Found: true, Current: true, Reported: true, PassStands: true}
	}
	take := func(task string) Action { return Action{Kind: Launch, Task: task, Take: true} }
	issue := Issue{Runnable: true, Admitted: true, Selected: true, TeamRun: "team",
		Attempts: map[string]AttemptState{"a": standing("A")},
		Slots: []Slot{
			{Key: "J", Role: "joiner", Ready: true, Scheduling: inputs("a", "b")},
			{Key: "T", Role: "tester", Scheduling: inputs("j")},
			{Key: "R", Role: "reviewer", Scheduling: inputs("j")},
		},
	}
	check := func(label string, want ...Action) {
		t.Helper()
		if got := Decide(issue); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: got %+v, want %+v", label, got, want)
		}
	}
	check("an asserted ready flag cannot substitute for missing B")
	issue.Attempts["b"] = standing("B")
	issue.Slots[0].Ready = false
	check("exact results of A and B are enough to choose J", take("J"))
	j := issue.Slots[0].Scheduling
	j.ResultAttempt = "j"
	issue.Attempts["j"] = standing("J")
	check("J's result releases both checks", take("T"), take("R"))
	for _, role := range []string{"merger", "retro"} {
		facts := inputs("j", "t", "r")
		facts.Inputs[1].Independent = true
		facts.Inputs[2].Independent = true
		facts.Generated = &GeneratedDuty{Duty: role, Source: "j", CurrentPull: true,
			MergeChecksStand: true, IndependentRequired: []string{"A", "B"}}
		issue.Slots = append(issue.Slots, Slot{Key: role, Role: role, Scheduling: facts})
	}
	test := standing("T")
	test.Independent = []string{"A"}
	issue.Attempts["t"] = test
	issue.Slots[1].Scheduling.ResultAttempt = "t"
	check("one owed independent check still holds both generated duties", take("R"))
	review := standing("R")
	review.Independent = []string{"B"}
	issue.Attempts["r"] = review
	issue.Slots[2].Scheduling.ResultAttempt = "r"
	check("both checks stand for the same source and independent inputs", take("merger"), take("retro"))
	issue.Slots[3].Scheduling.Generated.MergeChecksStand = false
	check("an applicable failure holds the merger", take("retro"))
}
