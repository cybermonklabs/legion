package workflow

import (
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

func TestPassingGroupDoesNotReviveATakenWaitBesideAnOwedStart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		earlier       bool
		name, oweRole string
	}{
		{name: "wrong role at the terminal member", oweRole: Tester},
		{name: "non-final member stays invalid", oweRole: Implementer, earlier: true},
		{name: "same role control", oweRole: Implementer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := AgentWaiter{Task: "a", Generation: 3, Place: 2, Role: Implementer,
				Agent: "y", Claim: "i", ClaimAgent: "i", Episode: 2,
				Start: Owe{Task: "a", Place: 2, Role: Implementer, Claim: "i", Phase: Implementing}}
			o := Owed{Task: "a", Place: 2, Role: tc.oweRole}
			if tc.earlier {
				w.Place, w.Role, w.Agent, w.Claim, w.ClaimAgent = 1, Tester, "x", "t", "t"
				w.Start = Owe{Task: "a", Place: 1, Role: Tester, Claim: "t", Phase: Testing}
				o.Place = 1
			}
			st := stepping{at: 10, s: State{Generation: 3, LastEffect: 3, Attests: true, RunningAgentsKnown: true,
				Tasks: []Task{{ID: "a", State: TaskRunning, At: 1, GroupTaken: []int64{1, 2}, Line: []LineStep{
					{Phase: Testing, Role: Tester, Agent: "x", Claim: "t"},
					{Phase: Implementing, Role: Implementer, Agent: "y", Claim: "i", Together: true, Implements: true},
					{Phase: Merging, Role: Merger},
				}}, {ID: "b", State: TaskRunning}},
				Rows: []Row{
					{Task: "a", Place: 1, Role: Tester, Completed: 1},
					{Task: "a", Place: 2, Role: Implementer, Completed: 1},
				},
				AgentWaiters: []AgentWaiter{w}, Owed: []Owed{o},
			}}
			if invalidAgentWait(st.s, w) != core.EntrySuperseded {
				t.Fatal("fixture: the taken mark must make the input waiter invalid")
			}
			st.settleGroup(0, st.s.AgentWaiters)
			a := st.s.Tasks[0]
			if a.At != 2 || a.Wait != WaitAttestation || len(a.GroupTaken) != 0 || st.s.Tasks[1].State != TaskRunning {
				t.Fatalf("group did not clear its reports and stop at a/2's gate: %+v", st.s.Tasks)
			}
			var moots []core.Moot
			for _, effect := range st.effects {
				if effect.Kind == EffectMoot {
					moots = append(moots, effect.Moot)
				}
			}
			if tc.earlier {
				a.Wait = ""
				if !reflect.DeepEqual(st.s.AgentWaiters, []AgentWaiter{w}) || !slices.Equal(st.s.Owed, []Owed{o}) ||
					invalidAgentWaitAt(st.s, a, w) != core.EntrySuperseded || len(moots) != 0 {
					t.Fatalf("earlier taken key must remain invalid without any withdrawal: waits=%+v owes=%+v moots=%+v", st.s.AgentWaiters, st.s.Owed, moots)
				}
				return
			}
			if tc.oweRole == Implementer {
				a.Wait = ""
				if !reflect.DeepEqual(st.s.AgentWaiters, []AgentWaiter{w}) || invalidAgentWaitAt(st.s, a, w) != "" || len(st.s.Owed) != 0 {
					t.Fatalf("the same-role control must keep the now-revivable wait and drop the matching owe: waits=%+v owes=%+v", st.s.AgentWaiters, st.s.Owed)
				}
				want := core.Moot{Kind: ObligationStep, Subject: "/a/2/implementer/0", Episode: 0, By: core.EntrySuperseded}
				if !slices.Equal(moots, []core.Moot{want}) {
					t.Fatalf("same-role control: moots=%+v, want only %+v", moots, want)
				}
				return
			}
			if len(st.s.AgentWaiters) != 0 || !slices.Equal(st.s.Owed, []Owed{o}) {
				t.Fatalf("gate revived the taken waiter beside its wrong-role owe: waits=%+v owes=%+v; want only the unchanged owe", st.s.AgentWaiters, st.s.Owed)
			}
			want := core.Moot{Kind: "start", Subject: "/a/2/implementer/agent-wait", Episode: 2, By: core.EntrySuperseded}
			if !slices.Equal(moots, []core.Moot{want}) {
				t.Fatalf("wrong-role case: moots=%+v, want only %+v", moots, want)
			}
		})
	}
}
