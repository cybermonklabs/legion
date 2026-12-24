package workflow

import (
	"reflect"
	"slices"
	"testing"
)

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
