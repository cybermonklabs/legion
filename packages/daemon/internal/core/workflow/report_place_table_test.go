package workflow

import (
	"fmt"
	"reflect"
	"testing"
)

// Rule 9a: a report of the phase its task stands at is current only where it is of the task's
// active place and of the task's own current run there; a task that waits for its agent has none,
// whatever another task runs. Any other report of the task's phase, which phase alone or another
// task running its role would read as current, is refused 409 HANDOFF_NOT_CURRENT_STEP, unspent:
// nothing moves, no pass is counted, the state is as it was but for its effect id.
//
// The fault it catches is the core reading current by phase alone, at step by any task running the
// role: a's ended step-2 run's report is charged to the step 1 a stands at, which the copy's
// Faults/OtherPlaceReport.lean plants.

const (
	rpOther = "LEG-7/other"
	rpNext  = "LEG-7/next"
	rpNextZ = "LEG-7/next-2"
	rpQA    = "LEG-7/qa"
)

// rpLine is task a's `other next`: two steps of roles the deployment defines, which run as step.
func rpLine() []LineStep {
	return []LineStep{{Phase: StepPhase, Role: "other", Claim: rpOther}, {Phase: StepPhase, Role: "next", Claim: rpNext}}
}

// rpState is LEG-7 with task a running at place at of line, its own pull request open at h2, and
// runs (in the order putRun keeps); where withZ, task z also runs `next` at its own step 1, on the
// agent next-2, with its run of entry 2, so some task runs next at step.
func rpState(line []LineStep, at int64, withZ bool, runs ...Run) State {
	s := State{Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner,
		PullRequest: PullRequest{State: PullRequestOpen, Head: "h2"}, MovedAt: 100,
		Tasks: []Task{{ID: "a", Line: line, At: at, State: TaskRunning}}, Runs: runs}
	if withZ {
		s.Tasks = append(s.Tasks, Task{ID: "z", Line: []LineStep{{Phase: StepPhase, Role: "next", Claim: rpNextZ}}, At: 1,
			State: TaskRunning})
		s.Runs = append(s.Runs, olRun("z", 1, "next", rpNextZ, 2))
	}
	return s
}

// rpTesting is a's line of two testing steps: `other`, a role at testing, then the tester.
func rpTesting() []LineStep {
	return []LineStep{{Phase: Testing, Role: "other", Claim: rpOther}, {Phase: Testing, Role: Tester, Claim: cTester}}
}

// rpTwice is a's line of the tester's step twice.
func rpTwice() []LineStep {
	return []LineStep{{Phase: Testing, Role: Tester, Claim: cTester}, {Phase: Testing, Role: Tester, Claim: cTester}}
}

// rpTesterThenQA is a's line of the tester's test, then a test by the role qa.
func rpTesterThenQA() []LineStep {
	return []LineStep{{Phase: Testing, Role: Tester, Claim: cTester}, {Phase: Testing, Role: "qa", Claim: rpQA}}
}

// rpOtherOnly is a's line of one testing step, the role other's: the tester has no place on it.
func rpOtherOnly() []LineStep {
	return []LineStep{{Phase: Testing, Role: "other", Claim: rpOther}}
}

type rpCase struct {
	name   string
	start  State
	report Report
	// refused says the core refuses the report, with words naming the place a stands at in start;
	// else the core takes it, which leaves a at place at, in state, with pass.
	refused bool
	at      int64
	state   TaskState
	pass    int64
}

