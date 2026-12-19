package workflow

import (
	"reflect"
	"slices"
	"testing"
)

// settleAttestations repeats its whole pass (the finish, then the rejoins, the gate reads and the
// moves) until a pass changes nothing, so no settle ends where one more settle with nothing between
// would move a task: on a quiet issue no next settle comes to move it. Each case is the state of the
// same name in the Lean copy's Witnesses/SettleAgain.lean (wAs, wBs, wCs: the issue's own pull
// request's event at hw, then the settle at 5; wHold). One pass moves u to passed and leaves t passed
// with its attestation complete (FinishOwed), passed with its join ready and no longer current
// (StaleJoinUnrejoined), or waiting for attestation with its work standing and failed
// (AttestationReleasable); in wHold it leaves a passed with its attestation complete. The copy proves
// that one more settle with nothing between changes nothing (SettleFixpoint.settle_again).

func sfImplStep() LineStep {
	return LineStep{Phase: Implementing, Role: Implementer, Claim: "i", Implements: true}
}

func sfTestStep() LineStep {
	return LineStep{Phase: Testing, Role: Tester, Claim: "q", Attests: true}
}

// sfPre is the copy's preSpared: w implements and runs, its own pull request merged to main; u tests
// w, waits for its attestation, its test passed w, its own pull request merged at joined; t is the
// dependent of the case.
func sfPre(joined string, t Task, rows []Row, evidence []Attestation) State {
	w := Task{ID: "w", Line: []LineStep{sfImplStep()}, At: 1, State: TaskRunning, PassedHead: "hw", JoinedHead: "hw",
		JoinedInputs: []Input{{Key: "head:w", Head: "hw"}}, PullState: PullRequestMerged, PullHead: "hw"}
	u := Task{ID: "u", Line: []LineStep{sfTestStep()}, At: 1, State: TaskRunning, Wait: WaitAttestation,
		Needs: []string{"w"}, PassedHead: "hu", JoinedHead: joined, JoinedInputs: []Input{{Key: "w", Head: "hw"}},
		PullState: PullRequestMerged, PullHead: joined}
	uPasses := Attestation{Task: "w", Attester: "u", Position: 1, Entry: 2, SourceHead: "hw", ReadHead: "ru",
		Verdict: VerdictPass}
	return State{
		Attests: true, Tasks: []Task{w, u, t},
		Rows: append([]Row{
			{Task: "w", Place: 1, Role: Implementer, Claim: "i", Commit: "hw", Completed: 2},
			{Task: "u", Place: 1, Role: Tester, Claim: "q", Commit: "hu", Verdict: VerdictPass, Completed: 3}}, rows...),
		Evidence:    append(evidence, uPasses),
		PullRequest: PullRequest{State: PullRequestOpen, Head: "hw"},
		Runs: []Run{{Task: "w", Place: 1, Role: Implementer, Claim: "i", Entry: 1, Given: true},
			{Task: "u", Place: 1, Role: Tester, Claim: "q", Entry: 2, Given: true}},
		RunningAgentsKnown: true,
		OpenRuns:           []OpenRun{{Generation: 0, Task: "w", Place: 1, Role: Implementer, Claim: "i", Entry: 1}},
	}
}

// sfPasses is the issue's own pull request's event at hw, for w.
func sfPasses() Event {
	return NewPullRequest(4, PullRequestEvent{Task: "w", Own: true,
		PullRequest: PullRequest{State: PullRequestOpen, Head: "hw"}})
}

// sfPassed is the copy's tA on line: t passed, its join current at u's and w's passed heads, its own
// head read, the read comparing u at hu and w at hw.
func sfPassed(line LineStep) Task {
	return Task{ID: "t", Line: []LineStep{line}, At: 1, State: TaskPassed, Needs: []string{"u"},
		PassedHead: "h", JoinedHead: "h",
		JoinedInputs:      []Input{{Key: "head:t", Head: "h"}, {Key: "u", Head: "hu"}, {Key: "w", Head: "hw"}},
		ReadCompared:      []Input{{Key: "u", Head: "hu"}, {Key: "w", Head: "hw"}},
		ReadComparedKnown: true}
}

// sfAfterEvent is the state the pull request event leaves, which the settle at 5 settles.
func sfAfterEvent(t *testing.T, s State) State {
	t.Helper()
	out, _ := Step(s, sfPasses())
	return out
}

