package workflow

import (
	"testing"
)

// placeZeroState is a plan of two tasks after a version took t's merge off its line while t was
// stopped: t runs again at its implementer step and holds its earlier merger run, of entry 1 under
// tClaim, at place 0, where the loader reads a run whose place a later plan left off its task's line,
// recorded at merging. m stands at its merge, whose merger run of entry 2 under mClaim is open with
// no completed row; withM false leaves m's merger run unstarted. m's own pull request is in state
// pull, none for "".
func placeZeroState(tClaim, mClaim, pull string, withM bool) State {
	impl := LineStep{Phase: Implementing, Role: Implementer, Claim: "i", Implements: true, Type: TypeImplementation}
	m := Task{ID: "m", Line: []LineStep{{Phase: Implementing, Role: Implementer, Claim: "i2", Implements: true, Type: TypeImplementation},
		{Phase: Merging, Role: Merger, Claim: mClaim}}, At: 2, State: TaskRunning, PullState: pull}
	if pull != "" {
		m.PullHead = "m1"
	}
	runs := []Run{
		{Task: "t", Place: 0, Role: Merger, Claim: tClaim, Entry: 1, Given: true, Phase: Merging},
		{Task: "t", Place: 1, Role: Implementer, Claim: "i", Entry: 1, Given: true, Phase: Implementing},
	}
	if withM {
		runs = append(runs, Run{Task: "m", Place: 2, Role: Merger, Claim: mClaim, Entry: 2, Given: true, Phase: Merging})
	}
	return State{
		Issue: "L-7", Tree: "L-1", Generation: 3, Owner: "L-1/architect", MovedAt: 100,
		Tasks: []Task{{ID: "t", Line: []LineStep{impl}, At: 1, State: TaskRunning}, m},
		Runs:  runs,
	}
}

// placeZeroReport is t's late merger completion under claim at entry, naming task t, whose line gives
// the merger no place.
func placeZeroReport(claim string, entry int64) Report {
	return Report{Key: "late-merger", Claim: claim, Role: Merger, Task: "t", Generation: 3, Serving: 3, Entry: entry,
		Commit: "t1", Summary: "merged", Record: "rec-t", Version: 1, Session: "s-t"}
}

