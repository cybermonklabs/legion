package workflow

import (
	"fmt"
	"reflect"
	"slices"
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

func TestReportPlaceReadsTheJoinedMembersOwnRunAndWait(t *testing.T) {
	t.Parallel()
	line := []LineStep{
		{Phase: StepPhase, Role: "next", Claim: rpNext},
		{Phase: StepPhase, Role: "other", Claim: rpOther},
		{Phase: StepPhase, Role: "next", Claim: rpNext, Together: true},
	}
	r := olReport("next-pass", rpNext, "next", "a", 1, VerdictPass, "next on a", 0)
	for _, tc := range []struct {
		name             string
		place            int64
		waiting, refused bool
	}{
		{"own current member", 3, false, false},
		{"run of the earlier step", 1, false, true},
		{"member waiting for its agent", 3, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := rpState(line, 2, false, olRun("a", tc.place, "next", rpNext, 1))
			if tc.waiting {
				start.AgentWaiters = []AgentWaiter{{Task: "a", Role: "next", Claim: rpNext, Place: 3, Generation: start.Generation}}
			}
			site, found := ReportSiteOf(start, r)
			if !found || site.Place != 3 {
				t.Fatalf("report site = %+v, found %v; want the member at place 3", site, found)
			}
			got, effects := Step(start, NewReport(200, r))
			if tc.refused {
				if len(effects) != 1 || effects[0].Kind != EffectRefuse || effects[0].Refuse.Code != "HANDOFF_NOT_CURRENT_STEP" {
					t.Fatalf("effects = %s; want only HANDOFF_NOT_CURRENT_STEP", encoded(effects))
				}
				if want := with(start, func(s *State) { s.LastEffect++ }); !reflect.DeepEqual(got, want) {
					t.Fatalf("refusal changed the work: state = %s", encoded(got))
				}
				return
			}
			if !reflect.DeepEqual(got.Tasks[0].GroupTaken, []int64{3}) {
				t.Fatalf("group took %v, want its member at place 3; effects = %s", got.Tasks[0].GroupTaken, encoded(effects))
			}
		})
	}
}

