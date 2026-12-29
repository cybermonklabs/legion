package taskway

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func helloOf(generation uint64, thumbprint, podToken string) supervise.Event {
	return supervise.StreamHello{Claim: agentToken, Generation: generation,
		AgentSecrets: &supervise.AgentSecretsIdentity{Thumbprint: thumbprint, PodToken: podToken}}
}

func TestTheStateOfALauncherTellsTheIdentityAndTheTurnsOfItsAgent(t *testing.T) {
	t.Parallel()
	login := AgentState{Generation: 7, PodUID: "pod-1", Thumbprint: "thumb", PodToken: "token-1"}
	inTurn := login
	inTurn.Session, inTurn.Conversation, inTurn.Turn = "ses-1", "conv-1", "turn-1"
	between := inTurn
	between.Turn = ""
	for _, tc := range []struct {
		name   string
		states []AgentState
		want   [][]supervise.Event
	}{
		{name: "the first state tells the agent's login", states: []AgentState{login},
			want: [][]supervise.Event{{helloOf(7, "thumb", "token-1")}}},
		{name: "a state without a login tells nothing", states: []AgentState{{Generation: 7, PodUID: "pod-1"}},
			want: [][]supervise.Event{nil}},
		{name: "the same state again tells nothing", states: []AgentState{login, login},
			want: [][]supervise.Event{{helloOf(7, "thumb", "token-1")}, nil}},
		{name: "an open turn starts it, and its close ends it", states: []AgentState{login, inTurn, inTurn, between},
			want: [][]supervise.Event{{helloOf(7, "thumb", "token-1")}, {supervise.StreamTurnStart{Claim: agentToken}}, nil,
				{supervise.StreamTurnEnd{Claim: agentToken, Generation: 7}}}},
		{name: "a token read anew on the next connection tells the login again",
			states: []AgentState{login, {Generation: 7, PodUID: "pod-1", Thumbprint: "thumb", PodToken: "token-2"}},
			want:   [][]supervise.Event{{helloOf(7, "thumb", "token-1")}, {helloOf(7, "thumb", "token-2")}}},
		{name: "a later run tells its own login and ends no turn of the run before it",
			states: []AgentState{login, inTurn, {Generation: 8, PodUID: "pod-2", Thumbprint: "thumb-2", PodToken: "token-3"}},
			want: [][]supervise.Event{{helloOf(7, "thumb", "token-1")}, {supervise.StreamTurnStart{Claim: agentToken}},
				{helloOf(8, "thumb-2", "token-3")}}},
		{name: "a run of an earlier generation tells nothing",
			states: []AgentState{{Generation: 8, PodUID: "pod-2", Thumbprint: "thumb-2", PodToken: "token-3"},
				login},
			want: [][]supervise.Event{{helloOf(8, "thumb-2", "token-3")}, nil}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			agents := NewAgents()
			for i, state := range tc.states {
				got := agents.Took(agentToken, state)
				if !reflect.DeepEqual(got, tc.want[i]) {
					t.Fatalf("state %d told %+v, want %+v", i+1, got, tc.want[i])
				}
			}
		})
	}
}

func TestAClaimThatLeftTheNewWayTellsItsAgentsStateAgain(t *testing.T) {
	t.Parallel()
	agents := NewAgents()
	state := AgentState{Generation: 7, PodUID: "pod-1", Thumbprint: "thumb", PodToken: "token-1"}
	if told := agents.Took(agentToken, state); len(told) != 1 {
		t.Fatalf("the first state told %+v, want the login", told)
	}
	agents.Forget(agentToken)
	if told := agents.Took(agentToken, state); len(told) != 1 {
		t.Fatalf("after the claim was forgotten the same state told %+v, want the login again", told)
	}
}
