package workflow

import (
	"reflect"
	"slices"
	"testing"
)

// The settle of a task that runs and waits for its attestation, with its join ready, at a step whose
// work does not stand (no completion, and no reviewer's own approval): one that implements nothing
// rejoins its inputs, on main or not. One that implements and waits at its review has that review
// entered again where its work is not on main, and a person's approval its reviewer's row holds,
// given before any report, stays to decide the reviewer's next report; on main it moves on as a
// merged task. At any other step it keeps waiting. The leancopy comparison replays the rejoin, the
// re-entry, the decided report and the undecided re-entry (step_lean_test.go's unstood_* cases), so a
// change here changes those cases' Go side too.

func wuImpl() LineStep {
	return LineStep{Phase: Implementing, Role: Implementer, Claim: "i", Implements: true}
}

func wuTest() LineStep { return LineStep{Phase: Testing, Role: Tester, Claim: "q", Attests: true} }

func wuReview() LineStep {
	return LineStep{Phase: Reviewing, Role: Reviewer, Claim: "r", Attests: true}
}

func wuMerge() LineStep { return LineStep{Phase: Merging, Role: Merger, Claim: "g"} }

func wuDone() Task {
	return Task{ID: "d", Line: []LineStep{wuImpl()}, At: 1, State: TaskDone, PassedHead: "hd", JoinedHead: "hd"}
}

// wuAttester is m, which implements nothing and needs d, done at hd: it tested d, and it runs and
// waits for its attestation at its reviewer (place 2, attesting d) for its merge's gate, joined at hd,
// the read of its own head hm standing, its own pull request in pull at hm. rows are m's reviewer's.
func wuAttester(pull string, rows ...Row) State {
	return State{Generation: 3, Attests: true, RunningAgentsKnown: true,
		Tasks: []Task{wuDone(), {ID: "m", Line: []LineStep{wuTest(), wuReview(), wuMerge()}, At: 2, State: TaskRunning,
			Wait: WaitAttestation, Needs: []string{"d"}, JoinedHead: "hm", JoinedInputs: []Input{{Key: "d", Head: "hd"}, {Key: "head:m", Head: "hm"}},
			ReadComparedKnown: true, ReadCompared: []Input{{Key: "d", Head: "hd"}}, PullState: pull, PullHead: "hm"}},
		Runs: []Run{
			{Task: "m", Place: 1, Role: Tester, Claim: "q", Entry: 1, Given: true, Phase: Testing},
			{Task: "m", Place: 2, Role: Reviewer, Claim: "r", Entry: 1, Given: true, Phase: Reviewing}},
		Rows: rows}
}

// wuTesterAttester is m as wuAttester has it, but its line tests d and merges, and it waits for its
// attestation at its tester (place 1), whose row is not written.
func wuTesterAttester() State {
	return State{Generation: 3, Attests: true, RunningAgentsKnown: true,
		Tasks: []Task{wuDone(), {ID: "m", Line: []LineStep{wuTest(), wuMerge()}, At: 1, State: TaskRunning,
			Wait: WaitAttestation, Needs: []string{"d"}, JoinedHead: "hm", JoinedInputs: []Input{{Key: "d", Head: "hd"}, {Key: "head:m", Head: "hm"}},
			ReadComparedKnown: true, ReadCompared: []Input{{Key: "d", Head: "hd"}}, PullState: PullRequestOpen, PullHead: "hm"}},
		Runs: []Run{{Task: "m", Place: 1, Role: Tester, Claim: "q", Entry: 1, Given: true, Phase: Testing}}}
}

func wuImplemented() Row {
	return Row{Task: "z", Place: 1, Role: Implementer, Claim: "i", Commit: "h1", Summary: "implemented", Record: "z-impl",
		Version: 1, Report: `{"head":"h1"}`, Session: "s-impl", Completed: 3}
}

