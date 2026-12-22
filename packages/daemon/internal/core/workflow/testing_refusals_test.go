package workflow

import (
	"reflect"
	"testing"
)

// A tester's report whose test record carries a serial is judged as it was sent: every refusal of
// its verdict twin, the same report with no serial, refuses it with the same effects and leaves the
// same state, FAILED_INPUTS_ON_MAIN included. The serial changes only what a taken report does.
func TestTestingSerialReportIsRefusedAsItsVerdictTwin(t *testing.T) {
	t.Parallel()
	allYes := statesHeld("a", "h2", true, []string{"unit"}, yes("unit"))
	at := statesTesting(allYes)
	report := func(change func(*Report)) Report {
		if change == nil {
			return testerPass()
		}
		return testerReport(change)
	}
	failing := func(r *Report) { r.Verdict, r.Summary, r.Body = VerdictFail, "tests fail", failBody }
	ownOnMain := with(at, func(s *State) { s.PullRequest.State, s.Tasks[0].PullState = PullRequestMerged, PullRequestMerged })
	inputOnMain := with(attesting(), func(s *State) { s.Tasks[0].PullState = PullRequestMerged })
	for _, c := range []struct {
		name, code string
		start      State
		report     Report
	}{
		{"a return below 0", "INVALID_RETURN_TO", at, report(func(r *Report) { r.ReturnTo = -1 })},
		{"a stale generation", "HANDOFF_STALE_GENERATION", at, report(func(r *Report) { r.Serving = 2 })},
		{"a claim that serves no run", "HANDOFF_NO_RUN", at, report(func(r *Report) { r.Serving = 0 })},
		{"a task the plan does not hold", "HANDOFF_NOT_CURRENT_PHASE", at, report(func(r *Report) { r.Task = "z" })},
		{"a passed task", "HANDOFF_NOT_CURRENT_PHASE", with(at, func(s *State) { s.Tasks[0].State = TaskPassed }), report(nil)},
		{"another claim of the role", "HANDOFF_NOT_THE_STEPS_WORKER", at, report(func(r *Report) { r.Claim = cTester2 })},
		{"a run a refused start superseded", "HANDOFF_RUN_SUPERSEDED", with(at, func(s *State) {
			s.Owed = []Owed{{Effect: 1, Claim: cTester, Task: "a", Place: 3, Role: Tester, Entry: 2}}
			s.LastEffect = 1
		}), report(nil)},
		{"a stale entry at another head", "HANDOFF_STALE_ENTRY", with(staleTester(), func(s *State) { s.Tested = []TestedStates{allYes} }),
			report(func(r *Report) { r.Commit = "h1" })},
		{"a lingering tree", "TREE_LINGERING", with(at, func(s *State) { s.Lingers = true }), report(nil)},
		{"a return to a step not before the tester's", "RETURN_REFUSED", at, report(func(r *Report) { r.ReturnTo = 3 })},
		{"a head a landed merge forward replaced", "HANDOFF_HEAD_MERGED_FORWARD", fenced(landed), report(func(r *Report) { r.Commit = "h1" })},
		{"a fail of a task whose work is on main", "FAILED_INPUTS_ON_MAIN", ownOnMain, report(failing)},
		{"a fail naming only inputs on main", "FAILED_INPUTS_ON_MAIN", inputOnMain, cReport(func(r *Report) { cFail(r); r.FailedTasks = []string{"a"} })},
		{"failed tasks of a step that attests none", "FAILED_TASKS_UNEXPECTED", at, report(func(r *Report) { r.FailedTasks = []string{"b"} })},
		{"a pass naming failed inputs", "FAILED_TASKS_NEED_FAILURE", attesting(), cReport(func(r *Report) { r.FailedTasks = []string{"a"} })},
		{"a failed task that is no input", "FAILED_TASK_INVALID", attesting(), cReport(func(r *Report) { cFail(r); r.FailedTasks = []string{"z"} })},
		{"a fail of several inputs naming none", "FAILED_TASKS_REQUIRED", attesting(), cReport(cFail)},
		{"a step waiting for its join", "ATTESTATION_WAITING", with(attesting(), func(s *State) { s.Tasks[2].Wait = WaitJoin }), cReport(nil)},
		{"an input running again", "ATTESTATION_INPUT_RUNNING", with(attesting(), func(s *State) { s.Tasks[1].State = TaskRunning }), cReport(nil)},
		{"a read of another join attempt", "ATTESTATION_STALE_READ", attesting(), cReport(func(r *Report) { r.Read.Attempt = 0 })},
		{"a head with no proof of its inputs", "ATTESTATION_OLD_HEAD", attesting(), cReport(func(r *Report) { r.Read = AttestationRead{} })},
		{"no test report", "HANDOFF_REPORT_REQUIRED", at, report(func(r *Report) { r.Body = "" })},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			want, wantEffects := Step(c.start, NewReport(200, c.report))
			if n := len(wantEffects); n == 0 || wantEffects[n-1].Kind != EffectRefuse || wantEffects[n-1].Refuse.Code != c.code {
				t.Fatalf("the verdict twin emitted\n%s\nwant its last effect a refusal %s", encoded(wantEffects), c.code)
			}
			for _, serial := range []int64{0, 3} {
				r := c.report
				r.Serial, r.SerialKnown = serial, true
				got, effects := Step(c.start, NewReport(200, r))
				if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(effects, wantEffects) {
					t.Errorf("with serial %d the report left\n%s\nemitting\n%s\nwant its verdict twin's\n%s\nemitting\n%s",
						serial, encoded(got), encoded(effects), encoded(want), encoded(wantEffects))
				}
			}
		})
	}
}

func TestTestingSerialReportDropsRetroRating(t *testing.T) {
	start := statesTesting(statesHeld("a", "h2", true, []string{"unit"}, yes("unit")))
	report := testerReport(func(r *Report) { r.Serial, r.SerialKnown = 3, true })
	want, wantEffects := Step(start, NewReport(200, report))
	if len(want.Applied) != 1 || want.Applied[0].Key != report.Key {
		t.Fatalf("the unrated test report was not accepted: %s", encoded(wantEffects))
	}
	report.Rating, report.Reason = 3, "A rating is only recorded for a retro."
	got, effects := Step(start, NewReport(200, report))
	if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(effects, wantEffects) {
		t.Fatalf("a rating changed the test report: got %s, want %s", encoded(effects), encoded(wantEffects))
	}
}