// A report whose role works no step of its task (rolePlace 0) reads and writes its own run's row:
// the run reportedRun names, where it is a run of that task and role, never the role's newest run
// of another task. t's late merger completion, of entry 0 (a start of no entry), leaves m's merge
// row and step record alone whether m holds a pull request or not: under the merger's one claim,
// which reportedRun reads as m's newer run, it is refused, nothing written; under a claim of t's own
// it completes t's row. The control: t's own run as the merger's newest, which the read before took
// too, still completes t's row.
//
// The worker and entry checks read the role's newest run of the issue: where that run is m's under
// another claim, t's report under its own claim is refused HANDOFF_NOT_THE_STEPS_WORKER, naming m's
// claim, unspent and nothing written, though its own run is t's; under the merger's one claim, a
// report naming t's entry 1 against m's newest entry 2, with no merger running at t's phase, is
// refused HANDOFF_NOT_CURRENT_PHASE, unspent and nothing written.
//
// The fault it catches is the place-0 report read on the role's newest run of the issue
// (roleEntryRun): t's completion takes m's merge row and names m's step, so m stalls at its merge
// with no pull request and, holding one, its merge reads as completed.
func TestAPlaceZeroReportReadsItsOwnRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		start   State
		report  Report
		refusal string
		words   string
		unspent bool
		tRow    bool
	}{
		{name: "the merger's one claim, m holds no pull request", start: placeZeroState("merger", "merger", "", true),
			report: placeZeroReport("merger", 0), refusal: "HANDOFF_NOT_CURRENT_PHASE"},
		{name: "the merger's one claim, m holds an open pull request", start: placeZeroState("merger", "merger", PullRequestOpen, true),
			report: placeZeroReport("merger", 0), refusal: "HANDOFF_NOT_CURRENT_PHASE"},
		{name: "t's run of its own claim, m's of none", start: placeZeroState("c", "", "", true),
			report: placeZeroReport("c", 0), tRow: true},
		{name: "the merger's one claim, the report names t's entry", start: placeZeroState("merger", "merger", "", true),
			report: placeZeroReport("merger", 1), refusal: "HANDOFF_NOT_CURRENT_PHASE",
			words: notCurrentPhaseWords(Merger, Implementing, "L-7"), unspent: true},
		{name: "t's run of its own claim, m's newest of the merger's", start: placeZeroState("c", "merger", "", true),
			report: placeZeroReport("c", 0), refusal: "HANDOFF_NOT_THE_STEPS_WORKER",
			words: notTheStepsWorkerWords("c", Merger, "L-7", "merger"), unspent: true},
		{name: "t's run of its own claim, m's newest of the merger's, the report names t's entry",
			start: placeZeroState("c", "merger", "", true), report: placeZeroReport("c", 1), refusal: "HANDOFF_NOT_THE_STEPS_WORKER",
			words: notTheStepsWorkerWords("c", Merger, "L-7", "merger"), unspent: true},
		{name: "control: t's run is the merger's newest", start: placeZeroState("merger", "merger", "", false),
			report: placeZeroReport("merger", 0), tRow: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			next, effects := Step(tc.start, NewReport(200, tc.report))
			if row := rowAt(next.Rows, "m", 2, Merger); row.Completed != 0 || row.Record != "" {
				t.Errorf("m's merge row = completed %d, record %q; want it untouched: t's report is no report of m's run", row.Completed, row.Record)
			}
			refusal, words := "", ""
			var stepped []StepRecord
			for _, e := range effects {
				switch e.Kind {
				case EffectRefuse:
					refusal, words = e.Refuse.Code, e.Refuse.Words
				case EffectReportStep:
					stepped = append(stepped, e.Step)
				}
			}
			if refusal != tc.refusal {
				t.Errorf("the report was refused %q, want %q (effects %v)", refusal, tc.refusal, effectKindsOf(effects))
			}
			if tc.words != "" && words != tc.words {
				t.Errorf("the refusal's words = %q, want %q", words, tc.words)
			}
			if unspent := len(next.Applied) == 0; unspent != tc.unspent {
				t.Errorf("the report left applied %+v; want its key unspent: %t", next.Applied, tc.unspent)
			}
			row := rowAt(next.Rows, "t", 0, Merger)
			if !tc.tRow {
				if len(next.Rows) != 0 || len(stepped) != 0 {
					t.Errorf("the refused report wrote rows %+v and step records %+v, want none", next.Rows, stepped)
				}
				return
			}
			if row.Completed != 200 || row.Record != "rec-t" || row.Claim != tc.report.Claim {
				t.Errorf("t's own row = completed %d, record %q, claim %q; want t's report on it: completed 200, rec-t, %q",
					row.Completed, row.Record, row.Claim, tc.report.Claim)
			}
			if want := (StepRecord{Task: "t", Place: 0, Role: Merger, Claim: tc.report.Claim, Entry: 1, Record: "rec-t"}); len(stepped) != 1 || stepped[0] != want {
				t.Errorf("the step records = %+v, want t's own run's alone: %+v", stepped, want)
			}
		})
	}
}

// The worker and entry identify an acceptance run of a, not of b. Task b has no acceptance step,
// so its report site has no run and stays on b's place-zero row, not a's acceptance row.
func TestAPlaceZeroReportCannotUseAnotherTasksAcceptanceRun(t *testing.T) {
	t.Parallel()
	const role, worker = "acceptance", "acceptance-worker"
	s := State{
		Generation: 3,
		Tasks: []Task{
			{ID: "a", At: 3, State: TaskRunning, Line: []LineStep{
				{Phase: Implementing, Role: Implementer},
				{Phase: Reviewing, Role: Reviewer},
				{Phase: Accepting, Role: role, Claim: worker},
			}},
			{ID: "b", At: 1, State: TaskRunning, Line: []LineStep{{Phase: Implementing, Role: Implementer}}},
		},
		Runs: []Run{{Task: "a", Place: 3, Phase: Accepting, Role: role, Claim: worker, Entry: 1, Given: true}},
		Rows: []Row{{Task: "a", Place: 3, Role: role, Claim: worker}},
	}
	report := Report{Key: "worker-acceptance", Task: "b", Role: role, Claim: worker, Generation: 3, Serving: 3,
		Entry: 1, Verdict: VerdictPass}
	site, found := ReportSiteOf(s, report)
	if !found || site.Task != 1 || site.Place != 0 || site.Ran || site.Entry != (Run{}) ||
		site.Row.Task != "b" || site.Row.Place != 0 || site.Row.Role != role {
		t.Fatalf("report site = %+v, found %t; want b's place-zero row with no run", site, found)
	}
}