func TestReportsOfAJoinedMemberWhoseStartWaits(t *testing.T) {
	t.Parallel()
	const place, oldEntry, historicalEntry = 2, 1, 2
	for _, tc := range []struct {
		name             string
		more, held, busy bool
	}{
		{name: "last member waits", held: true, busy: true},
		{name: "middle member waits", more: true, held: true, busy: true},
		{name: "last member has no held start but its agent is busy", busy: true},
		{name: "last member has no held start and its agent is free"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			line := []LineStep{
				{Phase: Testing, Role: Tester, Claim: cTester, Agent: "tester"},
				{Phase: StepPhase, Role: "next", Claim: rpNext, Agent: "checker", Together: true},
			}
			if tc.more {
				line = append(line, LineStep{Phase: StepPhase, Role: "qa", Claim: rpQA, Agent: "qa", Together: true})
			}
			start := rpState(line, 1, false,
				olRun("a", place, "next", rpNext, oldEntry),
				olRun("a", place, "next", rpNext, historicalEntry))
			otherAgent := "other-checker"
			if tc.busy {
				otherAgent = "checker"
			}
			start.Tasks = append(start.Tasks, Task{ID: "z", At: 1, State: TaskRunning,
				Line: []LineStep{{Phase: StepPhase, Role: "next", Claim: rpNextZ, Agent: otherAgent}}})
			start.RunningAgentsKnown = true
			start.RunningAgents = []AgentOccupant{{Task: "z", Place: 1, Agent: otherAgent, ClaimAgent: rpNextZ}}
			if !tc.held {
				start.RunningAgents = append([]AgentOccupant{{Task: "a", Place: place, Agent: "checker", ClaimAgent: rpNext}}, start.RunningAgents...)
			}
			start.LastEffect = 1
			if tc.held {
				start.AgentWaiters = []AgentWaiter{{
					Generation: start.Generation, Task: "a", Place: place, Role: "next", Claim: rpNext,
					Agent: "checker", ClaimAgent: rpNext, Since: 150, Episode: 1,
					Start: Owe{Claim: rpNext, Task: "a", Place: place, Role: "next", Phase: StepPhase},
				}}
			}

			if tc.busy && !tc.held {
				t.Run("blank historical run claim", func(t *testing.T) {
					blank := with(start, func(s *State) {
						s.Runs = slices.Clone(s.Runs)
						s.Runs[1].Claim = ""
					})
					r := olReport("stale", rpNext, "next", "a", oldEntry, VerdictPass, "next on a", 0)
					_, effects := Step(blank, NewReport(200, r))
					if len(effects) != 1 || effects[0].Kind != EffectRefuse || effects[0].Refuse.Code != "HANDOFF_STALE_ENTRY" {
						t.Fatalf("blank historical claim let the stale report re-owe a busy agent: %s", encoded(effects))
					}
				})
			}
			if !tc.busy && !tc.held {
				t.Run("blank report claim", func(t *testing.T) {
					r := olReport("stale", "", "next", "a", oldEntry, VerdictPass, "next on a", 0)
					_, effects := Step(start, NewReport(200, r))
					if len(effects) != 1 || effects[0].Kind != EffectRefuse || effects[0].Refuse.Code != "HANDOFF_STALE_ENTRY" {
						t.Fatalf("stale report tried to re-owe to an empty claim: %s", encoded(effects))
					}
				})
			}
			refusedAlone := func(t *testing.T, got State, effects []Effect, code string) {
				t.Helper()
				if len(effects) != 1 || effects[0].Kind != EffectRefuse || effects[0].Refuse.Code != code {
					t.Errorf("effects = %s; want only %s", encoded(effects), code)
				}
				if want := with(start, func(s *State) { s.LastEffect++ }); !reflect.DeepEqual(got, want) {
					t.Errorf("refusal changed state besides the effect id: owed = %s, waiters = %s, rows = %s; full state = %s",
						encoded(got.Owed), encoded(got.AgentWaiters), encoded(got.Rows), encoded(got))
				}
			}
			t.Run("stale report", func(t *testing.T) {
				r := olReport("stale", rpNext, "next", "a", oldEntry, VerdictPass, "next on a", 0)
				got, effects := Step(start, NewReport(200, r))
				if tc.held || tc.busy {
					refusedAlone(t, got, effects, "HANDOFF_STALE_ENTRY")
					return
				}
				if len(effects) != 3 || effects[0].Kind != EffectOweEntry || effects[1].Kind != EffectOpen ||
					effects[2].Kind != EffectRefuse || effects[2].Refuse.Code != "HANDOFF_STALE_ENTRY" {
					t.Fatalf("effects = %s; want the historical entry owed again and the stale report refused", encoded(effects))
				}
				if len(got.Owed) != 1 || got.Owed[0].Task != "a" || got.Owed[0].Place != place || got.Owed[0].Entry != historicalEntry {
					t.Fatalf("owed = %s; want only a's entry %d at place %d", encoded(got.Owed), historicalEntry, place)
				}
			})
			t.Run("historical current-entry report", func(t *testing.T) {
				r := olReport("current", rpNext, "next", "a", historicalEntry, VerdictPass, "next on a", 0)
				got, effects := Step(start, NewReport(200, r))
				if tc.held {
					refusedAlone(t, got, effects, "HANDOFF_NOT_CURRENT_STEP")
					return
				}
				if !reflect.DeepEqual(got.Tasks[0].GroupTaken, []int64{place}) {
					t.Fatalf("group took %v, want its member at place %d; effects = %s", got.Tasks[0].GroupTaken, place, encoded(effects))
				}
			})
		})
	}
}