// wuGate is z, which implements and merges: its implementer passed at h1, and it runs and waits at
// its reviewer (place 2, attesting z) for its merge's gate. The reviewer's own approval at h1 passed
// z there (Evidence), and the reviewer's row now holds decision and no completion, no Commit and no
// Record. Its own pull request is open at h1, clean, and the read of h1 stands.
func wuGate(decision ReviewDecision) State {
	return State{Generation: 3, Attests: true, RunningAgentsKnown: true,
		PullRequest: PullRequest{State: PullRequestOpen, Head: "h1", Repo: "o/r", Number: 12, Task: "z", MergeState: MergeStateClean},
		Tasks: []Task{{ID: "z", Line: []LineStep{wuImpl(), wuReview(), wuMerge()}, At: 2, State: TaskRunning,
			Wait: WaitAttestation, PassedHead: "h1", JoinedHead: "h1", JoinedInputs: []Input{{Key: "head:z", Head: "h1"}},
			ReadComparedKnown: true, PullState: PullRequestOpen, PullHead: "h1", PullRepo: "o/r", PullNumber: 12}},
		Runs: []Run{
			{Task: "z", Place: 1, Role: Implementer, Claim: "i", Entry: 1, Given: true, Phase: Implementing},
			{Task: "z", Place: 2, Role: Reviewer, Claim: "r", Entry: 1, Given: true, Phase: Reviewing}},
		Rows:     []Row{wuImplemented(), {Task: "z", Place: 2, Role: Reviewer, Claim: "r", Decision: decision}},
		Evidence: []Attestation{{Task: "z", Attester: "z", Position: 2, Entry: 1, SourceHead: "h1", ReadHead: "h1", Verdict: VerdictPass}}}
}

// wuReviewerReport is z's reviewer's report at h1 on the entry the re-entry raises, entry 2.
func wuReviewerReport() Report {
	return Report{Key: "z-review", Claim: "r", Role: Reviewer, Task: "z", Generation: 3, Serving: 3, Entry: 2, Commit: "h1",
		Summary: "reviewed", Body: `{"head":"h1"}`, Record: "z-review", Version: 1, Session: "s-rev"}
}

func wuPersonsApproval() ReviewDecision {
	return ReviewDecision{State: DecisionApproved, Head: "h1", Person: true}
}

// wuTesterGate is z as wuGate has it, but its line tests z at place 2, its gate step, then merges, and
// its tester's row is claimed with no completion. The tester's pass of z at h1 stands as evidence, so
// a move on from the tester would pass the gate into the merge.
func wuTesterGate() State {
	s := wuGate(ReviewDecision{})
	s.Tasks[0].Line = []LineStep{wuImpl(), wuTest(), wuMerge()}
	s.Runs[1] = Run{Task: "z", Place: 2, Role: Tester, Claim: "q", Entry: 1, Given: true, Phase: Testing}
	s.Rows[1] = Row{Task: "z", Place: 2, Role: Tester, Claim: "q"}
	return s
}

// wuGateOnMain is wuGate with the person's approval and z's own pull request merged to main.
func wuGateOnMain() State {
	s := wuGate(wuPersonsApproval())
	s.PullRequest.State = PullRequestMerged
	s.Tasks[0].PullState = PullRequestMerged
	return s
}

// wuRejoined fails unless the settle sent m back to its tester, its first attesting place: running,
// waiting for the join of its next attempt, a pass counted, and the join asked.
func wuRejoined(t *testing.T, s State, effects []Effect, from Phase) {
	t.Helper()
	if m := s.Tasks[1]; m.At != 1 || m.State != TaskRunning || m.Wait != WaitJoin || m.Pass != 1 || m.JoinAttempt != 1 {
		t.Errorf("the settle left m at %d, %s, wait %q, pass %d, join attempt %d; want it rejoined: at 1, running, wait join, pass 1, attempt 1",
			m.At, m.State, m.Wait, m.Pass, m.JoinAttempt)
	}
	want := Join{Task: "m", Attempt: 1, Role: Tester, Place: 1, Phase: Testing, From: from}
	if !slices.ContainsFunc(effects, func(e Effect) bool {
		got := e.Join
		got.Reason = ""
		return e.Kind == EffectJoin && got == want
	}) {
		t.Errorf("the settle asked no join %+v: %+v", want, effects)
	}
}

