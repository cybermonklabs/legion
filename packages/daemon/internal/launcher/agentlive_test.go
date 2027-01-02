package launcher

import (
	"bufio"
	"bytes"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// writersStopWithin is INFRA-3570's limit for the writers of stopped work (R45).
const writersStopWithin = 10 * time.Second

const agentProgramArgument = "--legion-test-agent-program"

const trueCommand = "/bin/true"

type agentLive struct {
	conn     *roleConn
	log      *lockedBuffer
	private  string
	roleView string
	state    string
	work     string
	self     string
	logged   string
}

func newAgentLive(t *testing.T) *agentLive {
	t.Helper()
	return newAgentLiveOf(t, Config{})
}

// newAgentLiveBehindASymlink has the private directory as the image has it, where /var/run is a symlink to /run.
func newAgentLiveBehindASymlink(t *testing.T) *agentLive {
	t.Helper()
	image := testtmp.Dir(t, filepath.Join("var-run", RolePrivateDir, shimwire.GenerationDir(999), ompsessions.SocketName))
	if err := errors.Join(os.MkdirAll(filepath.Join(image, "run", RolePrivateDir), 0o700), os.Symlink("run", filepath.Join(image, "var-run"))); err != nil {
		t.Fatal(err)
	}
	return newAgentLiveOf(t, Config{PrivateDir: filepath.Join(image, "var-run", RolePrivateDir)})
}

func newAgentLiveOf(t *testing.T, cfg Config) *agentLive {
	t.Helper()
	state, work := t.TempDir(), t.TempDir()
	g := newSessionRigWith(t, cfg, shimwire.LauncherHelloAck{AgentRuns: true})
	return &agentLive{
		conn: g.roleConn, log: g.stderr, private: g.private, roleView: g.private,
		state: state, work: work, self: ownExecutable(t),
	}
}

func newNamespacedAgentLive(t *testing.T) *agentLive {
	t.Helper()
	return newNamespacedAgentLiveOf(t, Config{})
}

func newNamespacedAgentLiveOf(t *testing.T, cfg Config) *agentLive {
	t.Helper()
	requireRoleNamespaces(t)
	const role = "a"
	cfg.StopGrace = 5 * time.Second
	f := newFleetDialedOf(t, cfg, role)
	conn := f.role(role)
	conn.acknowledgeWith(shimwire.LauncherHelloAck{AgentRuns: true})
	scratch := filepath.Dir(f.rolesDir)
	state, work := filepath.Join(scratch, "state"), filepath.Join(scratch, "work")
	for _, dir := range []string{state, work} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return &agentLive{
		conn: conn, log: f.stderr,
		private:  filepath.Join(f.rolesDir, role, RolePrivateDir),
		roleView: filepath.Join(f.fixed, RolePrivateDir),
		state:    state, work: work, self: ownExecutable(t), logged: role + ": ",
	}
}

func ownExecutable(t *testing.T) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return self
}

func (a *agentLive) configDir() string { return filepath.Join(a.state, agentConfigDir) }

func (a *agentLive) socket(generation uint64) string {
	return filepath.Join(generationDir(a.private, generation), agentSocketFile)
}

func (a *agentLive) order(role string, generation uint64) shimwire.LauncherStart {
	return shimwire.LauncherStart{
		ID: "start-" + strconv.FormatUint(generation, 10), Generation: generation,
		Argv: []string{a.self, agentProgramArgument},
		Env: []string{
			"XDG_STATE_HOME=" + a.state,
			"HOME=" + a.work,
			"LEGION_WORKSPACE=" + a.work,
		},
		Files: map[string]string{"role.md": "You are the tester of the first way.\n"},
		Agent: &shimwire.LauncherAgentOrder{
			Program: shimwire.AgentProgramClaudeCode, Role: role, RoleType: "worker",
			Directory: a.work, Executable: trueCommand, SkillInstaller: trueCommand,
			RoleTextFile: filepath.Join(generationDir(a.roleView, generation), "role.md"),
			Model:        agentruntest.Model,
		},
	}
}

func (a *agentLive) start(t *testing.T, role string, generation uint64) {
	t.Helper()
	if result := a.conn.start(a.order(role, generation)); !result.OK {
		t.Fatalf("the start of the agent run: %q; the launcher's log:\n%s", result.Error, a.log.String())
	}
}

func (a *agentLive) conversation(t *testing.T) string {
	t.Helper()
	for range 200 {
		if child := a.conn.latest.Child; child != nil && child.Agent != nil && child.Agent.Conversation != "" {
			return child.Agent.Conversation
		}
		a.conn.next()
	}
	t.Fatalf("the launcher never told a conversation; its log:\n%s", a.log.String())
	return ""
}

