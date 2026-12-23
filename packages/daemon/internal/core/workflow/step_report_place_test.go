package workflow

import (
	"reflect"
	"slices"
	"testing"
)

// twoTesterSteps is task a of LEG-7 on a line whose tester works two testing steps, 3 and 4. The
// tester's pass of step 3, its run of entry 1, was taken at 150, and the task stands at step 4, whose
// run of entry 2 the tester's claim was given. The pull request stands at h2.
func twoTesterSteps() State {
	return with(atTesting(), func(s *State) {
		l := line()
		s.Tasks[0].Line = append(append(l[:3:3], LineStep{Phase: Testing, Role: Tester, Claim: cTester}), l[3:]...)
		s.Tasks[0].At = 4
		s.Runs = append(s.Runs, run(4, Tester, cTester, 2))
		s.Rows = append(s.Rows, testedRow(150))
		s.MovedAt = 150
	})
}

// returnedToStepThree is twoTesterSteps once the tester's fail of step 4, its run of entry 2, was
// taken at 200 and returned the work to step 3, which the tester's claim was given again at entry 3.
// The returned run carries MovedBack, as returnWork's entry writes it (step.go's enterReady).
func returnedToStepThree() State {
	return with(twoTesterSteps(), func(s *State) {
		s.Tasks[0].At = 3
		s.Runs[2].Entry, s.Runs[2].MovedBack = 3, true
		failed := testedRow(200)
		failed.Place, failed.Verdict, failed.Summary = 4, VerdictFail, "tests fail"
		s.Rows = append(s.Rows, failed)
		s.MovedAt = 200
	})
}

// A report is judged at the step of its own run, the run of its claim and role at its entry: entry
// numbers count per issue and role, so the entry a tester's claim still serves can be its run of the
// other testing step of the same task, whose task of the step the task stands at has not reached it.
// Such a report is of a step the task left in the phase the task stands in, so rule 9a refuses it 409
// HANDOFF_NOT_CURRENT_STEP, unspent: it changed nothing. Read at rolePlace instead, the earlier
// step's report gets this same refusal from rule 9a's own-run check (its run of entry 1 is at step
// 3), so that case holds rule 9a and not the place; the later step's report is read against step 3's
// moved-back run of entry 3, and rule 8 refuses it HANDOFF_STALE_ENTRY and sends entry 3 again. The
// no-hint case of TestARouteHintThatIsNoStepOfTheReportsRoleLeavesTheReportAtItsRunsStep holds the
// place itself.
func TestAReportOfAnotherStepOfItsTaskIsJudgedAtThatStep(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		start State
		r     Report
		words string
	}{
		{"of the earlier step", twoTesterSteps(), testerReport(func(r *Report) { r.Key = "tester-step-3-again" }),
			"the tester's completion is not of the run of step 4 of task a of LEG-7, where the task stands; this completion changed nothing: " +
				"end this turn without completing; the daemon sends you any next task itself"},
		{"of the later step the work returned from", returnedToStepThree(), testerReport(func(r *Report) { r.Key = "tester-step-4-again"; r.Entry = 2 }),
			"the tester's completion is not of the run of step 3 of task a of LEG-7, where the task stands; this completion changed nothing: " +
				"end this turn without completing; the daemon sends you any next task itself"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, effects := Step(tc.start, NewReport(300, tc.r))
			if want := []Effect{refuse(1, 409, "HANDOFF_NOT_CURRENT_STEP", tc.words)}; !reflect.DeepEqual(effects, want) {
				t.Errorf("the report emitted\n%s\nwant\n%s", encoded(effects), encoded(want))
			}
			if want := refused(tc.start, 1); !reflect.DeepEqual(got, want) {
				t.Errorf("after the report the state is\n%s\nwant\n%s", encoded(got), encoded(want))
			}
		})
	}
}

// A report the route resolved to the run of an earlier step of its task (Report.Place, the step of
// the run whose start raised the entry its claim serves) is that step's, whether or not the state
// holds that run: the state keeps each place's run of its highest entry alone, so a later run of the
// earlier step hides the one the claim serves. Task a stands at step 4 and the state holds no run of
// entry 1, step 3's. Read at the role's place on the line (step 4), the report is one entry behind
// that step's run at the head the pull request stands at, its own run the claim's newest, and it is
// taken as step 4's. It is refused 409 HANDOFF_NOT_CURRENT_STEP, unspent: no row, no entry sent
// again, a still at step 4.
func TestAReportOfARouteResolvedEarlierStepIsRefusedUnspent(t *testing.T) {
	t.Parallel()
	start := with(twoTesterSteps(), func(s *State) {
		s.Runs = slices.DeleteFunc(s.Runs, func(r Run) bool { return r.Place == 3 && r.Role == Tester && r.Entry == 1 })
	})
	r := testerReport(func(r *Report) { r.Key = "tester-step-3-routed"; r.Place = 3 })
	if site, ok := ReportSiteOf(start, r); !ok || site.Place != 3 || site.Ran {
		t.Errorf("the report is read at place %d (found %t, ran %t), want step 3, the step the route resolved, with no run held", site.Place, ok, site.Ran)
	}
	got, effects := Step(start, NewReport(300, r))
	want := []Effect{refuse(1, 409, "HANDOFF_NOT_CURRENT_STEP", "the tester's completion is not of the run of step 4 of task a of LEG-7, where the task stands; "+
		"this completion changed nothing: end this turn without completing; the daemon sends you any next task itself")}
	if !reflect.DeepEqual(effects, want) {
		t.Errorf("the report emitted\n%s\nwant\n%s", encoded(effects), encoded(want))
	}
	if want := refused(start, 1); !reflect.DeepEqual(got, want) {
		t.Errorf("after the report the state is\n%s\nwant\n%s", encoded(got), encoded(want))
	}
}

