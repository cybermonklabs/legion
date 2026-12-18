package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// gatedOwedState is the copy's Witnesses.gatedState with a start still owed: task a stands at its
// tester step of an attesting line that merges, task z keeps the merge's gate shut, a's tester has
// run entries 1 and 2 at that step, and the start of entry 1 is still owed (INFRA-3570 S2, CHECK's Go
// note §2.10).
func gatedOwedState() State {
	return State{
		Issue: "L-7", Tree: "L-1", Generation: 3, Owner: "L-1/architect", Attests: true,
		PullRequest: PullRequest{State: PullRequestOpen, Head: "h2", MergeState: MergeStateClean},
		Tasks: []Task{
			{ID: "a", At: 2, State: TaskRunning, Line: []LineStep{
				{Phase: Implementing, Role: Implementer, Claim: "i", Implements: true},
				{Phase: Testing, Role: Tester, Claim: "t"},
				{Phase: Merging, Role: Merger, Claim: "m"},
			}},
			{ID: "z", At: 1, State: TaskRunning, Line: []LineStep{{Phase: Planning, Role: Planner, Claim: "q"}}},
		},
		Runs: []Run{
			{Task: "a", Place: 1, Role: Implementer, Claim: "i", Entry: 1, Given: true},
			{Task: "a", Place: 2, Role: Tester, Claim: "t", Entry: 1, Given: true},
			{Task: "a", Place: 2, Role: Tester, Claim: "t", Entry: 2, Given: true},
		},
		Owed:       []Owed{{Effect: 1, Claim: "t", Task: "a", Place: 2, Role: Tester, Entry: 1}},
		LastEffect: 1,
	}
}

// A task's attestation wait withdraws the starts still owed at its place and role (moot, entry
// superseded) as it forgets the task's occupant: the outbox would still send such a start, while no
// occupant holds its agent any more, so the busy read would let a second task start on that agent
// (the copy's Faults/AttestWaitKeepsOwed, report_reaches_wait). The tester's report of entry 2 passes,
// and the gate z keeps shut holds a in its attestation wait; the start of entry 1, still owed, is
// withdrawn there, once.
//
// The fault it catches is a wait that keeps the start owed (its control: waitAttestation without its
// withdrawal, under which a's start stays owed and nothing is withdrawn). The case with no start owed
// is the known quiet one: a waits and nothing is withdrawn.
func TestTheAttestationWaitWithdrawsTheStartsStillOwedAtItsPlace(t *testing.T) {
	t.Parallel()
	report := Report{Key: "tester-pass-2", Claim: "t", Role: Tester, Task: "a", Generation: 3, Serving: 3, Entry: 2,
		Commit: "h2", Verdict: VerdictPass, Summary: "tests pass", Body: `{"head":"h2","verdict":"pass"}`, Write: WriteWritten,
		Record: "rec-test", Version: 1, Session: "s-tester"}
	for _, c := range []struct {
		name   string
		start  State
		moots  int
		mootOf core.EffectID
	}{
		{name: "a start of the task's entry 1 still owed when the gate holds its pass", start: gatedOwedState(), moots: 1, mootOf: 1},
		{name: "no start left owed", start: with(gatedOwedState(), func(s *State) { s.Owed = nil }), moots: 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, effects := Step(c.start, NewReport(200, report))
			a, ok := taskIndex(got.Tasks, "a")
			if !ok || got.Tasks[a].Wait != WaitAttestation {
				t.Fatalf("task a after the tester's pass = %+v, want it waiting for its attestation; effects %+v", got.Tasks, effects)
			}
			owed, moots := 0, 0
			for _, o := range got.Owed {
				if o.Task == "a" && o.Place == 2 && o.Role == Tester {
					owed++
				}
			}
			for _, f := range effects {
				if f.Kind == EffectMoot && f.Moot.Episode == int64(c.mootOf) && f.Moot.By == core.EntrySuperseded && c.mootOf != 0 {
					moots++
				}
			}
			if owed != 0 || moots != c.moots {
				t.Fatalf("owed at a's tester place after: %d; moots of episode %d: %d; want 0 owed and %d moots (effects %+v)",
					owed, c.mootOf, moots, c.moots, effects)
			}
		})
	}
}