func (a *agentLive) turnEnd(t *testing.T) shimwire.LauncherTurnEnded {
	t.Helper()
	for range 200 {
		if ended, ok := a.conn.next().(shimwire.LauncherTurnEnded); ok {
			a.conn.send(shimwire.LauncherTurnEndedAnswer{ID: ended.ID})
			return ended
		}
	}
	t.Fatalf("the launcher never told the end of a turn; its log:\n%s", a.log.String())
	return shimwire.LauncherTurnEnded{}
}

func (a *agentLive) prompt(t *testing.T, generation uint64, conversation, text string) launcherwire.TurnAnswer {
	t.Helper()
	return a.promptMessage(t, generation, conversation, randomID(), text)
}

func (a *agentLive) promptMessage(t *testing.T, generation uint64, conversation, message, text string) launcherwire.TurnAnswer {
	t.Helper()
	conn := a.askMessage(t, generation, conversation, message, text)
	if err := conn.SetReadDeadline(time.Now().Add(waitBound(t))); err != nil {
		t.Fatal(err)
	}
	read, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		t.Fatalf("the answer of the agent's socket: %v; the launcher's log:\n%s", err, a.log.String())
	}
	answer, err := launcherwire.DecodeTurnAnswer(read)
	if err != nil {
		t.Fatalf("the answer %s: %v", read, err)
	}
	return answer
}

func (a *agentLive) ask(t *testing.T, generation uint64, conversation, text string) net.Conn {
	t.Helper()
	return a.askMessage(t, generation, conversation, randomID(), text)
}

func (a *agentLive) askMessage(t *testing.T, generation uint64, conversation, message, text string) net.Conn {
	t.Helper()
	socket := a.socket(generation)
	var conn net.Conn
	if !testwait.Holds(waitBound(t), testwait.Poll, func() bool {
		dialed, err := net.Dial("unix", socket)
		if err != nil {
			return false
		}
		conn = dialed
		return true
	}) {
		t.Fatalf("the agent's socket %s never took a connection; the launcher's log:\n%s", socket, a.log.String())
	}
	t.Cleanup(func() { _ = conn.Close() })
	line, err := launcherwire.TurnRequest{
		ID: randomID(), Conversation: conversation, Message: message,
		Blocks: []acp.ContentBlock{acp.TextBlock(text)},
	}.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write(append(line, '\n')); err != nil {
		t.Fatal(err)
	}
	return conn
}

func (a *agentLive) turnOf(t *testing.T, role string, generation uint64, text string) shimwire.LauncherTurnEnded {
	t.Helper()
	a.start(t, role, generation)
	return a.checkTurn(t, generation, a.conversation(t), text)
}

func (a *agentLive) checkTurn(t *testing.T, generation uint64, conversation, text string) shimwire.LauncherTurnEnded {
	t.Helper()
	if answer, ok := a.prompt(t, generation, conversation, text).(launcherwire.TurnStarted); !ok {
		t.Fatalf("the agent's socket answered %#v, want a started turn", answer)
	}
	ended := a.turnEnd(t)
	switch {
	case ended.Generation != generation:
		t.Errorf("the end of the turn came under generation %d, want %d", ended.Generation, generation)
	case ended.Session != conversation:
		t.Errorf("the end of the turn came under the conversation %q, want %q", ended.Session, conversation)
	case ended.End.Reason != "completed":
		t.Errorf("the turn ended as %q, want completed", ended.End.Reason)
	case ended.End.Model != agentruntest.Model:
		t.Errorf("the turn ended with the model %q, want the one of the program that ran, %q", ended.End.Model, agentruntest.Model)
	}
	if said := a.log.String(); strings.Contains(said, text) {
		t.Errorf("the launcher's log carries what the agent was told:\n%s", said)
	}
	for _, line := range []string{"agent_start", "agent_end end_turn"} {
		said, lines := a.log.String(), 0
		for written := range strings.Lines(said) {
			if written == a.logged+line+"\n" {
				lines++
			}
		}
		if lines != 1 {
			t.Errorf("the launcher's log has the line %q %d times, want once:\n%s", a.logged+line, lines, said)
		}
	}
	shown := (&agentruntest.Agent{ConfigDir: a.configDir()}).Shown(conversation)
	if !slices.ContainsFunc(shown, func(said string) bool { return strings.Contains(said, text) }) {
		t.Errorf("the conversation of the program shows %q, want the prompt %q in it", shown, text)
	}
	return ended
}

