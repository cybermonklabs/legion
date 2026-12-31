package taskway

import (
	"reflect"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func helloOf(generation uint64, thumbprint, podToken string) supervise.Event {
	return supervise.StreamHello{Claim: agentToken, Generation: generation,
		AgentSecrets: &supervise.AgentSecretsIdentity{Thumbprint: thumbprint, PodToken: podToken}}
}

func TestTheStateOfALauncherTellsTheIdentityAndTheTurnsOfItsAgent(t *testing.T) {
	t.Parallel()
	login := AgentState{Connection: 3, Generation: 7, Thumbprint: "thumb", PodToken: "token-1"}
	with := func(state AgentState, change func(*AgentState)) AgentState { change(&state); return state }
	turn := func(state AgentState, id string) AgentState {
		return with(state, func(s *AgentState) { s.Turn = id })
	}
	reconnected := with(login, func(s *AgentState) { s.Connection = 4 })
	next := AgentState{Connection: 5, Generation: 8, Thumbprint: "thumb-2", PodToken: "token-3"}
	hello := helloOf(7, "thumb", "token-1")
	started := supervise.StreamTurnStart{Claim: agentToken}
	ended := supervise.StreamTurnEnd{Claim: agentToken, Generation: 7}
	for _, tc := range []struct {
		name   string
		states []AgentState
		want   [][]supervise.Event
	}{
		{name: "the first state says hello with the login", states: []AgentState{login}, want: [][]supervise.Event{{hello}}},
		{name: "an agent without a login says hello too", states: []AgentState{{Connection: 3, Generation: 7}},
			want: [][]supervise.Event{{supervise.StreamHello{Claim: agentToken, Generation: 7}}}},
		{name: "the same state again on one connection tells nothing", states: []AgentState{login, login},
			want: [][]supervise.Event{{hello}, nil}},
		{name: "the next connection says hello with the same token", states: []AgentState{login, reconnected},
			want: [][]supervise.Event{{hello}, {hello}}},
		{name: "a token read anew on one connection says hello again",
			states: []AgentState{login, with(login, func(s *AgentState) { s.PodToken = "token-2" })},
			want:   [][]supervise.Event{{hello}, {helloOf(7, "thumb", "token-2")}}},
		{name: "a turn starts and ends", states: []AgentState{login, turn(login, "turn-1"), turn(login, "turn-1"), login},
			want: [][]supervise.Event{{hello}, {started}, nil, {ended}}},
		{name: "a turn already open in the first state starts after the hello", states: []AgentState{turn(login, "turn-1")},
			want: [][]supervise.Event{{hello, started}}},
		{name: "a turn open across a connection is not started twice",
			states: []AgentState{turn(login, "turn-1"), turn(reconnected, "turn-1")},
			want:   [][]supervise.Event{{hello, started}, {hello}}},
		{name: "a turn that ended while no connection stood ends after the hello",
			states: []AgentState{turn(login, "turn-1"), reconnected},
			want:   [][]supervise.Event{{hello, started}, {hello, ended}}},
		{name: "another turn ends the one before it", states: []AgentState{turn(login, "turn-1"), turn(login, "turn-2")},
			want: [][]supervise.Event{{hello, started}, {ended, started}}},
		{name: "a later run says hello and ends no turn of the run before it", states: []AgentState{turn(login, "turn-1"), next},
			want: [][]supervise.Event{{hello, started}, {helloOf(8, "thumb-2", "token-3")}}},
		{name: "a run of an earlier generation tells nothing", states: []AgentState{next, with(login, func(s *AgentState) { s.Connection = 6 })},
			want: [][]supervise.Event{{helloOf(8, "thumb-2", "token-3")}, nil}},
		{name: "a state read late from an earlier connection tells nothing", states: []AgentState{reconnected, turn(login, "turn-1")},
			want: [][]supervise.Event{{hello}, nil}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			agents := NewAgents()
			for i, state := range tc.states {
				if got := agents.Took(agentToken, state); !reflect.DeepEqual(got, tc.want[i]) {
					t.Fatalf("state %d told %+v, want %+v", i+1, got, tc.want[i])
				}
			}
		})
	}
}

func TestAClaimThatLeftTheNewWayTellsItsAgentsStateAgain(t *testing.T) {
	t.Parallel()
	agents := NewAgents()
	state := AgentState{Connection: 3, Generation: 7, Thumbprint: "thumb", PodToken: "token-1"}
	if told := agents.Took(agentToken, state); len(told) != 1 {
		t.Fatalf("the first state told %+v, want the login", told)
	}
	agents.Forget(agentToken)
	if told := agents.Took(agentToken, state); len(told) != 1 {
		t.Fatalf("after the claim was forgotten the same state told %+v, want the login again", told)
	}
}

func TestTheLastStateSaysWhetherAnAgentWaitsForATask(t *testing.T) {
	t.Parallel()
	agents := NewAgents()
	want := func(when string, waits bool) {
		t.Helper()
		if got := agents.WantsTask(agentToken); got != waits {
			t.Errorf("%s: the agent waits for a task: %t, want %t", when, got, waits)
		}
	}
	want("before the first state", false)
	agents.Took(agentToken, AgentState{Connection: 3, Generation: 7, WantsTask: true})
	want("after a question without a may-start", true)
	agents.Took(agentToken, AgentState{Connection: 2, Generation: 7})
	want("after a late state of an earlier connection", true)
	agents.Took(agentToken, AgentState{Connection: 3, Generation: 7})
	want("after a may-start", false)
	agents.Took(agentToken, AgentState{Connection: 3, Generation: 7, WantsTask: true})
	agents.Forget(agentToken)
	want("after the end of the agent", false)
}
