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
	login := AgentState{Connection: 3, Generation: 7, Thumbprint: "thumb", PodToken: "token-1"}
	with := func(state AgentState, change func(*AgentState)) AgentState { change(&state); return state }
	turn := func(state AgentState, id string) AgentState {
		return with(state, func(s *AgentState) { s.Turn = id })
	}
	reconnected := with(login, func(s *AgentState) { s.Connection = 4 })
	next := AgentState{Connection: 5, Generation: 8, Thumbprint: "thumb-2", PodToken: "token-3"}
	hello := helloOf(7, "thumb", "token-1")
	started := supervise.StreamTurnStart{Claim: agentToken, Generation: 7, Turn: "turn-1"}
	idle := supervise.StreamTurnStart{Claim: agentToken, Generation: 7, NoWork: true, Turn: "turn-1"}
	unasked := with(turn(login, "turn-1"), func(s *AgentState) { s.Unasked = true })
	ended := supervise.StreamTurnEnd{Claim: agentToken, Generation: 7}
	open := with(login, func(s *AgentState) { s.Session, s.Conversation = "session-1", "conversation-1" })
	registered := supervise.RequestRegister{Claim: agentToken, Generation: 7, Session: "session-1", Launcher: true}
	ready := supervise.RequestReady{Claim: agentToken, Generation: 7, Session: "session-1", Launcher: true}
	again := supervise.StreamTurnStart{Claim: agentToken, Generation: 7, Again: true, Turn: "turn-1"}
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
		{name: "a turn starts without work, and its first request to the model starts it no second time",
			states: []AgentState{login, unasked, turn(login, "turn-1"), login}, want: [][]supervise.Event{{hello}, {idle}, nil, {ended}}},
		{name: "a turn that asked the model nothing ends as no work", states: []AgentState{login, unasked, login},
			want: [][]supervise.Event{{hello}, {idle}, {ended}}},
		{name: "a turn that somebody stopped says so with its start again",
			states: []AgentState{open, turn(open, "turn-1"), with(turn(open, "turn-1"), func(s *AgentState) { s.Stopped = true })},
			want: [][]supervise.Event{{hello, registered, ready}, {registered, ready, started},
				{registered, ready, supervise.StreamTurnStart{Claim: agentToken, Generation: 7, Again: true, Stopped: true, Turn: "turn-1"}}}},
		{name: "a turn without work is open in the first state", states: []AgentState{unasked}, want: [][]supervise.Event{{hello, idle}}},
		{name: "a compaction is no work", states: []AgentState{login, with(turn(login, "turn-1"), func(s *AgentState) { s.Compacting = true })},
			want: [][]supervise.Event{{hello}, {idle}}},
		{name: "a turn open across a connection is not started twice",
			states: []AgentState{turn(login, "turn-1"), turn(reconnected, "turn-1")},
			want:   [][]supervise.Event{{hello, started}, {hello}}},
		{name: "a turn that ended while no connection stood ends after the hello",
			states: []AgentState{turn(login, "turn-1"), reconnected},
			want:   [][]supervise.Event{{hello, started}, {hello, ended}}},
		{name: "another turn ends the one before it", states: []AgentState{turn(login, "turn-1"), turn(login, "turn-2")},
			want: [][]supervise.Event{{hello, started}, {ended, supervise.StreamTurnStart{Claim: agentToken, Generation: 7, Turn: "turn-2"}}}},
		{name: "a launcher that says whether its agent owes a turn",
			states: []AgentState{with(turn(login, "turn-1"), func(s *AgentState) { s.OwesTurn = new(true) }), with(login, func(s *AgentState) { s.OwesTurn = new(false) })},
			want: [][]supervise.Event{{hello, started, supervise.StreamTurnOwed{Claim: agentToken, Generation: 7, Owes: true}},
				{ended, supervise.StreamTurnOwed{Claim: agentToken, Generation: 7}}}},
		{name: "a later run says hello and ends no turn of the run before it", states: []AgentState{turn(login, "turn-1"), next},
			want: [][]supervise.Event{{hello, started}, {helloOf(8, "thumb-2", "token-3")}}},
		{name: "a run of an earlier generation tells nothing", states: []AgentState{next, with(login, func(s *AgentState) { s.Connection = 6 })},
			want: [][]supervise.Event{{helloOf(8, "thumb-2", "token-3")}, nil}},
		{name: "a state read late from an earlier connection tells nothing", states: []AgentState{reconnected, turn(login, "turn-1")},
			want: [][]supervise.Event{{hello}, nil}},
		{name: "an open conversation is registered and ready with each state, before a turn starts",
			states: []AgentState{open, turn(open, "turn-1"), turn(open, "turn-1"), with(open, func(s *AgentState) { s.Connection = 2 })},
			want:   [][]supervise.Event{{hello, registered, ready}, {registered, ready, started}, {registered, ready, again}, nil}},
		{name: "a session whose conversation is not open yet is registered and not ready",
			states: []AgentState{with(open, func(s *AgentState) { s.Conversation = "" })}, want: [][]supervise.Event{{hello, registered}}},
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