func TestAnAgentProgramTakesAPromptAndItsTurnEndsAtTheDaemon(t *testing.T) {
	t.Parallel()
	newAgentLive(t).turnOf(t, "tester", 7, "say what you are")
}

func TestARunWhoseConversationTheProgramDoesNotKnowEndsAsAnExit(t *testing.T) {
	t.Parallel()
	a := newAgentLive(t)
	const generation = 9
	order := a.order("tester", generation)
	order.Agent.Conversation = "a-conversation-of-an-older-pod"
	if result := a.conn.start(order); !result.OK {
		t.Fatalf("the start of a run whose conversation the program does not know: %q; a start is answered when the program runs, and what the program says afterwards is an exit; the launcher's log:\n%s",
			result.Error, a.log.String())
	}
	exit := a.conn.awaitExit(generation)
	if exit.Code != shimwire.LauncherExitConversationUnknown {
		t.Errorf("the run ended with the code %d, want %d, the one of a conversation the program does not know", exit.Code, shimwire.LauncherExitConversationUnknown)
	}
	left, err := os.ReadDir(filepath.Join(a.configDir(), "projects", "-scripted"))
	if err == nil && len(left) > 0 {
		t.Errorf("the program opened %d conversation(s) in the place of the one it does not know", len(left))
	}
}

func TestAnAdapterThatKeepsNoIDEndsTheRunAndTheLogSaysWhy(t *testing.T) {
	t.Parallel()
	a := newAgentLive(t)
	const generation = 9
	order := a.order("tester", generation)
	order.Env = append(order.Env, agentruntest.UnchangedVariable+"=1")
	if result := a.conn.start(order); !result.OK {
		t.Fatalf("the start: %q; the launcher's log:\n%s", result.Error, a.log.String())
	}
	a.conn.awaitExit(generation)
	if said := a.log.String(); !strings.Contains(said, agentrun.ErrNoMessageID.Error()) {
		t.Errorf("the launcher's log does not say that the adapter keeps no ID of a message:\n%s", said)
	}
	if left, err := os.ReadDir(filepath.Join(a.configDir(), "projects")); err == nil && len(left) > 0 {
		t.Errorf("the program opened %d conversation(s) for a launcher that sends it nothing", len(left))
	}
}

func TestAnAgentProgramInNamespacesOfItsOwnTakesAPromptThroughRoleInit(t *testing.T) {
	t.Parallel()
	newNamespacedAgentLive(t).turnOf(t, "a", 7, "say what you are in your own namespaces")
}

func loggedAgentLive(t *testing.T, login *loginRig) *agentLive {
	t.Helper()
	g := newSessionRigWith(t, Config{roleFixedRoot: filepath.Dir(login.keyDir)}, shimwire.LauncherHelloAck{AgentRuns: true})
	return &agentLive{conn: g.roleConn, log: g.stderr, private: g.private, roleView: g.private,
		state: t.TempDir(), work: t.TempDir(), self: ownExecutable(t)}
}

