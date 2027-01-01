package launcherconn

import (
	"bufio"
	"context"
	"errors"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const loginPod = "pod-login"

func serveAgentLogin(t *testing.T, hello shimwire.LauncherHello, state shimwire.LauncherState) (Agents, *launcherPeer) {
	t.Helper()
	d := testLaunchers()
	hello.PodUID, hello.LauncherID = loginPod, "launcher"
	session := d.Accept(workerToken, testTree, time.Time{}, hello)
	server, peer := net.Pipe()
	t.Cleanup(func() { _ = server.Close(); _ = peer.Close() })
	if err := peer.SetDeadline(time.Now().Add(testwait.Remaining(t))); err != nil {
		t.Fatal(err)
	}
	go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	side := &launcherPeer{write: shimwire.NewWriter(peer), read: shimwire.NewReader(peer)}
	if err := side.write.WriteFrame(state); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Await(t.Context(), workerToken, loginPod); err != nil {
		t.Fatalf("the launcher's state never made its session ready: %v", err)
	}
	return d.Agents(), side
}

func agentLoginState(generation uint64, agent *shimwire.LauncherAgent) shimwire.LauncherState {
	return shimwire.LauncherState{Child: &shimwire.LauncherChild{Generation: generation, PID: 42, Agent: agent,
		AgentSecrets: &shimwire.AgentSecretsHello{Thumbprint: strings.Repeat("a", 43), PodToken: "header.payload.signature"}}}
}

func TestTheDaemonAsksTheLauncherOfTheRunToWriteTheAgentsEnrollment(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		ok      bool
		refused string
	}{
		{name: "the launcher writes it", ok: true},
		{name: "the launcher refuses it", refused: "the enrolment directory is read-only"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, peer := serveAgentLogin(t, shimwire.LauncherHello{AgentPrograms: []string{"claude-code"}}, agentLoginState(7, nil))
			written := make(chan error, 1)
			go func() { written <- r.AgentEnrollment(t.Context(), workerToken, loginPod, 7, "enrolment-1") }()
			asked := answerOf[shimwire.AgentSecretsEnrollment](t, peer)
			if asked.EnrollmentID != "enrolment-1" || asked.Generation != 7 || asked.ID == "" {
				t.Fatalf("the daemon asked %+v, want the enrolment of generation 7 under an id of its own", asked)
			}
			if err := peer.write.WriteFrame(shimwire.AgentSecretsEnrollmentResult{ID: asked.ID, OK: tc.ok, Error: tc.refused}); err != nil {
				t.Fatal(err)
			}
			err := <-written
			switch {
			case tc.ok && err != nil:
				t.Fatalf("AgentEnrollment = %v, want it written", err)
			case !tc.ok && (err == nil || !errorHolds(err, tc.refused)):
				t.Fatalf("AgentEnrollment = %v, want the launcher's own words %q", err, tc.refused)
			}
		})
	}
}

func TestTheDaemonReadsThePodsTokenOfARunFromItsLauncher(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		ok      bool
		token   string
		refused string
	}{
		{name: "the launcher reads it anew", ok: true, token: "pod-token-2"},
		{name: "the launcher cannot read it", refused: "the projected token is not mounted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, peer := serveAgentLogin(t, shimwire.LauncherHello{AgentPrograms: []string{"claude-code"}}, agentLoginState(7, nil))
			read := make(chan string, 1)
			failed := make(chan error, 1)
			go func() {
				token, err := r.AgentPodToken(t.Context(), workerToken, loginPod, 7)
				read <- token
				failed <- err
			}()
			asked := answerOf[shimwire.AgentSecretsToken](t, peer)
			if asked.Generation != 7 || asked.ID == "" {
				t.Fatalf("the daemon asked %+v, want the token of generation 7 under an id of its own", asked)
			}
			if err := peer.write.WriteFrame(shimwire.AgentSecretsTokenResult{ID: asked.ID, OK: tc.ok, PodToken: tc.token, Error: tc.refused}); err != nil {
				t.Fatal(err)
			}
			token, err := <-read, <-failed
			switch {
			case tc.ok && (err != nil || token != tc.token):
				t.Fatalf("AgentPodToken = %q, %v; want %q", token, err, tc.token)
			case !tc.ok && (!errors.Is(err, runtime.ErrTokenRefused) || !errorHolds(err, tc.refused)):
				t.Fatalf("AgentPodToken = %v, want a refused token that holds %q", err, tc.refused)
			case !tc.ok && token != "":
				t.Fatalf("AgentPodToken gave the token %q with a refusal", token)
			}
		})
	}
}