func rpCases() []rpCase {
	nextReport := func(verdict string) Report {
		return olReport("next-"+verdict, rpNext, "next", "a", 1, verdict, "next on a", 0)
	}
	testerReport := func(entry int64, verdict string) Report {
		r := olReport("tester-"+verdict, cTester, Tester, "a", entry, verdict, "tests on a", 0)
		r.Body = testBody
		return r
	}
	other := olRun("a", 1, "other", rpOther, 1)
	next := olRun("a", 2, "next", rpNext, 1)
	// noPlace is task a's one testing step, and task b's reviewer step, whose run of entry 1 on the
	// claim c recorded testing at its start: a's line gives the reviewer no place.
	noPlace := State{Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner,
		PullRequest: PullRequest{State: PullRequestOpen, Head: "h2"}, MovedAt: 100,
		Tasks: []Task{
			{ID: "a", Line: []LineStep{{Phase: Testing, Role: Tester, Claim: cTester}}, At: 1, State: TaskRunning},
			{ID: "b", Line: []LineStep{{Phase: Reviewing, Role: Reviewer, Claim: "c"}}, At: 1, State: TaskRunning},
		},
		Runs: []Run{{Task: "b", Place: 1, Role: Reviewer, Claim: "c", Entry: 1, Given: true, Phase: Testing}},
	}
	qa := olRun("a", 2, "qa", rpQA, 1)
	// testedOnce is a at its qa step 2, its tester's run of step 1 reported, its qa's run open.
	testedOnce := with(rpState(rpTesterThenQA(), 2, false, olRun("a", 1, Tester, cTester, 1), qa), func(s *State) {
		s.Rows = []Row{{Task: "a", Place: 1, Role: Tester, Claim: cTester, Commit: "h2", Verdict: VerdictPass, Completed: 90}}
	})
	qaPass := olReport("qa-pass", rpQA, "qa", "a", 1, VerdictPass, "qa on a", 0)
	noRunTester := olReport("tester-no-run", issueKey+"/x", Tester, "a", 0, VerdictPass, "tests on a", 0)
	// noBody is the same pass with no report body, which a task at place 0 (admitted) takes no
	// objection to: taken, it would spend its key and write a row at place 0.
	noBody := noRunTester
	noRunTester.Body = testBody
	return []rpCase{
		{
			name:    "a's ended step-2 run's fail while a stands at step 1 and z runs next: refused, unspent",
			start:   rpState(rpLine(), 1, true, other, next),
			report:  nextReport(VerdictFail),
			refused: true,
		},
		{
			name:    "its pass alike",
			start:   rpState(rpLine(), 1, true, other, next),
			report:  nextReport(VerdictPass),
			refused: true,
		},
		{
			name:    "with no task running next: refused, unspent, not taken as a report of a phase it left",
			start:   rpState(rpLine(), 1, false, other, next),
			report:  nextReport(VerdictFail),
			refused: true,
		},
		{
			name:    "two testing places: the tester's fail of step 2 while a stands at step 1: refused, unspent",
			start:   rpState(rpTesting(), 1, false, other, olRun("a", 2, Tester, cTester, 1)),
			report:  testerReport(1, VerdictFail),
			refused: true,
		},
		{
			name: "the tester's step twice: a report of the step-1 run behind the step-2 run, at the pull request's head: refused",
			start: rpState(rpTwice(), 2, false, olRun("a", 1, Tester, cTester, 1),
				olRun("a", 2, Tester, cTester, 2)),
			report:  testerReport(1, VerdictPass),
			refused: true,
		},
		{
			name:    "a role a's line gives no place, whose run recorded a's phase: refused, unspent",
			start:   noPlace,
			report:  olReport("reviewer-pass", "c", Reviewer, "a", 1, VerdictPass, "reviewed", 0),
			refused: true,
		},
		{
			// Read as current, the report completes the tester's row and moves a from the qa step,
			// whose row no report completed.
			name:    "the tester's report again of its own run at step 1 while a stands at its qa step 2: refused, unspent",
			start:   testedOnce,
			report:  testerReport(1, VerdictPass),
			refused: true,
		},
		{
			// A role a's line gives no place, on a claim that runs no run.
			name:    "a tester's pass on a claim with no run, the tester no role of a's line: refused, unspent",
			start:   rpState(rpOtherOnly(), 1, false, olRun("a", 1, "other", rpOther, 1)),
			report:  noRunTester,
			refused: true,
		},
		{
			name:   "control: the qa's own pass of the step a stands at ends a at its last step",
			start:  testedOnce,
			report: qaPass,
			at:     2, state: TaskDone,
		},
		{
			name:   "control: the other role's own fail of the step a stands at runs it again",
			start:  rpState(rpOtherOnly(), 1, false, olRun("a", 1, "other", rpOther, 1)),
			report: olReport("other-fail", rpOther, "other", "a", 1, VerdictFail, "other fails a", 0),
			at:     1, state: TaskRunning, pass: 1,
		},
		{
			// A running task whose place a later plan version took off its line stands at place 0, at no
			// place of its line: rule 9a does not read it, and the rules after it answer as before.
			name:    "control: a at place 0, a tester's pass from a claim with no run: outside rule 9a",
			start:   rpState(rpOtherOnly(), 0, false, olRun("a", 1, "other", rpOther, 1)),
			report:  noBody,
			refused: false, at: 0, state: TaskRunning,
		},
		{
			// a's start there waits for its agent, so a has no current run at its place, whatever z runs.
			name:    "a waits for its agent at step 2 while z runs next: the report of a's run there is refused, unspent",
			start:   with(rpState(rpLine(), 2, true, next), func(s *State) { s.Tasks[0].Wait = WaitAgent }),
			report:  nextReport(VerdictFail),
			refused: true,
		},
		{
			name: "a waits for its agent at the tester's place: the tester's report of its run there is refused, unspent",
			start: with(rpState(rpTesting(), 2, false, other, olRun("a", 2, Tester, cTester, 1)),
				func(s *State) { s.Tasks[0].Wait = WaitAgent }),
			report:  testerReport(1, VerdictFail),
			refused: true,
		},
		{
			// A fail at a step with no step of the type implementation before it runs that step again.
			name:   "control: a at step 2, the reporter's run open, z running next: its fail runs step 2 again",
			start:  rpState(rpLine(), 2, true, next),
			report: nextReport(VerdictFail),
			at:     2, state: TaskRunning, pass: 1,
		},
		{
			name:   "control: its pass ends a at its last step",
			start:  rpState(rpLine(), 2, true, next),
			report: nextReport(VerdictPass),
			at:     2, state: TaskDone,
		},
		{
			name:   "control: the tester's fail of the step a stands at, of two testing places",
			start:  rpState(rpTesting(), 2, false, other, olRun("a", 2, Tester, cTester, 1)),
			report: testerReport(1, VerdictFail),
			at:     2, state: TaskRunning, pass: 1,
		},
		{
			// Rule 8c: a report behind its role's entry at the pull request's head answers for the
			// entry that stands, where that entry is of the same place.
			name: "control: a report of the run behind the step's current run, at the same place, answers for it",
			start: rpState(rpTwice(), 2, false, olRun("a", 2, Tester, cTester, 1),
				olRun("a", 2, Tester, cTester, 2)),
			report: testerReport(1, VerdictPass),
			at:     2, state: TaskDone,
		},
	}
}