func TestATurnWhoseEndTheLauncherHoldsBackIsOwedUntilTheEndComes(t *testing.T) {
	t.Parallel()
	idle := AgentState{Connection: 3, Generation: 7}
	in := func(turn string) AgentState { s := idle; s.Turn = turn; return s }
	unsent := func(s AgentState) AgentState { s.EndsUnsent = true; return s }
	for _, tc := range []struct {
		name  string
		steps func(a *Agents)
		owes  bool
	}{
		{name: "a turn that runs owes no end", steps: func(a *Agents) { a.Took(agentToken, in("turn-1")) }},
		{name: "the state says the turn is over and its end has not come", owes: true, steps: func(a *Agents) {
			a.Took(agentToken, in("turn-1"))
			a.Took(agentToken, idle)
		}},
		{name: "the end comes after the state", steps: func(a *Agents) {
			a.Took(agentToken, in("turn-1"))
			a.Took(agentToken, idle)
			a.Ended(agentToken, 7, "turn-1")
		}},
		{name: "the end comes before the state", steps: func(a *Agents) {
			a.Took(agentToken, in("turn-1"))
			a.Ended(agentToken, 7, "turn-1")
			a.Took(agentToken, idle)
		}},
		{name: "the end of an earlier turn leaves a later one owed", owes: true, steps: func(a *Agents) {
			a.Took(agentToken, in("turn-1"))
			a.Took(agentToken, in("turn-2"))
			a.Took(agentToken, idle)
			a.Ended(agentToken, 7, "turn-1")
		}},
		{name: "an end of an earlier run pays nothing", owes: true, steps: func(a *Agents) {
			a.Took(agentToken, in("turn-1"))
			a.Took(agentToken, idle)
			a.Ended(agentToken, 6, "turn-1")
		}},
		{name: "a new run owes nothing of the run before it", steps: func(a *Agents) {
			a.Took(agentToken, in("turn-1"))
			a.Took(agentToken, idle)
			a.Took(agentToken, AgentState{Connection: 4, Generation: 8})
		}},
		{name: "a forgotten claim owes nothing", steps: func(a *Agents) {
			a.Took(agentToken, in("turn-1"))
			a.Took(agentToken, idle)
			a.Forget(agentToken)
		}},
		{name: "a restarted daemon learns from the launcher's state that it holds an end not sent", owes: true, steps: func(a *Agents) {
			a.Took(agentToken, unsent(idle))
		}},
		{name: "the launcher's state after it sent that end owes nothing", steps: func(a *Agents) {
			a.Took(agentToken, unsent(idle))
			a.Ended(agentToken, 7, "turn-1")
			a.Took(agentToken, idle)
		}},
		{name: "the end alone, before the launcher's next state, leaves the state's word standing", owes: true, steps: func(a *Agents) {
			a.Took(agentToken, unsent(idle))
			a.Ended(agentToken, 7, "turn-1")
		}},
		{name: "an end not sent of an earlier run owes nothing for this one", steps: func(a *Agents) {
			a.Took(agentToken, unsent(AgentState{Connection: 3, Generation: 6}))
		}},
		{name: "a state read late from an earlier connection says nothing of an end not sent", steps: func(a *Agents) {
			a.Took(agentToken, idle)
			a.Took(agentToken, unsent(AgentState{Connection: 2, Generation: 7}))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			agents := NewAgents()
			tc.steps(agents)
			if got := agents.OwesTurnEnd(agentToken, 7); got != tc.owes {
				t.Fatalf("the run of generation 7 owes a turn end: %t, want %t", got, tc.owes)
			}
		})
	}
}

func TestTheStateOfARunIsToldOnlyOnceItsLauncherSaidIt(t *testing.T) {
	t.Parallel()
	agents := NewAgents()
	if agents.StateTold(agentToken, 7) {
		t.Fatal("a daemon that took no state, as after its restart, reads the run's state as told")
	}
	agents.Took(agentToken, AgentState{Connection: 1, Generation: 7})
	if !agents.StateTold(agentToken, 7) || agents.StateTold(agentToken, 8) {
		t.Fatalf("after the state of run 7, told(7) = %t and told(8) = %t, want true and false",
			agents.StateTold(agentToken, 7), agents.StateTold(agentToken, 8))
	}
	agents.Forget(agentToken)
	if agents.StateTold(agentToken, 7) {
		t.Fatal("a forgotten claim's run reads as told")
	}
}
