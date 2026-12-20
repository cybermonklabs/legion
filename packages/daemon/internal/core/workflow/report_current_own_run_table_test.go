package workflow

import "testing"

// stepRoleState is a plan of two tasks of deployment roles that run as phase step. t stands at its
// checker step 1 and holds linter-2's linter run of entry 1: at t's linter step 2 where placed, and
// at place 0 where a plan version took that step off t's line (the loader's runOf reads a run whose
// place left its task's line at place 0). m runs its own linter step under the linter's own claim,
// open at entry 2, so the linter runs a step at phase step elsewhere.
func stepRoleState(placed bool) State {
	tLine := []LineStep{{Phase: StepPhase, Role: "checker", Claim: "checker"}}
	linterPlace := int64(0)
	if placed {
		tLine = append(tLine, LineStep{Phase: StepPhase, Role: "linter", Claim: "linter-2"})
		linterPlace = 2
	}
	return State{
		Issue: "L-8", Tree: "L-1", Generation: 3, Owner: "L-1/architect", MovedAt: 100,
		Tasks: []Task{
			{ID: "m", Line: []LineStep{{Phase: StepPhase, Role: "linter", Claim: "linter"}}, At: 1, State: TaskRunning},
			{ID: "t", Line: tLine, At: 1, State: TaskRunning},
		},
		Runs: []Run{
			{Task: "m", Place: 1, Role: "linter", Claim: "linter", Entry: 2, Given: true, Phase: StepPhase},
			{Task: "t", Place: 1, Role: "checker", Claim: "checker", Entry: 1, Given: true, Phase: StepPhase},
			{Task: "t", Place: linterPlace, Role: "linter", Claim: "linter-2", Entry: 1, Given: true, Phase: StepPhase},
		},
	}
}

func stepRoleReport(claim, task string, entry int64) Report {
	return Report{Key: "report-" + claim + "-" + task, Claim: claim, Role: "linter", Task: task, Generation: 3, Serving: 3, Entry: entry,
		Commit: "h1", Verdict: VerdictPass, Summary: "clean"}
}

// A report is current for the step its task stands at only as the report of that step: its role
// works that step and the run it names is the task's run of it. linter-2's late pass of t's linter
// step, read on that run (entries equal, so rule 8 does not fence it), does not pass t's checker step,
// whose worker reported nothing, whether a plan version took the linter step off t's line or it still
// stands after the checker step. It is refused HANDOFF_NOT_CURRENT_PHASE (the linter works phase step
// elsewhere, so the report did not leave its phase), and t stays at its checker step. The controls: t's
// own checker reports t's step, and m's own linter reports m's step; each is taken and moves its task.
//
// The fault it catches is the currency rule read issue-wide (runsAt over every task) for a report of
// another step than the one its task stands at: the linter's late report passes t's checker step.
func TestAReportIsCurrentOnlyForItsOwnRunOfItsTasksStep(t *testing.T) {
	t.Parallel()
	checker := stepRoleReport("checker", "t", 1)
	checker.Role = "checker"
	for _, tc := range []struct {
		name    string
		placed  bool
		report  Report
		refusal string
		moved   string
	}{
		{name: "removed: linter-2's late report of t's step a plan version took off its line",
			report: stepRoleReport("linter-2", "t", 1), refusal: "HANDOFF_NOT_CURRENT_PHASE"},
		{name: "placed: linter-2's late report of t's linter step, t at its checker step", placed: true,
			report: stepRoleReport("linter-2", "t", 1), refusal: "HANDOFF_NOT_CURRENT_PHASE"},
		{name: "control: t's own checker reports t's step", placed: true, report: checker, moved: "t"},
		{name: "control: m's own linter reports m's step", placed: true, report: stepRoleReport("linter", "m", 2), moved: "m"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			start := stepRoleState(tc.placed)
			next, effects := Step(start, NewReport(200, tc.report))
			refusal := ""
			for _, e := range effects {
				if e.Kind == EffectRefuse {
					refusal = e.Refuse.Code
				}
			}
			if refusal != tc.refusal {
				t.Fatalf("the report was refused %q, want %q (effects %v)", refusal, tc.refusal, effectKindsOf(effects))
			}
			for i, task := range next.Tasks {
				before := start.Tasks[i]
				changed := task.At != before.At || task.State != before.State
				if task.ID == tc.moved && !changed {
					t.Errorf("task %s stands at %d, %s, as before; want the taken report of its own step to move it", task.ID, task.At, task.State)
				}
				if task.ID != tc.moved && changed {
					t.Errorf("task %s moved from %d, %s to %d, %s; want it where it stood: no report of its step was taken",
						task.ID, before.At, before.State, task.At, task.State)
				}
			}
			if tc.refusal != "" && len(next.Rows) != 0 {
				t.Errorf("the refused report wrote rows %+v, want none", next.Rows)
			}
		})
	}
}

// Option (iii) of LEGION's decision of 2026-12-19 (#10082 design row 3) on the report of the step a
// task stands at: its worker's report is current where the task runs that step, with the run of its
// owed start, or carried with no run and nothing owed, and not where the task waits for its agent.
// (owe_leaves_place_table_test.go's olTwo: a at its checker step 1, b at its linter step 2.)
func TestAReportOfItsTasksStepIsCurrentWhereThatTaskRunsIt(t *testing.T) {
	t.Parallel()
	withRun := with(olRefused(), func(s *State) {
		s.Runs = append([]Run{{Task: "a", Place: 1, Role: "checker", Claim: cChecker, Entry: 3, MovedBack: true, Given: true}}, s.Runs...)
	})
	carried := with(olTwo(), func(s *State) {
		s.Tasks[0].Pass = 0
		s.Runs = s.Runs[2:]
	})
	for _, tc := range []struct {
		name    string
		start   State
		report  Report
		refusal string
	}{
		{name: "a runs its step on the run of its owed start", start: withRun,
			report: olReport("checker-3", cChecker, "checker", "a", 3, VerdictPass, "checked", 0)},
		{name: "a, carried with no run and nothing owed, runs its step", start: carried,
			report: olReport("checker-0", cChecker, "checker", "a", 0, VerdictPass, "checked", 0)},
		{name: "a waits for its agent and runs no step", start: olHeld(),
			report: olReport("checker-1", cChecker, "checker", "a", 1, VerdictPass, "checked", 0), refusal: "HANDOFF_NOT_CURRENT_PHASE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			next, effects := Step(tc.start, NewReport(200, tc.report))
			refusal := ""
			for _, e := range effects {
				if e.Kind == EffectRefuse {
					refusal = e.Refuse.Code
				}
			}
			if refusal != tc.refusal {
				t.Fatalf("the report was refused %q, want %q (effects %v)", refusal, tc.refusal, effectKindsOf(effects))
			}
			a := next.Tasks[0]
			if moved := a.At != tc.start.Tasks[0].At; moved != (tc.refusal == "") {
				t.Errorf("a stands at %d after the report (from %d); want it moved on exactly where its own worker's report is taken",
					a.At, tc.start.Tasks[0].At)
			}
		})
	}
}