// wuReentered fails unless the settle entered z's review again: running at its reviewer with no
// wait and no pass counted, the reviewer's start of a new entry (2) owed, the implementer's row and
// run as they were and nothing owed for it, and the reviewer's row with no completion and decision.
func wuReentered(t *testing.T, s State, decision ReviewDecision) {
	t.Helper()
	z := s.Tasks[0]
	if z.At != 2 || z.State != TaskRunning || z.Wait != "" || z.Pass != 0 || z.JoinAttempt != 0 {
		t.Fatalf("the settle left z at %d, %s, wait %q, pass %d, join attempt %d; want its review entered again: at 2, running, no wait, pass 0, attempt 0",
			z.At, z.State, z.Wait, z.Pass, z.JoinAttempt)
	}
	var owed []Owed
	for _, o := range s.Owed {
		o.Effect = 0
		owed = append(owed, o)
	}
	if want := []Owed{{Claim: "r", Task: "z", Place: 2, Role: Reviewer, Entry: 2}}; !reflect.DeepEqual(owed, want) {
		t.Errorf("the settle owes %+v; want only the reviewer's start of entry 2, %+v", owed, want)
	}
	if run, ok := entryRun(s.Runs, "z", 2, Reviewer); !ok || run.Entry != 2 || !run.Given || run.Claim != "r" {
		t.Errorf("z's reviewer run is %+v (found %t); want entry 2, given, claim r", run, ok)
	}
	if run, ok := entryRun(s.Runs, "z", 1, Implementer); !ok || run.Entry != 1 || !run.Given {
		t.Errorf("z's implementer run is %+v (found %t); want it untouched: entry 1, given", run, ok)
	}
	if row, ok := rowOf(s.Rows, "z", 1, Implementer); !ok || !reflect.DeepEqual(row, wuImplemented()) {
		t.Errorf("z's implementer row is %+v (found %t); want it untouched, %+v", row, ok, wuImplemented())
	}
	row, ok := rowOf(s.Rows, "z", 2, Reviewer)
	if !ok || row.Completed != 0 || row.Commit != "" || row.Record != "" || !reflect.DeepEqual(row.Decision, decision) {
		t.Errorf("z's reviewer row is %+v (found %t); want no completion, no Commit, no Record and decision %+v", row, ok, decision)
	}
}

func wuRefused(effects []Effect) bool {
	return slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectRefuse })
}