func TestReportPlaceTable(t *testing.T) {
	t.Parallel()
	for _, c := range rpCases() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			given := clone(c.start)
			got, effects := Step(c.start, NewReport(200, c.report))
			if !reflect.DeepEqual(c.start, given) {
				t.Fatalf("the report changed the state Step was given")
			}
			if c.refused {
				want := []Effect{refuse(c.start.LastEffect+1, 409, "HANDOFF_NOT_CURRENT_STEP", fmt.Sprintf(
					"the %s's completion is not of the run of step %d of task a of LEG-7, where the task stands; this completion changed nothing: "+
						"end this turn without completing; the daemon sends you any next task itself",
					c.report.Role, taskIn(t, c.start, "a").At))}
				if !reflect.DeepEqual(effects, want) {
					t.Errorf("the report emitted %q, want %q:\n%s", olKinds(effects), olKinds(want), encoded(effects))
				}
				whole := with(c.start, func(w *State) { w.LastEffect++ })
				if !reflect.DeepEqual(got, whole) {
					t.Errorf("the refusal left the state\n%s\nwant it as it was but for its effect id, the key unspent\n%s", encoded(got), encoded(whole))
				}
				return
			}
			for _, e := range effects {
				if e.Kind == EffectRefuse {
					t.Fatalf("the report was refused %s %q, want it taken", e.Refuse.Code, e.Refuse.Words)
				}
			}
			if x := taskIn(t, got, "a"); x.At != c.at || x.State != c.state || x.Pass != c.pass {
				t.Errorf("task a after the report is %s at place %d, pass %d; want %s at place %d, pass %d",
					x.State, x.At, x.Pass, c.state, c.at, c.pass)
			}
		})
	}
}