func TestOnlyTheLauncherThatRunsTheRecordedRunAnswersForItsAgent(t *testing.T) {
	t.Parallel()
	open := &shimwire.LauncherAgent{Session: "ses-1", Conversation: "conv-1", Turn: "turn-1"}
	for _, tc := range []struct {
		name       string
		programs   []string
		state      shimwire.LauncherState
		pod        string
		generation uint64
		connected  bool
		turn       string
	}{
		{name: "the run the launcher has now, in a turn", programs: []string{"claude-code"}, state: agentLoginState(7, open),
			pod: loginPod, generation: 7, connected: true, turn: "turn-1"},
		{name: "the same run between turns", programs: []string{"claude-code"},
			state: agentLoginState(7, &shimwire.LauncherAgent{Session: "ses-1", Conversation: "conv-1"}),
			pod:   loginPod, generation: 7, connected: true},
		{name: "a run whose conversation is not open yet", programs: []string{"claude-code"}, state: agentLoginState(7, nil),
			pod: loginPod, generation: 7, connected: true},
		{name: "another generation of the same claim", programs: []string{"claude-code"}, state: agentLoginState(7, open),
			pod: loginPod, generation: 8},
		{name: "another pod of the same claim", programs: []string{"claude-code"}, state: agentLoginState(7, open),
			pod: "pod-other", generation: 7},
		{name: "a launcher that runs no agent program", state: agentLoginState(7, open), pod: loginPod, generation: 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, _ := serveAgentLogin(t, shimwire.LauncherHello{AgentPrograms: tc.programs}, tc.state)
			sequence, connected := r.AgentConnection(workerToken, tc.pod, tc.generation)
			if connected != tc.connected || (connected && sequence == 0) {
				t.Fatalf("AgentConnection = %d, %v; want connected %v with a number of its own", sequence, connected, tc.connected)
			}
			turn, known := r.AgentTurn(workerToken, tc.pod, tc.generation)
			if known != tc.connected || turn != tc.turn {
				t.Fatalf("AgentTurn = %q, %v; want %q, %v", turn, known, tc.turn, tc.connected)
			}
		})
	}
}

func TestALoginRequestGoesOnlyToTheLauncherThatRunsTheRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		programs   []string
		pod        string
		generation uint64
	}{
		{name: "a launcher that runs no agent program", pod: loginPod, generation: 7},
		{name: "a request of an older generation", programs: []string{"claude-code"}, pod: loginPod, generation: 6},
		{name: "another pod of the claim", programs: []string{"claude-code"}, pod: "pod-other", generation: 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, peer := serveAgentLogin(t, shimwire.LauncherHello{AgentPrograms: tc.programs}, agentLoginState(7, nil))
			lines := make(chan string, 2)
			go func() {
				for {
					line, err := peer.read.ReadLine()
					if err != nil {
						return
					}
					lines <- string(line)
				}
			}()
			for what, ask := range map[string]func(context.Context) error{
				"the enrolment": func(ctx context.Context) error {
					return r.AgentEnrollment(ctx, workerToken, tc.pod, tc.generation, "enrolment-1")
				},
				"the token": func(ctx context.Context) error {
					_, err := r.AgentPodToken(ctx, workerToken, tc.pod, tc.generation)
					return err
				},
			} {
				ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
				err := ask(ctx)
				cancel()
				if err == nil || errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("%s = %v, want a refusal at once: that launcher does not run the run", what, err)
				}
			}
			select {
			case line := <-lines:
				t.Errorf("the launcher was sent %s, want no line: one that it does not know ends its connection", line)
			default:
			}
		})
	}
}

func errorHolds(err error, words string) bool {
	return err != nil && words != "" && strings.Contains(err.Error(), words)
}

type tellingAgentRuns struct {
	mu     sync.Mutex
	states []shimwire.LauncherChild
	late   []shimwire.LauncherLateReport
}

func (a *tellingAgentRuns) ReportsLate(_ claim.Token, late []shimwire.LauncherLateReport) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.late = late
}

func (r *tellingAgentRuns) Ordered(context.Context, claim.Token, string, uint64, string) error {
	return nil
}

func (a *tellingAgentRuns) StartTask(context.Context, claim.Token, string, shimwire.LauncherStartTask) shimwire.LauncherStartTaskAnswer {
	return shimwire.LauncherStartTaskAnswer{State: shimwire.StartTaskWait}
}

func (a *tellingAgentRuns) TurnEnded(context.Context, claim.Token, string, shimwire.LauncherTurnEnded) error {
	return nil
}

func (a *tellingAgentRuns) CallLimits() shimwire.LauncherCallLimits {
	return shimwire.LauncherCallLimits{}
}

