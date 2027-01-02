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

func TestSelectDefaultOnlyForAnAdmittedIssueWithoutAPlan(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		issue Issue
		want  []Action
	}{
		{name: "no plan", issue: Issue{Runnable: true, Admitted: true}, want: []Action{{Kind: SelectDefault}}},
		{name: "custom plan", issue: Issue{Runnable: true, Admitted: true, Selected: true,
			Slots: []Slot{{Key: "build", Role: "implementer", Ready: true}, {Key: "check", Role: "checker"}}},
			want: []Action{{Kind: Launch, Task: "build"}}},
		{name: "admission pending", issue: Issue{Runnable: true}},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := Decide(row.issue); !reflect.DeepEqual(got, row.want) {
				t.Fatalf("the task decisions are %+v, want %+v", got, row.want)
			}
		})
	}
}

func TestAPlanAnotherTeamReleasedIsTakenBeforeDefaultOrUnheldWork(t *testing.T) {
	t.Parallel()
	unheld := Slot{Key: "build", Role: "implementer", Ready: true}
	held := Slot{Key: "check", Role: "tester", TeamRun: "ours", Attempt: "held", LaunchReady: true}
	for _, row := range []struct {
		name  string
		issue Issue
		want  []Action
	}{
		{name: "released without a plan", issue: Issue{Runnable: true, Admitted: true, TeamRun: "ours", PlanLeftByOther: true},
			want: []Action{{Kind: TakePlan}}},
		{name: "released with a plan", issue: Issue{Runnable: true, Admitted: true, Selected: true, TeamRun: "ours", PlanLeftByOther: true,
			Slots: []Slot{unheld, held}}, want: []Action{{Kind: TakePlan}, {Kind: Launch, Task: "check", Attempt: "held"}}},
		{name: "a saved take granted before a plan", issue: Issue{Runnable: true, Admitted: true, TeamRun: "ours", PlanTakeSaved: true},
			want: []Action{{Kind: TakePlan}, {Kind: SelectDefault}}},
		{name: "a saved take while another team holds the plan", issue: Issue{Runnable: true, Admitted: true, Selected: true, TeamRun: "ours",
			PlanTakeSaved: true, PlanHeldByOther: true}, want: []Action{{Kind: TakePlan}}},
		{name: "released before admission", issue: Issue{Runnable: true, TeamRun: "ours", PlanLeftByOther: true}},
		{name: "released on a stopped issue", issue: Issue{Stopped: true, Admitted: true, TeamRun: "ours", PlanLeftByOther: true}},
		{name: "held by another team's run with a plan", issue: Issue{Runnable: true, Admitted: true, Selected: true, TeamRun: "ours",
			PlanHeldByOther: true, Slots: []Slot{unheld, held}}, want: []Action{{Kind: Launch, Task: "check", Attempt: "held"}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := Decide(row.issue); !reflect.DeepEqual(got, row.want) {
				t.Fatalf("the task decisions are %+v, want %+v", got, row.want)
			}
		})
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

// TestARetroAfterTheCloseKeepsItsWorkersSlotAndStartsNothingOnIt: a closed issue keeps its slot whose claim works
// an open retro after the close, and starts nothing on it, also when Dispatch readies its launch. A stop, a cancel
// or a release under way releases it, and the retro's end, which clears the flag, releases it.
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

func TestAPlanWithEveryTaskCancelledClosesOnlyAfterItsUnfinishedWorkEnds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		work []TaskSettlement
		want []Action
	}{
		{"no work is left", nil, []Action{{Kind: RequestClose}}},
		{"a merger still works", []TaskSettlement{{}}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			issue := Issue{Runnable: true, Admitted: true, Selected: true, AllTasksCancelled: true, SelectedWork: tc.work}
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

func TestGroupedReturnUsesEveryConfirmedResultAndNamesTheFailedInput(t *testing.T) {
	t.Parallel()
	round := FailureRound{ID: "joined-head", Members: []string{"tester", "reviewer", "passing"},
		Failed: []string{"a"}, Reports: []string{"test-finding", "review-finding", "pass"}}
	issue := Issue{Runnable: true, Admitted: true, Selected: true, TeamRun: "holder",
		Slots:         []Slot{{Key: "A", Attempt: "a", TeamRun: "holder"}, {Key: "B", Attempt: "b", TeamRun: "holder"}},
		FailureRounds: []FailureRound{round},
		FailureAttempts: map[string]FailureAttempt{
			"a":        {Current: true, Receipt: "a-result", Decision: "pass"},
			"b":        {Current: true, Receipt: "b-result", Decision: "pass"},
			"reviewer": {Receipt: "review-finding", Decision: "fail", Failed: []string{"a"}},
			"passing":  {Receipt: "pass", Decision: "pass"},
			"old-test": {Receipt: "old-finding", Decision: "fail", Failed: []string{"a"}},
		},
	}
	issue.FailureAttempts["tester"] = FailureAttempt{Receipt: "test-finding", Decision: "waiting"}
	if got := Decide(issue); len(got) != 0 {
		t.Fatalf("decisions before the test check settles = %+v", got)
	}
	issue.FailureAttempts["tester"] = FailureAttempt{Receipt: "test-finding", Decision: "fail", Failed: []string{"a"}}
	want := []Action{{Kind: Return, Task: "A", Attempt: "a", Retry: &Retry{
		Round: round.ID, Findings: []string{"review-finding", "test-finding"},
	}}}
	if got := Decide(issue); !reflect.DeepEqual(got, want) {
		t.Fatalf("decisions with both findings = %+v, want %+v", got, want)
	}
	delete(issue.FailureAttempts, "reviewer")
	if got := Decide(issue); len(got) != 0 {
		t.Fatalf("decisions with only the tester's finding = %+v", got)
	}
	issue.FailureAttempts["reviewer"] = FailureAttempt{Receipt: "review-finding", Decision: "fail", Failed: []string{"a"}}
	issue.FailureRounds[0].Reports = []string{"pass", "review-finding", "test-finding"}
	if got := Decide(issue); !reflect.DeepEqual(got, want) {
		t.Fatalf("decisions in the reverse report order = %+v, want %+v", got, want)
	}
	issue.FailureRounds[0].Superseded = true
	if got := Decide(issue); len(got) != 0 {
		t.Fatalf("decisions after a round input is superseded = %+v", got)
	}
	issue.FailureRounds[0].Superseded = false
	a := issue.FailureAttempts["a"]
	a.Delivered = true
	issue.FailureAttempts["a"] = a
	if got := Decide(issue); len(got) != 0 {
		t.Fatalf("decisions after protected delivery = %+v", got)
	}
	a.Delivered = false
	issue.FailureAttempts["a"] = a
	issue.TeamRun = "other"
	if got := Decide(issue); len(got) != 0 {
		t.Fatalf("decisions for a different team = %+v", got)
	}
}

func TestCurrentCIFailureReturnsBeforeTheManualChecksSettle(t *testing.T) {
	t.Parallel()
	issue := Issue{Runnable: true, Admitted: true, Selected: true, TeamRun: "holder",
		Slots:         []Slot{{Key: "A", Attempt: "a", TeamRun: "holder"}},
		FailureRounds: []FailureRound{{ID: "round", Members: []string{"a", "reviewer"}, Failed: []string{"a"}, Reports: []string{"a-result"}}},
		FailureAttempts: map[string]FailureAttempt{
			"a":        {Current: true, Receipt: "a-result", Decision: "pass"},
			"reviewer": {},
		},
		CIFailures: map[string][]string{"a": {"build"}},
	}
	want := []Action{{Kind: Return, Task: "A", Attempt: "a", Retry: &Retry{Round: "round", CI: []string{"build"}}}}
	if got := Decide(issue); !reflect.DeepEqual(got, want) {
		t.Fatalf("decisions for the current job failure = %+v, want %+v", got, want)
	}
	issue.Slots[0].Attempt = "active-fix"
	issue.FailureAttempts["reviewer"] = FailureAttempt{Receipt: "review-finding", Decision: "fail", Failed: []string{"a"}}
	issue.FailureRounds[0].Reports = append(issue.FailureRounds[0].Reports, "review-finding")
	if got := Decide(issue); len(got) != 0 {
		t.Fatalf("decisions after the CI fix is current = %+v", got)
	}
}

func TestOverlappingFailureGroupsReturnEachNamedInputOnceAfterTheUnionSettles(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		w    FailureAttempt
		a, b []string
	}{
		{name: "W passes", w: FailureAttempt{Current: true, Receipt: "w-report", Decision: "pass"},
			a: []string{"t-report"}, b: []string{"r-report"}},
		{name: "W fails A and B", w: FailureAttempt{Current: true, Receipt: "w-report", Decision: "fail", Failed: []string{"a", "b"}},
			a: []string{"t-report", "w-report"}, b: []string{"r-report", "w-report"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			issue := Issue{Runnable: true, Admitted: true, Selected: true, TeamRun: "holder",
				Slots: []Slot{
					{Key: "A", Attempt: "a", TeamRun: "holder"},
					{Key: "B", Attempt: "b", TeamRun: "holder"},
					{Key: "C", Attempt: "c", TeamRun: "holder"},
				},
				FailureRounds: []FailureRound{{ID: "union", Members: []string{"t", "w", "r", "s"},
					Failed: []string{"a", "b"}, Reports: []string{"t-report", "r-report"}}},
				FailureAttempts: map[string]FailureAttempt{
					"a": {Current: true, Receipt: "a-report", Decision: "pass"},
					"b": {Current: true, Receipt: "b-report", Decision: "pass"},
					"c": {Current: true, Receipt: "c-report", Decision: "pass"},
					"t": {Current: true, Receipt: "t-report", Decision: "fail", Failed: []string{"a"}},
					"r": {Current: true, Receipt: "r-report", Decision: "fail", Failed: []string{"b"}},
					"w": {Current: true},
					"s": {Current: true},
				},
			}
			if got := Decide(issue); len(got) != 0 {
				t.Fatalf("decisions after T failed A and R failed B, while W and S are open = %+v, want none", got)
			}
			issue.FailureAttempts["w"] = tc.w
			issue.FailureRounds[0].Reports = append(issue.FailureRounds[0].Reports, "w-report")
			if got := Decide(issue); len(got) != 0 {
				t.Fatalf("decisions after W's report, while S is open = %+v, want none", got)
			}
			issue.FailureAttempts["s"] = FailureAttempt{Current: true, Receipt: "s-report", Decision: "pass"}
			issue.FailureRounds[0].Reports = append(issue.FailureRounds[0].Reports, "s-report")
			want := []Action{
				{Kind: Return, Task: "A", Attempt: "a", Retry: &Retry{Round: "union", Findings: tc.a}},
				{Kind: Return, Task: "B", Attempt: "b", Retry: &Retry{Round: "union", Findings: tc.b}},
			}
			if got := Decide(issue); !reflect.DeepEqual(got, want) {
				t.Fatalf("decisions after S settled the union = %+v, want returns of A and B only, with findings %v and %v respectively", got, tc.a, tc.b)
			}
		})
	}
}