// The route's step is read only where the report names the task and that place is a step of the task
// whose role is the report's. A hint of no place, of another role's step, of the retro or the merge
// (each given the tester's role here, so the role alone does not reject them), or of a place off the
// line leaves the report at the step of its run at its entry, step 3 of twoTesterSteps, and rule 9a
// refuses it as it refuses the same report with no hint. A guard that took any hint would read the
// report at the hinted place, or index the line out of range.
func TestARouteHintThatIsNoStepOfTheReportsRoleLeavesTheReportAtItsRunsStep(t *testing.T) {
	t.Parallel()
	start := with(twoTesterSteps(), func(s *State) {
		s.Tasks[0].Line[5].Role, s.Tasks[0].Line[6].Role = Tester, Tester
	})
	for _, tc := range []struct {
		name  string
		place int64
	}{
		{"no hint", 0},
		{"another role's step", 2},
		{"the retro", 6},
		{"the merge", 7},
		{"past the line", 8},
		{"below the line", -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := testerReport(func(r *Report) { r.Key = "tester-step-3-hinted"; r.Place = tc.place })
			if site, ok := ReportSiteOf(start, r); !ok || site.Place != 3 || !site.Ran || site.Entry.Entry != 1 {
				t.Errorf("the report hinted at %d is read at place %d (found %t, ran %t, entry %d), want step 3, its run's, at entry 1",
					tc.place, site.Place, ok, site.Ran, site.Entry.Entry)
			}
			_, effects := Step(start, NewReport(300, r))
			want := []Effect{refuse(1, 409, "HANDOFF_NOT_CURRENT_STEP", "the tester's completion is not of the run of step 4 of task a of LEG-7, where the task stands; "+
				"this completion changed nothing: end this turn without completing; the daemon sends you any next task itself")}
			if !reflect.DeepEqual(effects, want) {
				t.Errorf("the report hinted at %d emitted\n%s\nwant\n%s", tc.place, encoded(effects), encoded(want))
			}
		})
	}
}

// The route's step is read only where the report's Task is the ID of the task it is read on
// (scopeTask). On an issue with no plan rows that task is the issue's one task, of ID "", whatever
// the report names; a report that names no task is read on the task of its claim's run of the
// highest entry. Each report here is the tester's pass of its run of entry 2, step 4's, the step
// task a stands at, hinted at step 3, the tester's earlier step: the guard rejects the hint, so the
// report is read at step 4 and taken, and a moves to step 5. A guard that read the hint of a report
// whose Task is another ID would read it at step 3, whose run is of entry 1, and rule 8 would refuse
// it as an entry no task carried.
func TestARouteHintOfAReportThatDoesNotNameItsScopesTaskIsNotRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		start State
		task  string
	}{
		{"an issue with no plan rows, the report naming task a", noPlan(twoTesterSteps()), "a"},
		{"a report that names no task", twoTesterSteps(), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := testerReport(func(r *Report) { r.Key = "tester-step-4-hinted"; r.Task = tc.task; r.Entry = 2; r.Place = 3 })
			if scope := scopeTask(tc.start, r); scope == r.Task {
				t.Fatalf("scenario not built: the report's Task %q is the ID of the task it is read on", scope)
			}
			if site, ok := ReportSiteOf(tc.start, r); !ok || site.Place != 4 || !site.Ran || site.Entry.Entry != 2 {
				t.Errorf("the report hinted at step 3 is read at place %d (found %t, ran %t, entry %d), want step 4, its run's, at entry 2",
					site.Place, ok, site.Ran, site.Entry.Entry)
			}
			got, effects := Step(tc.start, NewReport(300, r))
			for _, e := range effects {
				if e.Kind == EffectRefuse {
					t.Fatalf("the pass hinted at step 3 was refused %s: %s", e.Refuse.Code, e.Refuse.Words)
				}
			}
			if got.Tasks[0].At != 5 {
				t.Fatalf("after the pass the task stands at step %d; want step 5", got.Tasks[0].At)
			}
			if want := []Applied{{Key: r.Key, Report: r.Body}}; !reflect.DeepEqual(got.Applied, want) {
				t.Errorf("after the pass the keys spent are %+v; want %+v, the pass's", got.Applied, want)
			}
		})
	}
}

// The control: a report whose own run is the run of the step the task stands at is that step's, and
// is taken: the tester's pass of entry 2 moves task a from step 4 to step 5.
func TestAReportOfTheStepItsTaskStandsAtIsTaken(t *testing.T) {
	t.Parallel()
	got, effects := Step(twoTesterSteps(), NewReport(300, testerReport(func(r *Report) { r.Key = "tester-step-4"; r.Entry = 2 })))
	for _, e := range effects {
		if e.Kind == EffectRefuse {
			t.Fatalf("the pass of the step the task stands at was refused %s: %s", e.Refuse.Code, e.Refuse.Words)
		}
	}
	if got.Tasks[0].At != 5 || len(got.Applied) != 1 {
		t.Fatalf("after the pass task a stands at step %d with %d keys spent; want step 5 and the pass's key", got.Tasks[0].At, len(got.Applied))
	}
}
