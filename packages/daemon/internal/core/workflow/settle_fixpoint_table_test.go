package workflow

import (
	"reflect"
	"slices"
	"testing"
)

// settleAttestations repeats its whole pass (the finish, then the rejoins, the gate reads and the
// moves) until a pass changes nothing, so no settle ends where one more settle with nothing between
// would move a task: on a quiet issue no next settle comes to move it. The first four cases are states
// of the Lean copy's Witnesses/SettleAgain.lean, settled at 5, where the first pass moves u to passed
// and so makes t finishable or rejoinable (wAs, wBs, wCs: the issue's own pull request's event at hw,
// then the settle), or moves a past its only place and so makes it finishable (wHold); the last adds a
// second task to wHold that needs three passes.

func sfImplStep() LineStep {
	return LineStep{Phase: Implementing, Role: Implementer, Claim: "i", Implements: true}
}

func sfTestStep() LineStep {
	return LineStep{Phase: Testing, Role: Tester, Claim: "q", Attests: true}
}

// sfPre is the copy's preSpared: w implements and runs, its own pull request merged to main; u tests
// w, waits for its attestation, its test passed w, its own pull request merged at joined; t is the
// dependent of the case, with its rows and evidence.
func sfPre(joined string, t Task, rows []Row, evidence []Attestation) State {
	w := Task{ID: "w", Line: []LineStep{sfImplStep()}, At: 1, State: TaskRunning, PassedHead: "hw", JoinedHead: "hw",
		JoinedInputs: []Input{{Key: "head:w", Head: "hw"}}, PullState: PullRequestMerged, PullHead: "hw"}
	u := Task{ID: "u", Line: []LineStep{sfTestStep()}, At: 1, State: TaskRunning, Wait: WaitAttestation,
		Needs: []string{"w"}, AttestationTargets: []string{"w"}, PassedHead: "hu", JoinedHead: joined, JoinedInputs: []Input{{Key: "w", Head: "hw"}},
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
		OpenRuns:           []OpenRun{{Task: "w", Place: 1, Role: Implementer, Claim: "i", Entry: 1}},
	}
}

// sfPassed is the copy's tA on line: t passed, its join current at u's and w's passed heads, its own
// head read, the read comparing u at hu and w at hw.
func sfPassed(line LineStep) Task {
	t := Task{ID: "t", Line: []LineStep{line}, At: 1, State: TaskPassed, Needs: []string{"u"},
		PassedHead: "h", JoinedHead: "h",
		JoinedInputs:      []Input{{Key: "head:t", Head: "h"}, {Key: "u", Head: "hu"}, {Key: "w", Head: "hw"}},
		ReadCompared:      []Input{{Key: "u", Head: "hu"}, {Key: "w", Head: "hw"}},
		ReadComparedKnown: true}
	if line.Attests {
		t.Needs = []string{"u", "w"}
		t.AttestationTargets = []string{"w"}
	}
	return t
}

// sfRead is the copy's tAs: t's join and read also hold u's pass of w, read at ru.
func sfRead(t Task) Task {
	held := Input{Key: "attestation:w:u:1", Head: "ru"}
	t.JoinedInputs = append([]Input{held}, t.JoinedInputs...)
	t.ReadCompared = append([]Input{held}, t.ReadCompared...)
	return t
}

// sfAfterEvent is the state the issue's own pull request's event at hw, for w, leaves of s.
func sfAfterEvent(s State) State {
	out, _ := Step(s, NewPullRequest(4, PullRequestEvent{Task: "w",
		PullRequest: PullRequest{State: PullRequestOpen, Head: "hw"}}))
	return out
}

// sfHold is the copy's wHold: a waits for its attestation at its only step, its row completed at h1,
// the read of its head standing for the inputs it needs, none. With b, b's run and its row completed at
// hb join it.
func sfHold(b *Task) State {
	s := State{Issue: "LEG-1", Tree: "LEG-1", Generation: 1, Attests: true,
		Tasks: []Task{{ID: "a", Line: []LineStep{sfImplStep()}, At: 1, State: TaskRunning, Wait: WaitAttestation,
			PassedHead: "h1", JoinedHead: "h1", JoinedInputs: []Input{{Key: "head:a", Head: "h1"}},
			ReadComparedKnown: true}},
		Runs: []Run{{Task: "a", Place: 1, Role: Implementer, Claim: "i", Entry: 1, Given: true}},
		Rows: []Row{{Task: "a", Place: 1, Role: Implementer, Claim: "i", Commit: "h1", Completed: 2}}}
	if b != nil {
		s.Tasks = append(s.Tasks, *b)
		s.Runs = append(s.Runs, Run{Task: b.ID, Place: 1, Role: Implementer, Claim: "i", Entry: 2, Given: true})
		s.Rows = append(s.Rows, Row{Task: b.ID, Place: 1, Role: Implementer, Claim: "i", Commit: b.PassedHead,
			Completed: 3})
	}
	return s
}