func TestRepeatedRoleReturnUsesReportingPlace(t *testing.T) {
	t.Parallel()
	const coder = "LEG-7/coder"
	line := []LineStep{
		{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true},
		{Phase: Testing, Role: Tester, Claim: cTester, Attests: true},
		{Phase: StepPhase, Role: "coder", Claim: coder, Implements: true},
		{Phase: Testing, Role: Tester, Claim: cTester, Attests: true},
		{Phase: Reviewing, Role: Reviewer, Attests: true},
		{Phase: Accepting, Role: Architect},
	}
	for _, tc := range []struct {
		name    string
		place   int64
		entry   int64
		target  int64
		want    int64
		refusal string
	}{
		{name: "the second tester defaults to the last implementation", place: 4, entry: 2, want: 3},
		{name: "the second tester may return to step 3", place: 4, entry: 2, target: 3, want: 3},
		{name: "the first tester may not return to step 3", place: 2, entry: 1, target: 3, want: 2, refusal: "RETURN_REFUSED"},
		{name: "the first tester cannot complete the second tester's run", place: 4, entry: 1, target: 3, want: 4, refusal: "HANDOFF_NOT_CURRENT_STEP"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runs := []Run{olRun("a", 2, Tester, cTester, 1)}
			if tc.place == 4 {
				runs = append(runs, olRun("a", 4, Tester, cTester, 2))
			}
			start := rpState(line, tc.place, false, runs...)
			r := olReport("failed", cTester, Tester, "a", tc.entry, VerdictFail, "test failed", tc.target)
			r.Body = testBody
			got, effects := Step(start, NewReport(200, r))
			refusal := ""
			for _, e := range effects {
				if e.Kind == EffectRefuse {
					refusal = e.Refuse.Code
				}
			}
			if task := taskIn(t, got, "a"); task.At != tc.want || refusal != tc.refusal {
				t.Fatalf("report left task at %d with refusal %q, want %d with %q", task.At, refusal, tc.want, tc.refusal)
			}
		})
	}
	t.Run("a late report reads the run it was sent from", func(t *testing.T) {
		t.Parallel()
		first := olRun("a", 2, Tester, cTester, 1)
		second := olRun("a", 4, Tester, cTester, 2)
		start := rpState(line, 5, false, first, second)
		r := olReport("late", cTester, Tester, "a", second.Entry, VerdictFail, "test failed", 3)
		if site, ok := ReportSiteOf(start, r); !ok || !site.Ran || site.Place != 4 || site.Entry != second {
			t.Fatalf("late step 4 report read %+v (found %t), want step 4 and its run", site, ok)
		}
	})
}

func TestOnlyTheStandingStepsWorkerCanMoveARepeatedRole(t *testing.T) {
	t.Parallel()
	const role = "checker"
	first := olRun("a", 2, role, "LEG-7/checker", 1)
	second := olRun("a", 3, role, "LEG-7/checker-2", 2)
	line := []LineStep{
		{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true},
		{Phase: StepPhase, Role: role, Claim: first.Claim},
		{Phase: StepPhase, Role: role, Claim: second.Claim},
		{Phase: StepPhase, Role: "linter", Claim: "LEG-7/linter"},
	}
	for _, tc := range []struct {
		name string
		run  Run
		want int64
	}{
		{name: "earlier worker leaves task at step 3", run: first, want: 3},
		{name: "standing worker moves task to step 4", run: second, want: 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := rpState(line, 3, false, first, second)
			start.Rows = []Row{{Task: "a", Place: 2, Role: role, Claim: first.Claim,
				Commit: "h2", Verdict: VerdictPass, Completed: 90}}
			report := olReport("checker-pass", tc.run.Claim, role, "a", tc.run.Entry, VerdictPass, "checks passed", 0)
			got, _ := Step(start, NewReport(200, report))
			if task := taskIn(t, got, "a"); task.At != tc.want {
				t.Fatalf("completion from step %d moved task to step %d, want step %d", tc.run.Place, task.At, tc.want)
			}
		})
	}
}

func TestCurrentReportAtPlaceZeroValidatesReturnFromItsRun(t *testing.T) {
	t.Parallel()

	// At place 0 the task stands at Admitted, the phase the reporting run recorded.
	run := olRun("a", 2, "next", rpNext, 1)
	run.Phase = Admitted
	start := rpState(rpLine(), 0, false, run)
	report := olReport("next-fail", rpNext, "next", "a", 1, VerdictFail, "next failed", 1)
	got, effects := Step(start, NewReport(200, report))
	if len(effects) != 0 {
		t.Fatalf("report from step 2 returning to step 1 emitted %s, want no effects", encoded(effects))
	}
	want := with(start, func(s *State) {
		s.Applied = []Applied{{Key: "next-fail"}}
		s.MovedAt = 200
		s.Rows = []Row{{Task: "a", Place: 2, Role: "next", Claim: rpNext, Commit: "h2",
			Verdict: VerdictFail, Summary: "next failed", Completed: 200}}
	})
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("accepted report left state %s, want it recorded at step 2 without moving the task: %s", encoded(got), encoded(want))
	}

	report.ReturnTo = 2
	got, effects = Step(start, NewReport(200, report))
	if len(effects) != 1 || effects[0].Kind != EffectRefuse || effects[0].Refuse.Code != "RETURN_REFUSED" {
		t.Fatalf("return to the reporting place emitted %s, want RETURN_REFUSED", encoded(effects))
	}
	if want := spent(start, 1, report); !reflect.DeepEqual(got, want) {
		t.Fatalf("refused report left state %s, want it spent without a row or move: %s", encoded(got), encoded(want))
	}
}

