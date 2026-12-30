package launcher

import (
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTheLauncherSaysWhichAgentProgramsItRunsItself(t *testing.T) {
	t.Parallel()
	hello := newRig(t).hello
	if want := []string{shimwire.AgentProgramClaudeCode}; !slices.Equal(hello.AgentPrograms, want) {
		t.Errorf("the hello names the agent programs %q, want %q", hello.AgentPrograms, want)
	}
}

func TestTheStateOfARunCarriesItsConversationAndItsLogin(t *testing.T) {
	t.Parallel()
	out := &lockedBuffer{}
	m := &manager{role: "tester", private: t.TempDir(), requests: map[string]request{}, writer: shimwire.NewWriter(out)}
	login := &shimwire.AgentSecretsHello{Thumbprint: "C5WQkXy3u2nFSfiNT7VQ0ZQ6nLhxr9Dv4KpYmJ1t8Ag", PodToken: "head.body.signature"}
	m.child = &child{generation: 9, pid: 42, agentSecrets: login}
	if err := m.state(); err != nil {
		t.Fatal(err)
	}
	m.child.agentRun = &shimwire.LauncherAgent{Session: "ses-1", Conversation: "ses-1", Turn: "turn-1"}
	if err := m.state(); err != nil {
		t.Fatal(err)
	}
	states := decodeStates(t, out.String())
	if len(states) != 2 {
		t.Fatalf("the launcher sent %d states, want 2:\n%s", len(states), out.String())
	}
	if first := states[0].Child; first == nil || first.Agent != nil || first.AgentSecrets == nil || first.AgentSecrets.Thumbprint != login.Thumbprint {
		t.Errorf("the state before the conversation = %#v, want the login and no conversation", first)
	}
	if open := states[1].Child; open == nil || open.Agent == nil || open.Agent.Conversation != "ses-1" || open.Agent.Turn != "turn-1" {
		t.Errorf("the state of the open turn = %#v, want the conversation and the turn", open)
	}
}

func TestTheStateOfARunSaysThatItsAgentWaitsForATask(t *testing.T) {
	t.Parallel()
	out := &lockedBuffer{}
	m := &manager{role: "tester", private: t.TempDir(), requests: map[string]request{}, writer: shimwire.NewWriter(out)}
	m.child = &child{generation: 9, pid: 42}
	daemon := &agentDaemon{m: m, generation: 9, active: m.child}
	for i, waits := range []bool{true, false} {
		daemon.Changed(agentrun.State{Conversation: "ses-1", WantsTask: waits})
		testwait.Eventually(t, "the launcher sends its state", func() bool { return strings.Count(out.String(), "\n") > i })
		if last := decodeStates(t, out.String())[i].Child; last == nil || last.Agent == nil || last.Agent.WantsTask != waits {
			t.Errorf("the state = %#v, want that its agent waits for a task: %t", last, waits)
		}
	}
}

func decodeStates(t *testing.T, lines string) []shimwire.LauncherState {
	t.Helper()
	var states []shimwire.LauncherState
	for _, line := range strings.Split(strings.TrimSpace(lines), "\n") {
		frame, err := shimwire.Decode([]byte(line))
		if err != nil {
			t.Fatalf("decode %s: %v", line, err)
		}
		state, ok := frame.(shimwire.LauncherState)
		if !ok {
			t.Fatalf("the launcher sent %T, want a state", frame)
		}
		states = append(states, state)
	}
	return states
}

func TestTheLastStateThatTheLauncherSendsIsTheNewest(t *testing.T) {
	t.Parallel()
	out := &lockedBuffer{}
	held, release := make(chan struct{}), make(chan struct{})
	var asked atomic.Bool
	login := &AgentLogin{thumbprint: "thumbprint", tokenFile: filepath.Join(t.TempDir(), "none"), logf: func(string, ...any) {
		if asked.CompareAndSwap(false, true) {
			close(held)
			<-release
		}
	}}
	m := &manager{role: "tester", private: t.TempDir(), requests: map[string]request{}, writer: shimwire.NewWriter(out)}
	m.child = &child{generation: 9, pid: 42, login: login}
	daemon := &agentDaemon{m: m, generation: 9, active: m.child}
	daemon.Changed(agentrun.State{Conversation: "ses-1"})
	testwait.Receive(t, "the first state to be on its way", held)
	daemon.Changed(agentrun.State{Conversation: "ses-1", WantsTask: true})
	testwait.Holds(200*time.Millisecond, testwait.Poll, func() bool { return strings.Contains(out.String(), "\n") })
	close(release)
	testwait.Eventually(t, "the launcher sends both states", func() bool { return strings.Count(out.String(), "\n") == 2 })
	if last := decodeStates(t, out.String())[1].Child; last == nil || last.Agent == nil || !last.Agent.WantsTask {
		t.Errorf("the last state = %#v, want the newest one, in which the agent waits for a task", last)
	}
}