func TestSettleFixpointTable(t *testing.T) {
	cases := []struct {
		name  string
		start State
		task  int
		state TaskState
		wait  string
	}{
		{
			// The copy's wAs (Faults/FinishOwed.lean): t implements, its join and read hold u's pass of w at
			// ru; the pass moves u to passed, so t's attestation is complete; one settle makes t done.
			name:  "finish_owed",
			start: sfAfterEvent(sfPre("hu", sfRead(sfPassed(sfImplStep())), nil, nil)),
			task:  2,
			state: TaskDone,
		},
		{
			// The copy's wBs (Faults/StaleJoinUnrejoined.lean): t tests, implements nothing and passed; u's join
			// was answered at hj; the pass moves u to passed, so t's join is ready and no longer current; one
			// settle rejoins t.
			name: "stale_join_unrejoined",
			start: sfAfterEvent(sfPre("hj", sfPassed(sfTestStep()), nil, []Attestation{{Task: "w", Attester: "t",
				Position: 1, Entry: 3, SourceHead: "hw", ReadHead: "rt", Verdict: VerdictPass}})),
			task:  2,
			state: TaskRunning,
			wait:  WaitJoin,
		},
		{
			// The copy's wCs (Faults/AttestationReleasable.lean): t tests, waits for its attestation, its own
			// test failed; the pass moves u to passed, so t's join is ready and its work stands and failed; one
			// settle rejoins t.
			name: "attestation_releasable",
			start: sfAfterEvent(sfPre("hu",
				Task{ID: "t", Line: []LineStep{sfTestStep()}, At: 1, State: TaskRunning, Wait: WaitAttestation,
					Needs: []string{"u", "w"}, AttestationTargets: []string{"w"}, PassedHead: "h", JoinedHead: "h",
					JoinedInputs: []Input{{Key: "head:t", Head: "h"}, {Key: "u", Head: "hu"}, {Key: "w", Head: "hw"}}},
				[]Row{{Task: "t", Place: 1, Role: Tester, Claim: "q", Commit: "h", Verdict: VerdictFail, Completed: 3}},
				[]Attestation{{Task: "w", Attester: "t", Position: 1, Entry: 3, SourceHead: "hw", ReadHead: "rt",
					Verdict: VerdictFail}})),
			task:  2,
			state: TaskRunning,
			wait:  WaitJoin,
		},
		{
			// The copy's wHold: a waits for its attestation at its only step, its row completed at h1, the read
			// of its head standing for the inputs it needs, none; the pass moves a past its last place, passed,
			// its attestation complete; one settle makes a done. With one task the bound is two passes, and the
			// second makes a done and emits nothing, so this case pins the bound's one pass more than the tasks.
			name:  "holds_removal_finish_owed",
			start: sfHold(nil),
			task:  0,
			state: TaskDone,
		},
		{
			// wHold with b, which implements, needs a and waits for its attestation at its only step: the first
			// pass moves a to passed (b's join reads the tasks the finish left, where a runs, so b waits), the
			// second makes a done and moves b to passed, the third makes b done. Three passes that change
			// something on two tasks: a settle of exactly two passes, or of as many passes as tasks, leaves b
			// passed.
			name: "three_passes_two_tasks",
			start: sfHold(&Task{ID: "b", Line: []LineStep{sfImplStep()}, At: 1, State: TaskRunning,
				Wait: WaitAttestation, Needs: []string{"a"}, PassedHead: "hb", JoinedHead: "hb",
				JoinedInputs: []Input{{Key: "a", Head: "h1"}, {Key: "head:b", Head: "hb"}},
				ReadCompared: []Input{{Key: "a", Head: "h1"}}, ReadComparedKnown: true}),
			task:  1,
			state: TaskDone,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// One pass of the attestations alone does not leave the task so: the case needs the repeat.
			one := &stepping{s: c.start, at: 5}
			one.settlePass()
			if got := one.s.Tasks[c.task]; got.State == c.state && got.Wait == c.wait {
				t.Fatalf("one pass of the attestations already left %s %s, wait %q; the case does not need the repeat",
					got.ID, got.State, got.Wait)
			}
			out, _ := Step(c.start, NewSettle(5))
			if got := out.Tasks[c.task]; got.State != c.state || got.Wait != c.wait {
				t.Fatalf("one settle left %s %s, wait %q; want %s, wait %q", got.ID, got.State, got.Wait, c.state, c.wait)
			}
			// The settle of the attestations alone leaves the task so, as the copy states it
			// (SettleAgain.settle_leaves_nothing_spared, settle_leaves_nothing). The whole settle above cannot
			// show this for stale_join_unrejoined: t has no run, so its head is unreadable, and the settle's last
			// pass (returnLacking, rejoinsUnread) rejoins it after a single pass of the attestations too.
			st := &stepping{s: c.start, at: 5}
			st.settleAttestations()
			if got := st.s.Tasks[c.task]; got.State != c.state || got.Wait != c.wait {
				t.Fatalf("one settle of the attestations left %s %s, wait %q; want %s, wait %q", got.ID, got.State, got.Wait,
					c.state, c.wait)
			}
			// One more settle of the attestations, with nothing between, on the same stepping (so a read this
			// step asked is not asked again, as queueAttestationRead reads), changes neither the state nor the
			// effects: the copy's SettleFixpoint.settle_again.
			state, effects := st.s, slices.Clone(st.effects)
			st.settleAttestations()
			if !reflect.DeepEqual(st.s, state) || !reflect.DeepEqual(st.effects, effects) {
				t.Fatalf("a second settle of the attestations moved something: %d effects more, tasks %+v; want none",
					len(st.effects)-len(effects), st.s.Tasks)
			}
		})
	}
}