// An issue with no plan rows walks one task of id "" on today's line; rule 9a refuses there too,
// and its words name the issue, not a task. The reviewer, no role of that line, passes the task at
// its tester's step 3 from a claim that runs no run; read by its phase alone, it would move the
// task on.
func TestReportPlaceRefusesOnAnIssueWithNoPlanRows(t *testing.T) {
	t.Parallel()
	line := []LineStep{{Phase: Planning, Role: Planner, Claim: "LEG-7/planner"},
		{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true},
		{Phase: Testing, Role: Tester, Claim: cTester}}
	start := State{Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner,
		PullRequest: PullRequest{State: PullRequestOpen, Head: "h2"}, MovedAt: 100,
		Tasks: []Task{{ID: "", Line: line, At: 3, State: TaskRunning}},
		Runs:  []Run{{Place: 3, Role: Tester, Claim: cTester, Entry: 1, Given: true}}}
	report := Report{Key: "reviewer-no-run", Claim: "LEG-7/reviewer", Role: Reviewer, Generation: 3, Serving: 3,
		Commit: "h2", Verdict: VerdictPass, Summary: "reviewed"}
	got, effects := Step(start, NewReport(200, report))
	want := []Effect{refuse(1, 409, "HANDOFF_NOT_CURRENT_STEP", "the reviewer's completion is not of the run of step 3 of LEG-7, "+
		"where the task stands; this completion changed nothing: end this turn without completing; the daemon sends you any next task itself")}
	if !reflect.DeepEqual(effects, want) {
		t.Fatalf("the reviewer's pass emitted %q, want %q:\n%s", olKinds(effects), olKinds(want), encoded(effects))
	}
	if whole := with(start, func(w *State) { w.LastEffect++ }); !reflect.DeepEqual(got, whole) {
		t.Fatalf("the refusal left the state\n%s\nwant it as it was but for its effect id\n%s", encoded(got), encoded(whole))
	}
}

// At a retro place rule 9a's words name the retro, as the return refusal does, not the line's
// number: task a stands at its retro, place 2, and a tester, no role of its line, passes from a
// claim that runs no run, so the report reads a's phase.
func TestReportPlaceNamesTheRetroItRefusesAt(t *testing.T) {
	t.Parallel()
	line := []LineStep{{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true},
		{Phase: Retro, Role: Implementer, Claim: cImplementer}}
	start := State{Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner,
		PullRequest: PullRequest{State: PullRequestOpen, Head: "h2"}, MovedAt: 100,
		Tasks: []Task{{ID: "a", Line: line, At: 2, State: TaskRunning}, {ID: "b", Line: line, At: 1, State: TaskRunning}},
		Runs:  []Run{olRun("a", 2, Implementer, cImplementer, 1)}}
	report := Report{Key: "tester-at-retro", Claim: "LEG-7/x", Role: Tester, Task: "a", Generation: 3, Serving: 3,
		Commit: "h2", Verdict: VerdictPass, Summary: "tests on a"}
	got, effects := Step(start, NewReport(200, report))
	want := []Effect{refuse(1, 409, "HANDOFF_NOT_CURRENT_STEP", "the tester's completion is not of the run of the retro of task a of LEG-7, "+
		"where the task stands; this completion changed nothing: end this turn without completing; the daemon sends you any next task itself")}
	if !reflect.DeepEqual(effects, want) {
		t.Fatalf("the tester's pass at a's retro emitted %q, want %q:\n%s", olKinds(effects), olKinds(want), encoded(effects))
	}
	if whole := with(start, func(w *State) { w.LastEffect++ }); !reflect.DeepEqual(got, whole) {
		t.Fatalf("the refusal left the state\n%s\nwant it as it was but for its effect id\n%s", encoded(got), encoded(whole))
	}
}
