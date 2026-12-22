package workflow

import (
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

const retainedKeyFormerReviewer = "former-reviewer"

func retainedKeyState(wait string) State {
	return State{Issue: "L-7", Generation: 3, LastEffect: 5, RunningAgentsKnown: true,
		Tasks: []Task{{ID: "a", At: 1, State: TaskRunning, Wait: wait, Line: []LineStep{
			{Role: Tester, Phase: Testing, Claim: "t", Agent: "x"},
			{Role: Reviewer, Phase: Reviewing, Claim: "r", Agent: "y", Together: true},
		}}}}
}

func retainedKeyHeadWait(claim string) AgentWaiter {
	return AgentWaiter{Generation: 3, Task: "a", Place: 1, Role: Tester, Claim: claim,
		Agent: "x", ClaimAgent: claim, Since: 199, Episode: 5,
		Start: Owe{Task: "a", Place: 1, Role: Tester, Phase: Testing, Claim: claim}}
}

func retainedKeySiblingOwe(role string) Owed {
	return Owed{Task: "a", Place: 2, Role: role, Claim: "r", Entry: 1, Effect: 5}
}

func retainedKeyHandOff(s State) (State, []Effect) {
	return Step(s, NewAwaitAgent(200, Owe{Task: "a", Place: 1, Role: Tester, Phase: Testing, Claim: "t"}))
}

func checkRetainedKeyHandOff(t *testing.T, s State, next State, effects []Effect, places []int64, want *core.Moot) {
	t.Helper()
	var starts, occupants []int64
	var withdrawn []core.Moot
	for _, f := range effects {
		switch f.Kind {
		case EffectOweTask:
			starts = append(starts, f.Owe.Place)
		case EffectMoot:
			withdrawn = append(withdrawn, f.Moot)
		}
	}
	for _, a := range next.RunningAgents {
		occupants = append(occupants, a.Place)
	}
	if !slices.Equal(starts, places) || !slices.Equal(occupants, places) {
		t.Fatalf("started %v with rows %v, want %v; retained waits=%+v owes=%+v", starts, occupants, places, next.AgentWaiters, next.Owed)
	}
	wait := s.Tasks[0].Wait
	if len(places) != 0 {
		wait = ""
	}
	if next.Tasks[0].Wait != wait {
		t.Fatalf("task wait = %q, want %q", next.Tasks[0].Wait, wait)
	}
	if want == nil {
		if len(withdrawn) != 0 {
			t.Fatalf("unexpected withdrawals: %+v", withdrawn)
		}
	} else if len(withdrawn) != 1 || withdrawn[0] != *want || effects[0].Kind != EffectMoot {
		t.Fatalf("withdrawals = %+v, want exactly %+v before the member starts", withdrawn, *want)
	}
}

func TestJoinedHandOffRepairsRetainedKeysBeforeSelectingMembers(t *testing.T) {
	t.Parallel()
	for _, wait := range []string{WaitAttestation, WaitVerifying} {
		t.Run(wait, func(t *testing.T) {
			t.Run("old head claim", func(t *testing.T) {
				s := retainedKeyState(wait)
				s.AgentWaiters = []AgentWaiter{retainedKeyHeadWait("former-claim")}
				next, effects := retainedKeyHandOff(s)
				checkRetainedKeyHandOff(t, s, next, effects, []int64{1, 2}, &core.Moot{
					Kind: "start", Subject: "L-7/a/1/tester/agent-wait", Episode: 5, By: core.EntrySuperseded,
				})
				if len(next.AgentWaiters) != 0 || len(next.Owed) != 2 {
					t.Fatalf("expected no stale waiter and two starts, got waits=%+v owes=%+v", next.AgentWaiters, next.Owed)
				}
			})
			t.Run("matching head claim", func(t *testing.T) {
				s := retainedKeyState(wait)
				s.AgentWaiters = []AgentWaiter{retainedKeyHeadWait("t")}
				next, effects := retainedKeyHandOff(s)
				checkRetainedKeyHandOff(t, s, next, effects, []int64{2}, nil)
				if !reflect.DeepEqual(next.AgentWaiters, s.AgentWaiters) {
					t.Fatalf("changed the valid dormant waiter: %+v", next.AgentWaiters)
				}
			})
			t.Run("old sibling role", func(t *testing.T) {
				s := retainedKeyState(wait)
				s.Owed = []Owed{retainedKeySiblingOwe(retainedKeyFormerReviewer)}
				next, effects := retainedKeyHandOff(s)
				checkRetainedKeyHandOff(t, s, next, effects, []int64{1, 2}, &core.Moot{
					Kind: ObligationStep, Subject: "L-7/a/2/former-reviewer/1", Episode: 5, By: core.EntrySuperseded,
				})
				if len(next.Owed) != 2 || next.Owed[1].Role != Reviewer {
					t.Fatalf("the sibling's new owe does not have its planned role: %+v", next.Owed)
				}
			})
			t.Run("matching sibling role", func(t *testing.T) {
				s := retainedKeyState(wait)
				s.Owed = []Owed{retainedKeySiblingOwe(Reviewer)}
				next, effects := retainedKeyHandOff(s)
				checkRetainedKeyHandOff(t, s, next, effects, []int64{1, 2}, &core.Moot{
					Kind: ObligationStep, Subject: "L-7/a/2/reviewer/1", Episode: 5, By: core.EntrySuperseded,
				})
			})
		})
	}
}

func TestJoinedHandOffLeavesRetainedKeysOutsideTheRepair(t *testing.T) {
	t.Parallel()
	t.Run("taken sibling", func(t *testing.T) {
		s := retainedKeyState(WaitAttestation)
		s.Tasks[0].GroupTaken = []int64{2}
		s.Owed = []Owed{{Task: "a", Place: 1, Role: Planner, Claim: "p", Entry: 7, Effect: 4}}
		next, effects := retainedKeyHandOff(s)
		checkRetainedKeyHandOff(t, s, next, effects, nil, nil)
		if !slices.Equal(s.Owed, next.Owed) || len(effects) != 0 {
			t.Fatalf("changed the taken-sibling control: owes=%+v effects=%+v", next.Owed, effects)
		}
	})
	t.Run("foreign and out of group", func(t *testing.T) {
		s := retainedKeyState(WaitAttestation)
		s.Tasks[0].Line = append(s.Tasks[0].Line, LineStep{Role: Implementer, Phase: Implementing, Claim: "i"})
		s.Tasks = append(s.Tasks, Task{ID: "b", At: 1, State: TaskRunning, Line: []LineStep{{Role: Tester, Phase: Testing, Claim: "tb"}}})
		foreign, outside := retainedKeyHeadWait("former-claim"), retainedKeyHeadWait("former-claim")
		foreign.Task, foreign.Start.Task, foreign.Episode = "b", "b", 1
		outside.Place, outside.Start.Place, outside.Episode = 3, 3, 2
		s.AgentWaiters = []AgentWaiter{foreign, outside}
		s.Owed = []Owed{
			{Task: "b", Place: 1, Role: retainedKeyFormerReviewer, Claim: "p", Entry: 7, Effect: 3},
			{Task: "a", Place: 3, Role: retainedKeyFormerReviewer, Claim: "p", Entry: 7, Effect: 4},
		}
		next, effects := retainedKeyHandOff(s)
		checkRetainedKeyHandOff(t, s, next, effects, []int64{1, 2}, nil)
		if !reflect.DeepEqual(next.AgentWaiters, s.AgentWaiters) || len(next.Owed) != 4 || !slices.Equal(next.Owed[:2], s.Owed) {
			t.Fatalf("changed an out-of-scope wait or owe: waits=%+v owes=%+v", next.AgentWaiters, next.Owed)
		}
	})
}

func TestJoinedHandOffChecksMatchingOwesAfterRetainedKeyRepair(t *testing.T) {
	t.Parallel()
	s := retainedKeyState(WaitAttestation)
	s.LastEffect = 8
	s.AgentWaiters = []AgentWaiter{retainedKeyHeadWait("former-claim")}
	s.Owed = []Owed{
		{Task: "a", Place: 2, Role: retainedKeyFormerReviewer, Claim: "r", Entry: 1, Effect: 6},
		{Task: "a", Place: 1, Role: Tester, Claim: "t", Entry: 1, Effect: 7},
		{Task: "a", Place: 2, Role: Reviewer, Claim: "r", Entry: 1, Effect: 8},
	}
	next, effects := retainedKeyHandOff(s)
	want := []core.Moot{
		{Kind: "start", Subject: "L-7/a/1/tester/agent-wait", Episode: 5, By: core.EntrySuperseded},
		{Kind: ObligationStep, Subject: "L-7/a/2/former-reviewer/1", Episode: 6, By: core.EntrySuperseded},
		{Kind: ObligationStep, Subject: "L-7/a/1/tester/1", Episode: 7, By: core.EntrySuperseded},
		{Kind: ObligationStep, Subject: "L-7/a/2/reviewer/1", Episode: 8, By: core.EntrySuperseded},
	}
	if len(effects) != 8 || len(next.AgentWaiters) != 0 || len(next.Owed) != 2 ||
		next.Owed[0].Place != 1 || next.Owed[1].Place != 2 || len(next.RunningAgents) != 2 ||
		next.Tasks[0].Wait != "" {
		t.Fatalf("wanted four withdrawals and two replacement starts; effects=%+v, waits=%+v, owes=%+v, rows=%+v",
			effects, next.AgentWaiters, next.Owed, next.RunningAgents)
	}
	for i, m := range want {
		if f := effects[i]; f.Kind != EffectMoot || f.Moot != m || int(f.ID) != 9+i {
			t.Fatalf("withdrawal %d = %+v, want %+v at effect %d", i, f, m, 9+i)
		}
	}
}
