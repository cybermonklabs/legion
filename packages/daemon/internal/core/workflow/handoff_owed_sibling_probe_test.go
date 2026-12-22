package workflow

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

func TestAWaitedGroupHandOffRetiresAnOwedSiblingBeforeChoosingStarts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		owed bool
	}{{"an old sibling start", true}, {"no old sibling start", false}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			lead := LineStep{Phase: Testing, Role: Tester, Claim: cTester, Agent: "x"}
			peer := LineStep{Phase: Reviewing, Role: Reviewer, Claim: cReviewer, Agent: "y", Together: true}
			s := State{Issue: issueKey, Generation: 3, LastEffect: 5, RunningAgentsKnown: true,
				Tasks: []Task{{ID: "a", At: 1, State: TaskRunning, Wait: WaitAttestation, Line: []LineStep{lead, peer}}},
			}
			if tc.owed {
				s.Owed = []Owed{{Effect: 5, Claim: cReviewer, Task: "a", Place: 2, Role: Reviewer, Entry: 1}}
			}
			next, effects := Step(s, NewAwaitAgent(200, Owe{Task: "a", Place: 1, Role: Tester, Phase: Testing, Claim: cTester}))
			want := []AgentOccupant{{Task: "a", Place: 1, Agent: "x", ClaimAgent: cTester}, {Task: "a", Place: 2, Agent: "y", ClaimAgent: cReviewer}}
			if next.Tasks[0].Wait != "" || !slices.Equal(next.RunningAgents, want) {
				t.Errorf("hand-off: wait %q, occupants %+v; want no wait and both places recorded", next.Tasks[0].Wait, next.RunningAgents)
			}
			firstStart := slices.IndexFunc(effects, func(f Effect) bool { return f.Kind == EffectOweTask })
			retired := slices.IndexFunc(effects, func(f Effect) bool {
				return f.Kind == EffectMoot && f.Moot.Episode == 5 && f.Moot.By == core.EntrySuperseded
			})
			if firstStart < 0 || tc.owed && (retired < 0 || retired >= firstStart) || !tc.owed && retired >= 0 {
				t.Errorf("hand-off first start index %d, prior withdrawal index %d; want withdrawal before selection = %t", firstStart, retired, tc.owed)
			}
		})
	}
}