func TestWorkUnstoodTable(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		start State
		check func(t *testing.T, s State, effects []Effect)
	}{
		// Catches the unstood skip kept for a task that implements nothing, or the unstood clause
		// missing from the rejoin: no row at m's reviewer is no work that stands.
		{name: "rejoins_unwritten_reviewer_row", start: wuAttester(PullRequestOpen),
			check: func(t *testing.T, s State, effects []Effect) { wuRejoined(t, s, effects, Reviewing) }},
		// The same at a tester's step: a row of any role not written stands not.
		{name: "rejoins_unwritten_tester_row", start: wuTesterAttester(),
			check: func(t *testing.T, s State, effects []Effect) { wuRejoined(t, s, effects, Testing) }},
		// Catches a person's approval read as work that stands: with no report it decides nothing.
		{name: "rejoins_persons_approval_unreported",
			start: wuAttester(PullRequestOpen, Row{Task: "m", Place: 2, Role: Reviewer, Claim: "r",
				Decision: ReviewDecision{State: DecisionApproved, Head: "hm", Person: true}}),
			check: func(t *testing.T, s State, effects []Effect) { wuRejoined(t, s, effects, Reviewing) }},
		// Catches an on-main guard on the unstood rejoin: m implements nothing, so its rejoin sends
		// none of its merged work back.
		{name: "rejoins_on_main", start: wuAttester(PullRequestMerged),
			check: func(t *testing.T, s State, effects []Effect) { wuRejoined(t, s, effects, Reviewing) }},
		// Catches the unstood skip kept for a task that implements, and keepHeldApproval left to
		// a completed row alone (awaitsReport): the person's approval would be cleared.
		{name: "implementer_reenters_review", start: wuGate(wuPersonsApproval()), check: func(t *testing.T, s State, _ []Effect) {
			wuReentered(t, s, wuPersonsApproval())
		}},
		// Catches the person's approval lost at the re-entry, or the wait left on z (the report would
		// be refused ATTESTATION_WAITING): the approval decides the reviewer's report at h1, and z
		// passes its review into its merge (place 3).
		{name: "persons_approval_decides_reentered_report", start: wuGate(wuPersonsApproval()),
			check: func(t *testing.T, s State, _ []Effect) {
				wuReentered(t, s, wuPersonsApproval())
				out, effects := Step(s, NewReport(400, wuReviewerReport()))
				if wuRefused(effects) {
					t.Fatalf("the reviewer's report was refused: %+v", effects)
				}
				if z := out.Tasks[0]; z.At != 3 || z.State != TaskRunning || z.Wait != "" {
					t.Errorf("the report left z at %d, %s, wait %q; want it past its review at its merge, place 3", z.At, z.State, z.Wait)
				}
				row, _ := rowOf(out.Rows, "z", 2, Reviewer)
				if row.Completed != 400 || row.Commit != "h1" || !reflect.DeepEqual(row.Decision, wuPersonsApproval()) {
					t.Errorf("the report left z's reviewer row completed %d, commit %q, decision %+v; want 400, h1 and %+v",
						row.Completed, row.Commit, row.Decision, wuPersonsApproval())
				}
			}},
		// The control of the case above: with no decision on the row, the re-entry keeps none, and the
		// same report leaves the round undecided, z at its review.
		{name: "undecided_reentry_keeps_no_decision", start: wuGate(ReviewDecision{}), check: func(t *testing.T, s State, _ []Effect) {
			wuReentered(t, s, ReviewDecision{})
			out, effects := Step(s, NewReport(400, wuReviewerReport()))
			if wuRefused(effects) {
				t.Fatalf("the reviewer's report was refused: %+v", effects)
			}
			if z := out.Tasks[0]; z.At != 2 || z.State != TaskRunning || z.Wait != "" {
				t.Errorf("the report left z at %d, %s, wait %q; want it at its review, place 2, its round undecided", z.At, z.State, z.Wait)
			}
		}},
		// Catches keepHeldApproval keeping a decision that is no approval: a person's request for
		// changes on the unstood row is cleared by the entry.
		{name: "reentry_clears_persons_changes_request",
			start: wuGate(ReviewDecision{State: DecisionChangesRequested, Head: "h1", Body: "fix it", Person: true}),
			check: func(t *testing.T, s State, _ []Effect) { wuReentered(t, s, ReviewDecision{}) }},
		// Catches awaitsReport without its person check: the reviewer's own approval of an older head,
		// with no completion, passes no head and is cleared by the re-entry.
		{name: "reentry_clears_own_approval_of_older_head",
			start: wuGate(ReviewDecision{State: DecisionApproved, Head: "h0"}),
			check: func(t *testing.T, s State, _ []Effect) { wuReentered(t, s, ReviewDecision{}) }},
		// The control: the reviewer's own approval of the head stands with no completion, so z
		// passes its gate into its merge as before the change.
		{name: "own_approval_moves_on", start: wuGate(ReviewDecision{State: DecisionApproved, Head: "h1"}),
			check: func(t *testing.T, s State, _ []Effect) {
				if z := s.Tasks[0]; z.At != 3 || z.State != TaskRunning || z.Wait != "" || z.Pass != 0 {
					t.Errorf("the settle left z at %d, %s, wait %q, pass %d; want it through its gate at its merge, place 3, pass 0",
						z.At, z.State, z.Wait, z.Pass)
				}
			}},
		// Catches the fall-through of work that does not stand at a step that is not a review: z
		// implements and waits at its tester, its gate step, whose row is not completed, so it keeps
		// waiting there and nothing is emitted, though a move on would pass its gate.
		{name: "implementer_at_tester_keeps_waiting", start: wuTesterGate(), check: func(t *testing.T, s State, effects []Effect) {
			if z := s.Tasks[0]; !reflect.DeepEqual(z, wuTesterGate().Tasks[0]) {
				t.Errorf("the settle left z %+v; want it as it was, waiting at its tester, %+v", z, wuTesterGate().Tasks[0])
			}
			if len(effects) != 0 {
				t.Errorf("the settle emitted %v; want nothing", effectKindsOf(effects))
			}
		}},
		// z's own pull request merged to main: its review is not entered again, and z moves on by the
		// rule of a merged task, with the person's approval and no report on its row: through its gate
		// into its merge (place 3), where the merge already made is taken.
		{name: "on_main_moves_on_into_merge", start: wuGateOnMain(), check: func(t *testing.T, s State, effects []Effect) {
			if z := s.Tasks[0]; z.At != 3 || z.State != TaskVerifying || z.Wait != "" {
				t.Errorf("the settle left z at %d, %s, wait %q; want it at its merge, place 3, verifying, no wait", z.At, z.State, z.Wait)
			}
			if kinds, want := effectKindsOf(effects), []EffectKind{EffectNotice, EffectTakeMerge, EffectEndStep}; !reflect.DeepEqual(kinds, want) {
				t.Errorf("the settle emitted %v; want %v", kinds, want)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			settled, effects := Step(c.start, NewSettle(300))
			c.check(t, settled, effects)
		})
	}
}

// TestReportAtTimeZeroStands catches a report's completion written as its event's time alone: a
// report taken at time 0 would leave its row not completed, its work not standing.
func TestReportAtTimeZeroStands(t *testing.T) {
	t.Parallel()
	s, effects := Step(atTesting(), NewReport(0, testerPass()))
	if wuRefused(effects) {
		t.Fatalf("the tester's report was refused: %+v", effects)
	}
	if row, ok := rowOf(s.Rows, "a", 3, Tester); !ok || row.Completed != 1 {
		t.Errorf("the report at time 0 left the tester's row %+v (found %t); want it completed at 1", row, ok)
	}
}