// placeZeroRaceState is t after a plan version took its test step off its line: t runs again at its
// implementer step and holds its tester run of entry 1 under claim c at place 0, recorded at testing.
// m stands at its test step, whose worker is c too; with mStarted its tester run of entry 2 under c
// has started, given and not reported, as it can between the route's read of t's late pass and the
// core's apply of it.
func placeZeroRaceState(mStarted bool) State {
	impl := LineStep{Phase: Implementing, Role: Implementer, Claim: "i", Implements: true, Type: TypeImplementation}
	m := Task{ID: "m", Line: []LineStep{{Phase: Implementing, Role: Implementer, Claim: "i2", Implements: true, Type: TypeImplementation},
		{Phase: Testing, Role: Tester, Claim: "c"}}, At: 2, State: TaskRunning}
	runs := []Run{
		{Task: "t", Place: 0, Role: Tester, Claim: "c", Entry: 1, Given: true, Phase: Testing},
		{Task: "t", Place: 1, Role: Implementer, Claim: "i", Entry: 1, Given: true, Phase: Implementing},
	}
	if mStarted {
		runs = append(runs, Run{Task: "m", Place: 2, Role: Tester, Claim: "c", Entry: 2, Given: true, Phase: Testing})
	}
	return State{
		Issue: "L-7", Tree: "L-1", Generation: 3, Owner: "L-1/architect", MovedAt: 100,
		Tasks: []Task{{ID: "t", Line: []LineStep{impl}, At: 1, State: TaskRunning}, m},
		Runs:  runs,
	}
}

// The route reads the runs before it writes the handoff record and the core applies the report
// after, so the core judges a report whose role works no step of its task on the runs as they stand
// at the apply. m's test step started under the tester's claim in between: t's late pass naming t's
// entry 1, against the tester's newest entry 2 with no tester running at t's phase, is refused
// HANDOFF_NOT_CURRENT_PHASE, unspent; naming no entry, its own run is m's, no run of t, so it is
// refused HANDOFF_NOT_CURRENT_PHASE, spent. Neither writes a row or names a step of t or m. The
// control: on the runs the route read, before m's test step started, the pass completes t's row.
func TestAPlaceZeroReportIsJudgedOnTheRunsAtApply(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		mStarted bool
		entry    int64
		refusal  string
		unspent  bool
	}{
		{name: "m's test step started, the pass names t's entry", mStarted: true, entry: 1, refusal: "HANDOFF_NOT_CURRENT_PHASE", unspent: true},
		{name: "m's test step started, the pass names no entry", mStarted: true, entry: 0, refusal: "HANDOFF_NOT_CURRENT_PHASE"},
		{name: "control: m's test step not started", entry: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			report := Report{Key: "late-tester", Claim: "c", Role: Tester, Task: "t", Generation: 3, Serving: 3, Entry: tc.entry,
				Commit: "t1", Verdict: VerdictPass, Summary: "passed", Record: "rec-t", Version: 1, Session: "s-t", Body: "tested"}
			next, effects := Step(placeZeroRaceState(tc.mStarted), NewReport(200, report))
			if row := rowAt(next.Rows, "m", 2, Tester); row.Completed != 0 || row.Record != "" {
				t.Errorf("m's test row = completed %d, record %q; want it untouched: t's pass is no report of m's run", row.Completed, row.Record)
			}
			refusal, words := "", ""
			var stepped []StepRecord
			for _, e := range effects {
				switch e.Kind {
				case EffectRefuse:
					refusal, words = e.Refuse.Code, e.Refuse.Words
				case EffectReportStep:
					stepped = append(stepped, e.Step)
				}
			}
			if refusal != tc.refusal {
				t.Errorf("the pass was refused %q, want %q (effects %v)", refusal, tc.refusal, effectKindsOf(effects))
			}
			if want := notCurrentPhaseWords(Tester, Implementing, "L-7"); tc.refusal != "" && words != want {
				t.Errorf("the refusal's words = %q, want %q", words, want)
			}
			if unspent := len(next.Applied) == 0; unspent != tc.unspent {
				t.Errorf("the pass left applied %+v; want its key unspent: %t", next.Applied, tc.unspent)
			}
			if tc.refusal != "" {
				if len(next.Rows) != 0 || len(stepped) != 0 {
					t.Errorf("the refused pass wrote rows %+v and step records %+v, want none", next.Rows, stepped)
				}
				return
			}
			if row := rowAt(next.Rows, "t", 0, Tester); row.Completed != 200 || row.Record != "rec-t" || row.Verdict != VerdictPass {
				t.Errorf("t's own row = completed %d, record %q, verdict %q; want the pass on it: completed 200, rec-t, pass",
					row.Completed, row.Record, row.Verdict)
			}
			if want := (StepRecord{Task: "t", Place: 0, Role: Tester, Claim: "c", Entry: 1, Record: "rec-t"}); len(stepped) != 1 || stepped[0] != want {
				t.Errorf("the step records = %+v, want t's own run's alone: %+v", stepped, want)
			}
		})
	}
}
