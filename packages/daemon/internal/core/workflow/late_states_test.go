package workflow

import (
	"slices"
	"strings"
	"testing"
)

func lateTesterState(t *testing.T, at int64, ended bool) (State, Report) {
	t.Helper()
	start := doneAttesting(PullRequestMerged, PullRequestOpen)
	report := cFails("a")
	report.Serial, report.SerialKnown = 1, true
	changeTask(t, &start, "c", func(c *Task) {
		c.Line = []LineStep{{Phase: Testing, Role: Tester, Claim: report.Claim, Attests: true}, {Phase: Accepting, Role: Architect, Owner: true}}
		c.At = at
	})
	start.Runs = []Run{{Task: "c", Place: 1, Role: Tester, Claim: report.Claim, Entry: 1, Given: true, Phase: Testing, Ended: ended}}
	if at != 1 {
		report.Read = AttestationRead{}
	}
	return start, report
}

func checkStatesAt(head, state string) []TestedStates {
	return []TestedStates{{Task: "c", Head: head, FenceReached: true, SetKnown: true, Checks: []string{"k1"},
		States: []CheckState{{Check: "k1", State: state, Reason: "r"}}}}
}

// lateNotices are the notices told of c's tester's step, which c left.
func lateNotices(effects []Effect) []Notice {
	var told []Notice
	for _, f := range effects {
		if f.Kind == EffectNotice && f.Notice.Task == "c" && f.Notice.Place == 1 {
			told = append(told, f.Notice)
		}
	}
	return told
}

func requireUnmoved(t *testing.T, start, got State, effects []Effect) {
	t.Helper()
	for i, before := range start.Tasks {
		after := got.Tasks[i]
		if after.At != before.At || after.State != before.State || after.Pass != before.Pass || after.Wait != before.Wait {
			t.Errorf("task %s moved: before %+v, after %+v", before.ID, before, after)
		}
	}
	for _, f := range effects {
		switch f.Kind {
		case EffectEndStep, EffectOweTask, EffectStartCarriedTask:
			t.Errorf("the late report ended or started work: %+v", f)
		}
	}
}

// requireDecidedOnce fails t unless the late report's row holds its serial and no verdict, and a
// later state event, with check states that fail on merged work, records no defect, tells nothing
// and moves nothing: the report was decided, or left undecided, when it was taken.
func requireDecidedOnce(t *testing.T, got State, report Report) {
	t.Helper()
	if row := rowAt(got.Rows, "c", 1, Tester); row.Completed != 200 || row.Verdict != "" || !row.SerialKnown || row.Serial != 1 {
		t.Fatalf("the late report's row = %+v, want it completed on serial 1 with no verdict", row)
	}
	later := got
	later.Tested = checkStatesAt(report.Commit, "no")
	again, effects := Step(later, NewTesting(300, CauseState, TestingWait{}))
	if d := recordedDefects(effects); len(d) != 0 {
		t.Errorf("a later state event recorded %+v, want nothing: no event after the report's own reads its row", d)
	}
	if told := lateNotices(effects); len(told) != 0 {
		t.Errorf("a later state event told %+v, want nothing", told)
	}
	requireUnmoved(t, later, again, effects)
}

