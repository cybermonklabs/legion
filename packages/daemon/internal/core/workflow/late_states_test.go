package workflow

import (
	"slices"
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

func lateMarks(s State) (pending, decided bool) {
	row := rowAt(s.Rows, "c", 1, Tester)
	key := lateStatesKey(s, row)
	return slices.Contains(s.Told, Told{Kind: ToldLateStates, Key: key}), slices.Contains(s.Told, Told{Kind: ToldLateDecided, Key: key})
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

func TestALateTestersReportOnASerialRecordIsDecidedByTheCheckStates(t *testing.T) {
	t.Parallel()
	t.Run("a report of a step its task left takes no verdict: check states that pass record nothing", func(t *testing.T) {
		t.Parallel()
		start, report := lateTesterState(t, 2, false)
		start.Tested = checkStatesAt(report.Commit, "yes")
		got, effects := Step(start, NewReport(200, report))
		if row := rowAt(got.Rows, "c", 1, Tester); row.Completed != 200 || row.Verdict != "" || !row.SerialKnown || row.TestedHead != report.Commit {
			t.Fatalf("the late report's row = %+v, want it completed on serial 1 at %s with no verdict; effects: %v", row, report.Commit, effectKinds(effects))
		}
		if d := recordedDefects(effects); len(d) != 0 {
			t.Errorf("defects = %+v, want none: the report's fail is a verdict, and a verdict on a serial record is not taken", d)
		}
		if pending, decided := lateMarks(got); !pending || !decided {
			t.Errorf("the late report's marks are pending %t and decided %t, want both", pending, decided)
		}
		requireUnmoved(t, start, got, effects)
	})
	t.Run("a report of a step its task left whose check states fail on merged work records the defect once and moves nothing", func(t *testing.T) {
		t.Parallel()
		start, report := lateTesterState(t, 2, false)
		report.Verdict = VerdictPass
		start.Tested = checkStatesAt(report.Commit, "no")
		got, effects := Step(start, NewReport(200, report))
		if d := recordedDefects(effects); len(d) != 1 || d[0].Task != "a" || d[0].Role != Tester || d[0].Head != report.Commit {
			t.Errorf("defects = %+v, want one defect of a at %s by the tester", d, report.Commit)
		}
		requireUnmoved(t, start, got, effects)
		again, effects := Step(got, NewTesting(300, CauseState, TestingWait{}))
		if d := recordedDefects(effects); len(d) != 0 {
			t.Errorf("a later state event recorded %+v, want no defect recorded again", d)
		}
		requireUnmoved(t, got, again, effects)
	})
	t.Run("a report of a step its task left waits for its check states, and a later state event decides it", func(t *testing.T) {
		t.Parallel()
		start, report := lateTesterState(t, 2, false)
		got, effects := Step(start, NewReport(200, report))
		if d := recordedDefects(effects); len(d) != 0 {
			t.Errorf("defects = %+v, want none before the check states are held", d)
		}
		if pending, decided := lateMarks(got); !pending || decided {
			t.Fatalf("the late report's marks are pending %t and decided %t, want it pending and not decided", pending, decided)
		}
		got.Tested = checkStatesAt(report.Commit, "no")
		decidedState, effects := Step(got, NewTesting(300, CauseState, TestingWait{}))
		if d := recordedDefects(effects); len(d) != 1 || d[0].Task != "a" {
			t.Errorf("the state event recorded %+v, want one defect of a", d)
		}
		if _, decided := lateMarks(decidedState); !decided {
			t.Errorf("the state event left the late report undecided")
		}
		requireUnmoved(t, got, decidedState, effects)
	})
	t.Run("a report of a step its task left whose check states fail on work not on main records no defect and moves nothing", func(t *testing.T) {
		t.Parallel()
		start, report := lateTesterState(t, 2, false)
		changeTask(t, &start, "a", func(a *Task) { a.PullState = PullRequestOpen })
		start.Tested = checkStatesAt(report.Commit, "no")
		got, effects := Step(start, NewReport(200, report))
		if d := recordedDefects(effects); len(d) != 0 {
			t.Errorf("defects = %+v, want none: no failed input is on main", d)
		}
		if _, decided := lateMarks(got); !decided {
			t.Errorf("the late report is not decided, want it decided by the failing check states")
		}
		requireUnmoved(t, start, got, effects)
	})
	t.Run("a report whose run ended at the step its task still stands at is decided by the check states, not by its verdict", func(t *testing.T) {
		t.Parallel()
		start, report := lateTesterState(t, 1, true)
		start.Tested = checkStatesAt(report.Commit, "yes")
		got, effects := Step(start, NewReport(200, report))
		if d := recordedDefects(effects); len(d) != 0 {
			t.Errorf("defects = %+v, want none: the check states pass", d)
		}
		if !slices.ContainsFunc(effects, func(f Effect) bool {
			return f.Kind == EffectEndStep && f.Step.Task == "c" && f.Step.Place == 1 && f.Step.Result == ResultPassed
		}) {
			t.Errorf("effects = %v, want c's step ended passed by its check states", effectKinds(effects))
		}
		if pending, _ := lateMarks(got); pending {
			t.Errorf("a report of the step its task stands at is marked late")
		}
	})
}
