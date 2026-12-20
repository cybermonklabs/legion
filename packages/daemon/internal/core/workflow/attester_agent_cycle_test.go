package workflow

import (
	"reflect"
	"slices"
	"testing"
)

// A returned input waits for its agent while the agent's open attester run still reads that input.
func attesterAgentCycle() State {
	return State{
		Issue: "L-7", Generation: 3, Attests: true, RunningAgentsKnown: true,
		Tasks: []Task{
			{ID: "u", State: TaskRunning, At: 1, Wait: WaitAgent, PassedHead: "u0",
				Line: []LineStep{{Phase: Implementing, Role: Implementer, Claim: "cu", Agent: "k", Implements: true}}},
			{ID: "w", State: TaskRunning, At: 1, Needs: []string{"u"}, JoinAttempt: 1,
				JoinedHead: "w0", JoinedInputs: []Input{{Key: "u", Head: "u0"}},
				Line: []LineStep{{Phase: Testing, Role: Tester, Claim: "cw", Agent: "k", Attests: true}}},
		},
		RunningAgents: []AgentOccupant{{Task: "w", Place: 1, Agent: "k", ClaimAgent: "cw"}},
		OpenRuns:      []OpenRun{{Generation: 3, Task: "w", Place: 1, Role: Tester, Claim: "cw", Entry: 2}},
	}
}

func TestSettleRejoinsOnlyTheBlockingAttester(t *testing.T) {
	for _, tc := range []struct {
		name        string
		edit        func(*State)
		wantRelease bool
	}{
		{name: "shared agent", wantRelease: true},
		{name: "separate agent", edit: func(s *State) { s.Tasks[0].Line[0].Agent = "other" }},
		{name: "another input", edit: func(s *State) {
			s.Tasks[1].Needs = []string{"v"}
			s.Tasks[1].JoinedInputs = []Input{{Key: "v", Head: "v0"}}
			s.Tasks = append(s.Tasks, Task{ID: "v", State: TaskPassed, At: 1, PassedHead: "v0",
				Line: []LineStep{{Phase: Implementing, Role: Implementer, Claim: "cv", Agent: "v", Implements: true}}})
		}},
		{name: "no open run", edit: func(s *State) { s.OpenRuns = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := attesterAgentCycle()
			if tc.edit != nil {
				tc.edit(&s)
			}
			before := s.Tasks[1]
			got, effects := Step(s, NewSettle(200))
			want := before
			if tc.wantRelease {
				want.Wait, want.Pass, want.JoinAttempt = WaitJoin, before.Pass+1, before.JoinAttempt+1
			}
			if !reflect.DeepEqual(got.Tasks[1], want) {
				t.Fatalf("attester after settle = %+v, want %+v", got.Tasks[1], want)
			}
			joined := slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectJoin && e.Join.Task == "w" })
			ended := slices.ContainsFunc(effects, func(e Effect) bool {
				return e.Kind == EffectEndStep && e.Step.Task == "w" && e.Step.Result == ResultStopped
			})
			if joined != tc.wantRelease || ended != tc.wantRelease {
				t.Fatalf("join=%t end=%t, want both %t; effects=%+v", joined, ended, tc.wantRelease, effects)
			}
			if tc.wantRelease {
				again, repeated := Step(got, NewSettle(300))
				if !reflect.DeepEqual(again.Tasks[1], want) || slices.ContainsFunc(repeated, func(e Effect) bool {
					return e.Kind == EffectJoin && e.Join.Task == "w" || e.Kind == EffectEndStep && e.Step.Task == "w"
				}) {
					t.Fatalf("second settle rejoined or ended w again: task=%+v effects=%+v", again.Tasks[1], repeated)
				}
			}
		})
	}
}
