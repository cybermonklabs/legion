package workflow

import (
	"slices"
	"testing"
)

// The start a sign-off's move enters names the place of the step the owner accepted (Owe.Accepted,
// LEGION's decision of 2026-12-18 00:59Z and 01:16Z, INFRA-3570 S4), so no reader infers it from
// the state's shape: the retro's start after the sign-off of task a at its acceptance, place 3,
// names 2, the reviewer's step, by the settle's sign-off pass and by the sign_off event alike, and
// so does the agent wait that holds that start where the retro's agent is busy, whose kept start
// names none. Every other start names none: the agent wait an AwaitAgent event answers with, and
// the start an agent's release owes (the copy's AcceptedPlaceCases).
func TestASignOffsStartNamesTheAcceptedPlace(t *testing.T) {
	t.Parallel()
	owes := func(effects []Effect) (kinds []EffectKind, accepted []int64) {
		for _, e := range effects {
			if e.Kind == EffectOweTask || e.Kind == EffectAwaitAgent {
				kinds, accepted = append(kinds, e.Kind), append(accepted, e.Owe.Accepted)
			}
		}
		return kinds, accepted
	}
	unsigned := with(atSignOff(), func(s *State) { s.Rows = s.Rows[:1] })
	busy := with(atSignOff(), func(s *State) {
		s.RunningAgentsKnown = true
		s.RunningAgents = []AgentOccupant{{Task: "z", Place: 1, ClaimAgent: cImplementer}}
	})
	for _, c := range []struct {
		name     string
		s        State
		e        Event
		kind     EffectKind
		accepted int64
	}{
		{"the settle's sign-off pass", atSignOff(), NewSettle(300), EffectOweTask, 2},
		{"the sign_off event", unsigned, NewSignOff(300, "a", "h2"), EffectOweTask, 2},
		{"the retro's agent busy", busy, NewSettle(300), EffectAwaitAgent, 2},
		{"an agent wait the hand-off answers", with(busy, func(s *State) { s.Tasks[0].At, s.Rows = 4, nil }),
			NewAwaitAgent(300, Owe{Claim: cImplementer, Role: Implementer, Task: "a", Place: 4, Phase: Retro, Accepted: 7}), EffectAwaitAgent, 0},
	} {
		next, effects := Step(c.s, c.e)
		kinds, accepted := owes(effects)
		if !slices.Equal(kinds, []EffectKind{c.kind}) || !slices.Equal(accepted, []int64{c.accepted}) {
			t.Errorf("%s: the starts %v name %v, want one %s naming %d", c.name, kinds, accepted, c.kind, c.accepted)
		}
		for _, w := range next.AgentWaiters {
			if w.Start.Accepted != 0 {
				t.Errorf("%s: the kept start of the agent wait names %d, want none", c.name, w.Start.Accepted)
			}
		}
	}
}