func TestAStartedAgentProgramSeesThePodsProviderKey(t *testing.T) {
	t.Parallel()
	r := newLoginRig(t)
	a := loggedAgentLive(t, r)
	providers := t.TempDir()
	if err := os.WriteFile(filepath.Join(providers, "ANTHROPIC_API_KEY"), []byte("pod-provider-fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	seen := filepath.Join(a.work, "provider-seen")
	wrapper := filepath.Join(a.work, "program")
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\nprintf '%s' \"$ANTHROPIC_API_KEY\" >\"$LOGIN_PROVIDER_SEEN\"\nexec \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	order := a.order("tester", 9)
	order.Argv = append([]string{wrapper}, order.Argv...)
	order.Env = append(order.Env, r.env...)
	order.Env = append(order.Env, "LOGIN_PROVIDER_SEEN="+seen)
	order.Agent.ProviderEnvDir = providers
	if result := a.conn.start(order); !result.OK {
		t.Fatalf("the start with a pod provider key: %s", result.Error)
	}
	a.conversation(t)
	if got, err := os.ReadFile(seen); err != nil || string(got) != "pod-provider-fixture" {
		t.Fatalf("the started program saw provider %q (%v), want the pod's provider fixture", got, err)
	}
	a.conn.stop(9)
}

func TestTheDaemonsLoginRequestsAreAnsweredOnTheConnectionOfTheRun(t *testing.T) {
	t.Parallel()
	r := newLoginRig(t)
	a := loggedAgentLive(t, r)
	order := a.order("tester", 9)
	order.Env = append(order.Env, r.env...)
	if result := a.conn.start(order); !result.OK {
		t.Fatal(result.Error)
	}
	a.conversation(t)
	a.conn.send(shimwire.AgentSecretsEnrollment{ID: "enroll-9", Generation: 9, EnrollmentID: "enrollment-9"})
	if got, ok := a.conn.reply().(shimwire.AgentSecretsEnrollmentResult); !ok || !got.OK || got.ID != "enroll-9" {
		t.Fatalf("the enrollment answer: %#v, want success on the connection of the run", got)
	}
	a.conn.send(shimwire.AgentSecretsToken{ID: "token-9", Generation: 9})
	if got, ok := a.conn.reply().(shimwire.AgentSecretsTokenResult); !ok || !got.OK || got.ID != "token-9" || got.PodToken != loginPodToken {
		t.Fatalf("the token answer: %#v, want the pod token on the same connection", got)
	}
	renewer := r.renewerPID(t)
	a.conn.stop(9)
	waitFor(t, "the stopped run leaves no renewer", func() bool { return syscall.Kill(renewer, 0) == syscall.ESRCH })
}

func TestTheChildStateReadsThePodsRotatedToken(t *testing.T) {
	t.Parallel()
	r := newLoginRig(t)
	r.open(t)
	m := r.commands.m
	m.child.agentSecrets = r.login.Identity()
	if err := os.WriteFile(r.tokenFile, []byte("rotated-pod-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	var wire bytes.Buffer
	m.writer = shimwire.NewWriter(&wire)
	if err := m.state(); err != nil {
		t.Fatal(err)
	}
	frame, err := readFrame(shimwire.NewReader(&wire))
	if err != nil {
		t.Fatal(err)
	}
	state := frame.(shimwire.LauncherState)
	if state.Child == nil || state.Child.AgentSecrets == nil || state.Child.AgentSecrets.Thumbprint != loginThumbprint || state.Child.AgentSecrets.PodToken != "rotated-pod-token" {
		t.Fatalf("the state carries %#v, want the thumbprint and the rotated pod token", state.Child)
	}
}

func TestAStopDuringLoginRefusesTheStartAndLeavesNoProcess(t *testing.T) {
	t.Parallel()
	r := newLoginRig(t)
	marker := filepath.Join(r.keyDir, "keygen-pid")
	if err := os.WriteFile(r.binary, []byte("#!/bin/sh\nprintf '%s' \"$$\" >\"$AGENT_SECRETS_KEY_DIR/keygen-pid\"\nexec sleep 120\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	a := loggedAgentLive(t, r)
	order := a.order("tester", 9)
	order.Env = append(order.Env, r.env...)
	a.conn.send(order)
	pid := 0
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(2 * time.Millisecond) {
		// The shell makes the file before it writes the number.
		if body, _ := os.ReadFile(marker); len(body) > 0 {
			pid, _ = strconv.Atoi(string(body))
			break
		}
	}
	a.conn.send(shimwire.LauncherStop{ID: "stop-login-9", Generation: 9, GraceMs: 1000})
	if got, ok := a.conn.reply().(shimwire.LauncherStartResult); !ok || got.OK || !strings.Contains(got.Error, "keygen") {
		t.Errorf("the stopped login start answered %#v, want a refusal that names keygen", got)
	}
	if got, ok := a.conn.reply().(shimwire.LauncherStopResult); !ok || !got.OK {
		t.Fatalf("the stop during login: %#v", got)
	}
	if pid == 0 {
		t.Fatal("the launcher never started keygen before the program")
	}
	if err := syscall.Kill(pid, 0); err != syscall.ESRCH {
		t.Fatalf("keygen process %d remains after the stop: %v", pid, err)
	}
	if _, err := os.Stat(filepath.Join(a.configDir(), "projects")); !os.IsNotExist(err) {
		t.Fatalf("the stopped login left a program conversation: %v", err)
	}
}

func TestAFailedLoginRefusesTheStartWithItsReason(t *testing.T) {
	t.Parallel()
	r := newLoginRig(t)
	if err := os.WriteFile(r.binary, []byte("#!/bin/sh\nexit 23\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	a := loggedAgentLive(t, r)
	order := a.order("tester", 9)
	order.Env = append(order.Env, r.env...)
	if got := a.conn.start(order); got.OK || !strings.Contains(got.Error, "keygen") || !strings.Contains(got.Error, "23") {
		t.Errorf("the failed login start answered %#v, want a refusal that names keygen and exit 23", got)
	}
	a.conn.stop(9)
}
