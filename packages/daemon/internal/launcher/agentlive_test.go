package launcher

import (
	"bufio"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// agentProgramArgument is the first argument of this binary when a test starts it as the agent
// program of a run.
const agentProgramArgument = "--legion-test-agent-program"

const trueCommand = "/bin/true"

// agentLive is one run of the scripted agent program under a launcher that really runs: private is
// the launcher's own view of the role's private directory, and roleView the role's view of it, which
// is the same without namespaces.
type agentLive struct {
	conn     *roleConn
	log      *lockedBuffer
	private  string
	roleView string
	state    string
	work     string
	self     string
}

func newAgentLive(t *testing.T) *agentLive {
	t.Helper()
	g := newSessionRigWith(t, Config{}, shimwire.LauncherHelloAck{AgentRuns: true})
	return &agentLive{
		conn: g.roleConn, log: g.stderr, private: g.private, roleView: g.private,
		state: t.TempDir(), work: t.TempDir(), self: ownExecutable(t),
	}
}

func newNamespacedAgentLive(t *testing.T) *agentLive {
	t.Helper()
	requireRoleNamespaces(t)
	const role = "a"
	f := newFleetDialedOf(t, Config{StopGrace: 5 * time.Second}, role)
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
		state:    state, work: work, self: ownExecutable(t),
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
		ID: randomID(), Conversation: conversation, Message: randomID(),
		Blocks: []acp.ContentBlock{acp.TextBlock(text)},
	}.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write(append(line, '\n')); err != nil {
		t.Fatal(err)
	}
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

func (a *agentLive) turnOf(t *testing.T, role string, generation uint64, text string) shimwire.LauncherTurnEnded {
	t.Helper()
	a.start(t, role, generation)
	conversation := a.conversation(t)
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

func TestAnAgentProgramInNamespacesOfItsOwnTakesAPromptThroughRoleInit(t *testing.T) {
	t.Parallel()
	newNamespacedAgentLive(t).turnOf(t, "a", 7, "say what you are in your own namespaces")
}