func (a *tellingAgentRuns) AgentStateTold(_ claim.Token, _ string, _ uint64, child shimwire.LauncherChild) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.states = append(a.states, child)
}

func (a *tellingAgentRuns) told() []shimwire.LauncherChild {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.states)
}

func TestEachStateOfALauncherThatRunsAnAgentProgramReachesTheDaemon(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		programs []string
		told     int
	}{
		{name: "a launcher that runs one tells each state", programs: []string{"claude-code"}, told: 3},
		{name: "control: a launcher that runs none tells nothing", told: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runs := &tellingAgentRuns{}
			d := testLaunchers()
			d.AgentRuns = runs
			session := d.Accept(workerToken, testTree, time.Time{},
				shimwire.LauncherHello{PodUID: loginPod, LauncherID: "launcher", AgentPrograms: tc.programs})
			server, peer := net.Pipe()
			t.Cleanup(func() { _ = server.Close(); _ = peer.Close() })
			if err := peer.SetDeadline(time.Now().Add(testwait.Remaining(t))); err != nil {
				t.Fatal(err)
			}
			go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
			write := shimwire.NewWriter(peer)
			late := []shimwire.LauncherLateReport{{Key: "r1", Issue: "LEG-7", Attempt: "a1", Launch: 1, SavedAt: time.Unix(1, 0).UTC(), Why: "Dispatch answered 502"}}
			for _, state := range []shimwire.LauncherState{
				agentLoginState(7, nil),
				agentLoginState(7, &shimwire.LauncherAgent{Session: "ses-1", Conversation: "conv-1", Turn: "turn-1"}),
				{LastExit: &shimwire.LauncherExit{Generation: 7}, LateReports: late},
			} {
				if err := write.WriteFrame(state); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := d.Await(t.Context(), workerToken, loginPod); err != nil {
				t.Fatalf("the launcher's state never made its session ready: %v", err)
			}
			if tc.told == 0 {
				if told := runs.told(); len(told) != 0 {
					t.Fatalf("the daemon was told %+v, want nothing: this launcher runs no agent program", told)
				}
				return
			}
			testwait.Eventually(t, "the daemon to be told each state of the launcher's child",
				func() bool { return len(runs.told()) >= tc.told })
			runs.mu.Lock()
			if !slices.Equal(runs.late, late) {
				t.Errorf("the daemon heard of the late reports %+v, want %+v, also from a launcher without an agent", runs.late, late)
			}
			runs.mu.Unlock()
			told := runs.told()
			if told[0].Generation != 7 || told[0].Agent != nil || told[0].AgentSecrets == nil {
				t.Fatalf("the first state told %+v, want the run's login without a conversation", told[0])
			}
			if turn := told[1]; turn.Agent == nil || turn.Agent.Turn != "turn-1" {
				t.Fatalf("the second state told %+v, want the open turn of the agent", turn)
			}
			if gone := told[2]; gone.Generation != 0 {
				t.Fatalf("the last state told %+v, want that the launcher holds no agent", gone)
			}
		})
	}
}

func TestALauncherStateWithAnInvalidLoginIsRefusedBeforeItReachesTheClaim(t *testing.T) {
	t.Parallel()
	for _, invalid := range []bool{true, false} {
		name := "the malformed login is refused"
		if !invalid {
			name = "a valid login still reaches the claim"
		}
		t.Run(name, func(t *testing.T) {
			runs := &tellingAgentRuns{}
			d := testLaunchers()
			d.AgentRuns = runs
			session := d.Accept(workerToken, testTree, time.Time{},
				shimwire.LauncherHello{PodUID: loginPod, LauncherID: "launcher", AgentPrograms: []string{"claude-code"}})
			server, peer := net.Pipe()
			t.Cleanup(func() { _ = server.Close(); _ = peer.Close() })
			served := make(chan struct{})
			go func() {
				defer close(served)
				session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
			}()
			state := agentLoginState(7, nil)
			if invalid {
				state.Child.AgentSecrets.Thumbprint = "malformed"
			}
			if err := shimwire.NewWriter(peer).WriteFrame(state); err != nil {
				t.Fatal(err)
			}
			_ = peer.Close()
			testwait.Receive(t, "the launcher reader to finish", served)
			ready := false
			select {
			case <-session.ready:
				ready = true
			default:
			}
			if got := len(runs.told()); invalid && (ready || got != 0) || !invalid && (!ready || got != 1) {
				t.Fatalf("invalid %t: ready %t, states %d; want only the valid login accepted", invalid, ready, got)
			}
		})
	}
}