// sfHold is the copy's wHold: a waits for its attestation at its only step, its row completed at h1,
// the read of its head standing for the inputs it needs, none.
func sfHold() State {
	return State{Issue: "LEG-1", Tree: "LEG-1", Generation: 1, Attests: true,
		Tasks: []Task{{ID: "a", Line: []LineStep{sfImplStep()}, At: 1, State: TaskRunning, Wait: WaitAttestation,
			PassedHead: "h1", JoinedHead: "h1", JoinedInputs: []Input{{Key: "head:a", Head: "h1"}},
			ReadComparedKnown: true}},
		Runs: []Run{{Task: "a", Place: 1, Role: Implementer, Claim: "i", Entry: 1, Given: true}},
		Rows: []Row{{Task: "a", Place: 1, Role: Implementer, Claim: "i", Commit: "h1", Completed: 2}}}
}

func TestSettleFixpointTable(t *testing.T) {
	cases := []struct {
		name  string
		start func(t *testing.T) State
		task  int
		want  func(Task) bool
		words string
	}{
		{
			// The copy's wAs (Faults/FinishOwed.lean): t implements, its join and read hold u's pass of w at
			// ru; the pass moves u to passed, so t's attestation is complete; one settle makes t done.
			name: "finish_owed",
			start: func(t *testing.T) State {
				tAs := sfPassed(sfImplStep())
				tAs.JoinedInputs = append([]Input{{Key: "attestation:w:u:1", Head: "ru"}}, tAs.JoinedInputs...)
				tAs.ReadCompared = append([]Input{{Key: "attestation:w:u:1", Head: "ru"}}, tAs.ReadCompared...)
				return sfAfterEvent(t, sfPre("hu", tAs, nil, nil))
			},
			task:  2,
			want:  func(x Task) bool { return x.State == TaskDone },
			words: "done",
		},
		{
			// The copy's wBs (Faults/StaleJoinUnrejoined.lean): t tests, implements nothing and passed; u's join
			// was answered at hj; the pass moves u to passed, so t's join is ready and no longer current; one
			// settle rejoins t.
			name: "stale_join_unrejoined",
			start: func(t *testing.T) State {
				tPasses := Attestation{Task: "w", Attester: "t", Position: 1, Entry: 3, SourceHead: "hw", ReadHead: "rt",
					Verdict: VerdictPass}
				return sfAfterEvent(t, sfPre("hj", sfPassed(sfTestStep()), nil, []Attestation{tPasses}))
			},
			task:  2,
			want:  func(x Task) bool { return x.State == TaskRunning && x.Wait == WaitJoin },
			words: "running, waiting for its join",
		},
		{
			// The copy's wCs (Faults/AttestationReleasable.lean): t tests, waits for its attestation, its own
			// test failed; the pass moves u to passed, so t's join is ready and its work stands and failed; one
			// settle rejoins t.
			name: "attestation_releasable",
			start: func(t *testing.T) State {
				tC := Task{ID: "t", Line: []LineStep{sfTestStep()}, At: 1, State: TaskRunning, Wait: WaitAttestation,
					Needs: []string{"u"}, PassedHead: "h", JoinedHead: "h",
					JoinedInputs: []Input{{Key: "head:t", Head: "h"}, {Key: "u", Head: "hu"}, {Key: "w", Head: "hw"}}}
				tRow := Row{Task: "t", Place: 1, Role: Tester, Claim: "q", Commit: "h", Verdict: VerdictFail, Completed: 3}
				tFails := Attestation{Task: "w", Attester: "t", Position: 1, Entry: 3, SourceHead: "hw", ReadHead: "rt",
					Verdict: VerdictFail}
				return sfAfterEvent(t, sfPre("hu", tC, []Row{tRow}, []Attestation{tFails}))
			},
			task:  2,
			want:  func(x Task) bool { return x.State == TaskRunning && x.Wait == WaitJoin },
			words: "running, waiting for its join",
		},
		{
			// The copy's wHold: the pass moves a past its last place, passed, its attestation complete; one
			// settle makes a done.
			name:  "holds_removal_finish_owed",
			start: func(*testing.T) State { return sfHold() },
			task:  0,
			want:  func(x Task) bool { return x.State == TaskDone },
			words: "done",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := c.start(t)
			out, _ := Step(s, NewSettle(5))
			if got := out.Tasks[c.task]; !c.want(got) {
				t.Fatalf("one settle left %s %s, wait %q; want it %s", got.ID, got.State, got.Wait, c.words)
			}
			// One more settle of the attestations, with nothing between, on the same stepping (so a read this
			// step asked is not asked again, as queueAttestationRead reads), changes neither the state nor the
			// effects: the copy's SettleFixpoint.settle_again.
			st := &stepping{s: s, at: 5}
			st.settleAttestations()
			state, effects := st.s, slices.Clone(st.effects)
			st.settleAttestations()
			if !reflect.DeepEqual(st.s, state) || !reflect.DeepEqual(st.effects, effects) {
				t.Fatalf("a second settle of the attestations moved something: %d effects more, tasks %+v; want none",
					len(st.effects)-len(effects), st.s.Tasks)
			}
		})
	}
}
