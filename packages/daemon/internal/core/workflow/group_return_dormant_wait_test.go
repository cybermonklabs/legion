package workflow

import (
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

func TestGroupedFallbackHoldDoesNotReviveATakenWaitBesideAnOwedStart(t *testing.T) {
	t.Parallel()
	for _, route := range []string{"settle", "sign-off"} {
		t.Run(route, func(t *testing.T) {
			for _, tc := range []struct {
				name string
				owe  bool
			}{
				{name: "owned sibling wait beside its owe", owe: true},
				{name: "no owe control"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					const audit = "audit"
					w := AgentWaiter{Generation: 3, Task: "a", Place: 2, Role: audit, Claim: "x", ClaimAgent: "x", Episode: 2,
						Start: Owe{Task: "a", Place: 2, Role: audit, Claim: "x", Phase: StepPhase}}
					o := Owed{Effect: 3, Task: "a", Place: 2, Role: audit, Claim: "x", Entry: 2}
					s := State{Issue: "L-7", Generation: 3, Owner: "o", Attests: true, RunningAgentsKnown: true, LastEffect: 3,
						Tasks: []Task{{ID: "a", At: 1, State: TaskRunning, Needs: []string{"b"}, GroupTaken: []int64{1, 2}, Line: []LineStep{
							{Phase: Testing, Role: Tester, Claim: "t", Attests: true},
							{Phase: StepPhase, Role: audit, Claim: "x", Together: true},
							{Phase: Accepting, Role: Architect, Owner: true, Together: true},
						}}, {ID: "b", At: 1, State: TaskDone, PassedHead: "b1", Line: []LineStep{
							{Phase: Implementing, Role: Implementer, Claim: "i", Implements: true},
						}}},
						Rows: []Row{
							{Task: "a", Place: 1, Role: Tester, Completed: 100, Verdict: VerdictPass},
							{Task: "a", Place: 2, Role: audit, Completed: 110, Verdict: VerdictFail},
						},
						Runs:         []Run{{Task: "a", Place: 1, Role: Tester, Claim: "t", Entry: 1, Given: true}},
						Evidence:     []Attestation{{Task: "b", Attester: "a", Position: 1, Entry: 1, SourceHead: "b1", Verdict: VerdictFail}},
						AgentWaiters: []AgentWaiter{w},
					}
					if tc.owe {
						s.Owed = []Owed{o}
					}
					if got := invalidAgentWait(s, w); got != core.EntrySuperseded {
						t.Fatalf("fixture: taken sibling waiter gives %q, want EntrySuperseded", got)
					}
					var out State
					var effects []Effect
					if route == "settle" {
						s.Tasks[0].GroupTaken = []int64{1, 2, 3}
						s.Rows = append(s.Rows, Row{Task: "a", Place: 3, Role: Architect, Completed: 200})
						st := stepping{s: s, at: 200}
						st.settleGroup(0, s.AgentWaiters)
						out, effects = st.s, st.effects
					} else {
						out, effects = Step(s, NewSignOff(200, "a"))
					}
					a, b := out.Tasks[0], out.Tasks[1]
					if a.At != 1 || a.Wait != WaitAttestation || len(a.GroupTaken) != 0 || b.State != TaskRunning || b.Pass != 1 {
						t.Fatalf("fallback did not hold the original head and return its failed input: %+v", out.Tasks)
					}
					var moots []core.Moot
					for _, effect := range effects {
						if effect.Kind == EffectMoot {
							moots = append(moots, effect.Moot)
						}
					}
					if !tc.owe {
						a.Wait = ""
						if len(moots) != 0 || !reflect.DeepEqual(out.AgentWaiters, []AgentWaiter{w}) || invalidAgentWaitAt(out, a, w) != "" {
							t.Fatalf("no-owe control must keep its revivable waiter with no withdrawal: waits=%+v moots=%+v", out.AgentWaiters, moots)
						}
						return
					}
					if len(out.AgentWaiters) != 0 || !slices.Contains(out.Owed, o) {
						t.Fatalf("fallback held the head but revived the taken sibling wait beside its owe: waits=%+v owes=%+v", out.AgentWaiters, out.Owed)
					}
					want := core.Moot{Kind: "start", Subject: "L-7/a/2/audit/agent-wait", Episode: 2, By: core.EntrySuperseded}
					if !slices.Equal(moots, []core.Moot{want}) {
						t.Fatalf("moots=%+v, want one taken sibling withdrawal %+v", moots, want)
					}
				})
			}
		})
	}
}