// A tester's report on a serial record of a step its task left is admitted as its twin with no
// serial is (TestTheSerialChangesNoJudgmentOfATestersCompletion holds the admission), and the check
// states the daemon holds at its tested head when it is taken decide it then: a failure of merged
// work records the defect of each merged input it names, and a pass or a failure of work not on
// main records nothing. Where those states do not all hold, or no head holds them, it tells the
// owner once and keeps nothing. No later event reads the step's row, which a rejoin may clear, and
// nothing moves in any case.
//
// The faults it catches: a late report that takes its verdict (the pass and waiting cases); a
// decision that a later state event makes again or for the first time (each case's later event);
// a late report whose undecided states tell nothing or keep a mark (the waiting cases); a defect
// of work not on main; and an event of a late report that decides the standing testing step of its
// task at the same head, whose check states the loader keys by task and head alone.
func TestALateTestersReportOnASerialRecordIsDecidedByTheCheckStates(t *testing.T) {
	t.Parallel()
	t.Run("check states that pass record nothing and tell nothing: the report's fail is a verdict, which is not taken", func(t *testing.T) {
		t.Parallel()
		start, report := lateTesterState(t, 2, false)
		start.Tested = checkStatesAt(report.Commit, "yes")
		got, effects := Step(start, NewReport(200, report))
		if row := rowAt(got.Rows, "c", 1, Tester); row.TestedHead != report.Commit {
			t.Errorf("the late report's row = %+v, want its tested head %s; effects: %v", row, report.Commit, effectKinds(effects))
		}
		if d := recordedDefects(effects); len(d) != 0 {
			t.Errorf("defects = %+v, want none", d)
		}
		if told := lateNotices(effects); len(told) != 0 {
			t.Errorf("the report told %+v, want nothing: its check states decided it", told)
		}
		requireUnmoved(t, start, got, effects)
		requireDecidedOnce(t, got, report)
	})
	t.Run("check states that fail on merged work record the defect once, at the report", func(t *testing.T) {
		t.Parallel()
		start, report := lateTesterState(t, 2, false)
		report.Verdict, report.FailedTasks = VerdictPass, nil
		start.Tested = checkStatesAt(report.Commit, "no")
		got, effects := Step(start, NewReport(200, report))
		if d := recordedDefects(effects); len(d) != 1 || d[0].Task != "a" || d[0].Role != Tester || d[0].Head != report.Commit {
			t.Errorf("defects = %+v, want one defect of a, the merged input, at %s by the tester", d, report.Commit)
		}
		if told := lateNotices(effects); len(told) != 0 {
			t.Errorf("the report told %+v, want nothing: its check states decided it", told)
		}
		requireUnmoved(t, start, got, effects)
		requireDecidedOnce(t, got, report)
	})
	t.Run("check states that fail on work not on main record nothing", func(t *testing.T) {
		t.Parallel()
		start, report := lateTesterState(t, 2, false)
		report.FailedTasks = nil
		changeTask(t, &start, "a", func(a *Task) { a.PullState = PullRequestOpen })
		start.Tested = checkStatesAt(report.Commit, "no")
		got, effects := Step(start, NewReport(200, report))
		if d := recordedDefects(effects); len(d) != 0 {
			t.Errorf("defects = %+v, want none: no input is on main", d)
		}
		if told := lateNotices(effects); len(told) != 0 {
			t.Errorf("the report told %+v, want nothing: its check states decided it", told)
		}
		requireUnmoved(t, start, got, effects)
		requireDecidedOnce(t, got, report)
	})
	for _, waiting := range []struct {
		name   string
		shape  func(*State, *Report)
		saying string
	}{
		{"no state event through its serial", func(s *State, r *Report) {}, "held no state event of the issue through serial 1 at c1"},
		{"no set of checks at its head", func(s *State, r *Report) {
			s.Tested = checkStatesAt(r.Commit, "yes")
			s.Tested[0].SetKnown = false
		}, "held no set of checks at c1"},
		{"a check whose state is missing", func(s *State, r *Report) {
			s.Tested = checkStatesAt(r.Commit, "no")
			s.Tested[0].Checks = []string{"k1", "k2"}
		}, "held no conclusive state of k2 (state missing) at c1"},
		{"no tested head", func(s *State, r *Report) {
			r.Commit = ""
			for i := range s.Tasks {
				if s.Tasks[i].ID == "c" {
					s.Tasks[i].PullHead = ""
				}
			}
		}, "the report named no commit and the task's own pull request named no head"},
	} {
		t.Run("check states not all held, "+waiting.name+", tell the owner once and keep nothing", func(t *testing.T) {
			t.Parallel()
			start, report := lateTesterState(t, 2, false)
			waiting.shape(&start, &report)
			got, effects := Step(start, NewReport(200, report))
			if d := recordedDefects(effects); len(d) != 0 {
				t.Errorf("defects = %+v, want none: nothing decides the report", d)
			}
			told := lateNotices(effects)
			if len(told) != 1 || told[0].To != owner || told[0].Role != Tester || told[0].Verdict != "" ||
				!strings.Contains(told[0].Why, waiting.saying) || !strings.Contains(told[0].Why, "nothing reads it again") {
				t.Errorf("the report told %+v, want one notice to the owner, with no verdict, saying %q and that nothing reads it again", told, waiting.saying)
			}
			if !slices.Equal(got.Told, start.Told) {
				t.Errorf("the report kept the marks %+v, want %+v: it keeps nothing", got.Told, start.Told)
			}
			requireUnmoved(t, start, got, effects)
			requireDecidedOnce(t, got, report)
		})
	}
	t.Run("the event of a late report decides no standing testing step of its task at the same head", func(t *testing.T) {
		t.Parallel()
		start, report := lateTesterState(t, 2, false)
		const verifier = "legion-legion-legion-208-verifier"
		changeTask(t, &start, "c", func(c *Task) {
			c.Line = []LineStep{c.Line[0], {Phase: StepPhase, Type: TypeTesting, Role: "verifier", Claim: verifier}, c.Line[1]}
			c.At, c.State, c.Wait = 2, TaskRunning, ""
		})
		start.Runs = append(start.Runs, Run{Task: "c", Place: 2, Role: "verifier", Claim: verifier, Entry: 2, Given: true, Phase: StepPhase})
		start.Rows = append(start.Rows, Row{Task: "c", Place: 2, Role: "verifier", Claim: verifier, Commit: report.Commit, Completed: 150,
			Serial: 9, SerialKnown: true, TestedHead: report.Commit, Record: "rec-v", Version: 1})
		if _, _, standing := StandingTester(start, start.Tasks[2]); !standing {
			t.Fatalf("c's verifier step is not a standing testing step: this case proves nothing")
		}
		start.Tested = checkStatesAt(report.Commit, "yes")
		got, effects := Step(start, NewReport(200, report))
		if row := rowAt(got.Rows, "c", 1, Tester); row.Completed != 200 {
			t.Fatalf("the late report's row = %+v, want it taken; effects: %v", row, effectKinds(effects))
		}
		requireUnmoved(t, start, got, effects)
	})
	t.Run("a report whose run ended at the step its task still stands at is decided by the check states, not by its verdict", func(t *testing.T) {
		t.Parallel()
		start, report := lateTesterState(t, 1, true)
		start.Tested = checkStatesAt(report.Commit, "yes")
		_, effects := Step(start, NewReport(200, report))
		if d := recordedDefects(effects); len(d) != 0 {
			t.Errorf("defects = %+v, want none: the check states pass", d)
		}
		if !slices.ContainsFunc(effects, func(f Effect) bool {
			return f.Kind == EffectEndStep && f.Step.Task == "c" && f.Step.Place == 1 && f.Step.Result == ResultPassed
		}) {
			t.Errorf("effects = %v, want c's step ended passed by its check states", effectKinds(effects))
		}
	})
}
