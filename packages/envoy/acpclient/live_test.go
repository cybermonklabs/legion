package acpclient

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
)

// The live exchange runs this package against a real ACP agent in a process of its own, over its
// standard input and output, with a real model behind it. It is skipped where no agent is named,
// because it needs a program and a model that CI does not have. Name the agent with:
//
//	ACPCLIENT_LIVE_AGENT  a command, run by /bin/sh, that serves ACP on its stdin and stdout
//	ACPCLIENT_LIVE_CWD    the working directory a session opens in
//	ACPCLIENT_LIVE_CLI    the agent program itself, for the one test that seeds a session
//	ACPCLIENT_LIVE_ENV    the names, with commas between, of the variables that the programs get
//	                      from this process, such as the model's address; they get no other
const (
	liveAgentEnv = "ACPCLIENT_LIVE_AGENT"
	liveCwdEnv   = "ACPCLIENT_LIVE_CWD"
	liveCLIEnv   = "ACPCLIENT_LIVE_CLI"
	liveEnvEnv   = "ACPCLIENT_LIVE_ENV"
)

// liveHandler keeps what the agent sent, and answers every permission.
type liveHandler struct {
	mu         sync.Mutex
	updates    []Update
	extensions []string
	came       chan struct{}
}

func (h *liveHandler) Update(u Update) {
	h.mu.Lock()
	h.updates = append(h.updates, u)
	h.mu.Unlock()
	select {
	case h.came <- struct{}{}:
	default:
	}
}

func (h *liveHandler) Permission(_ context.Context, p acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	for _, option := range p.Options {
		if option.Kind == acp.PermissionOptionKindAllowAlways || option.Kind == acp.PermissionOptionKindAllowOnce {
			return acp.RequestPermissionResponse{
				Outcome: acp.RequestPermissionOutcome{Selected: &acp.RequestPermissionOutcomeSelected{OptionId: option.OptionId}},
			}, nil
		}
	}
	return acp.RequestPermissionResponse{}, errors.New("no option this client may take")
}

func (h *liveHandler) Extension(_ context.Context, method string, _ json.RawMessage) (any, *acp.RequestError) {
	h.mu.Lock()
	h.extensions = append(h.extensions, method)
	h.mu.Unlock()
	return map[string]any{}, nil
}

func (h *liveHandler) text() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out strings.Builder
	for _, u := range h.updates {
		if u.Typed == nil || u.Typed.Update.AgentMessageChunk == nil {
			continue
		}
		if block := u.Typed.Update.AgentMessageChunk.Content.Text; block != nil {
			out.WriteString(block.Text)
		}
	}
	return out.String()
}

func (h *liveHandler) kinds() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for _, u := range h.updates {
		out = append(out, u.Kind)
	}
	return out
}

// sawKind reports whether an update of that kind has reached the handler.
func (h *liveHandler) sawKind(kind string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, u := range h.updates {
		if u.Kind == kind {
			return true
		}
	}
	return false
}

func (h *liveHandler) sawExtension() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.extensions...)
}

// agentProcess is one ACP agent of its own, with its standard input and output joined into the
// ReadWriteCloser that Connect takes.
type agentProcess struct {
	cmd *exec.Cmd
	in  io.WriteCloser
	out io.ReadCloser
}

func (a *agentProcess) Read(p []byte) (int, error)  { return a.out.Read(p) }
func (a *agentProcess) Write(p []byte) (int, error) { return a.in.Write(p) }
func (a *agentProcess) Close() error {
	err := a.in.Close()
	_ = a.cmd.Process.Kill()
	return err
}

// liveEnv is the whole environment of a program that these tests start: PATH, and the variables
// that the caller named. This process's own can hold credentials of paid models.
func liveEnv() []string {
	env := []string{"PATH=" + os.Getenv("PATH"), "LANG=C.UTF-8"}
	for name := range strings.SplitSeq(os.Getenv(liveEnvEnv), ",") {
		if value, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+value)
		}
	}
	return env
}

func startLiveAgent(t *testing.T) *agentProcess {
	t.Helper()
	command := os.Getenv(liveAgentEnv)
	if command == "" {
		t.Skipf("no live agent: set %s to a command that serves ACP on its stdin and stdout", liveAgentEnv)
	}
	cmd := exec.Command("/bin/sh", "-c", command)
	cmd.Dir = os.Getenv(liveCwdEnv)
	cmd.Env = liveEnv()
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	agent := &agentProcess{cmd: cmd, in: in, out: out}
	t.Cleanup(func() {
		_ = agent.Close()
		_ = cmd.Wait()
	})
	return agent
}

func connectLive(t *testing.T, h Handler) *Conn {
	t.Helper()
	agent := startLiveAgent(t)
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	c, err := Connect(ctx, agent, Options{
		Client:  acp.Implementation{Name: "legion-acpclient", Version: "1"},
		Handler: h,
	})
	if err != nil {
		t.Fatalf("Connect to the live agent = %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func liveSession(t *testing.T, c *Conn) *Session {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()
	s, err := c.New(ctx, acp.NewSessionRequest{Cwd: os.Getenv(liveCwdEnv), McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatalf("New on the live agent = %v", err)
	}
	return s
}

// A real agent, in a process of its own, answers a prompt, and the handler has the turn's updates
// before Prompt returns.
func TestLivePromptAndUpdates(t *testing.T) {
	h := &liveHandler{came: make(chan struct{}, 1024)}
	c := connectLive(t, h)

	agent := c.Agent()
	if agent.ProtocolVersion != acp.ProtocolVersionNumber {
		t.Fatalf("the agent speaks ACP version %d", agent.ProtocolVersion)
	}
	name, version := "unnamed", "unknown"
	if agent.AgentInfo != nil {
		name, version = agent.AgentInfo.Name, agent.AgentInfo.Version
	}
	t.Logf("agent %s %s, steering offered: %t, loadSession: %t, resume offered: %t",
		name, version, c.steering, agent.AgentCapabilities.LoadSession,
		agent.AgentCapabilities.SessionCapabilities.Resume != nil)

	s := liveSession(t, c)
	if s.ID() == "" {
		t.Fatal("the agent gave the session no ID")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 180*time.Second)
	defer cancel()
	before := len(h.kinds())
	answer, err := s.Prompt(ctx, acp.PromptRequest{
		Prompt: []acp.ContentBlock{acp.TextBlock("Reply with exactly one word: PONG")},
	})
	if err != nil {
		t.Fatalf("Prompt = %v", err)
	}
	if answer.StopReason != acp.StopReasonEndTurn {
		t.Fatalf("the turn ended %q, want end_turn", answer.StopReason)
	}
	kinds := h.kinds()
	if len(kinds) <= before {
		t.Fatalf("the handler had no update of the turn, so this check cannot see one")
	}
	if got := h.text(); !strings.Contains(strings.ToUpper(got), "PONG") {
		t.Fatalf("the agent's text was %q, and every update of the turn must reach the handler before Prompt returns", got)
	}
	t.Logf("session %s, stop reason %s, %d updates: %v", s.ID(), answer.StopReason, len(kinds), kinds)
	if answer.Usage != nil {
		t.Logf("usage %+v", *answer.Usage)
	}
}

// Steer puts a message into a running turn, and Cancel stops that turn while the session stays.
func TestLiveSteerAndCancel(t *testing.T) {
	h := &liveHandler{came: make(chan struct{}, 1024)}
	c := connectLive(t, h)
	if !c.steering {
		t.Skip("the live agent does not offer the steering convention")
	}
	s := liveSession(t, c)

	ctx, cancel := context.WithTimeout(t.Context(), 180*time.Second)
	defer cancel()

	// An idle session consumes nothing and asks for a prompt instead.
	switch err := s.Steer(ctx, []acp.ContentBlock{acp.TextBlock("ignore this")}, nil); {
	case errors.Is(err, ErrIdle):
	case err == nil:
		t.Fatal("Steer on an idle session answered well; it must answer ErrIdle, having consumed nothing")
	default:
		t.Fatalf("Steer on an idle session = %v, want ErrIdle", err)
	}

	turn := make(chan error, 1)
	go func() {
		_, err := s.Prompt(ctx, acp.PromptRequest{
			Prompt: []acp.ContentBlock{acp.TextBlock("Run the shell command `sleep 20` and then reply with one word: SLEPT")},
		})
		turn <- err
	}()

	// Steer once the turn's own tool call is under way: that is the fact a mid-turn steer needs,
	// and waiting for it needs no clock.
	deadline := time.After(90 * time.Second)
	for !h.sawKind("tool_call") {
		select {
		case <-h.came:
		case err := <-turn:
			t.Fatalf("the turn ended before its tool call began, so there was nothing to steer into: %v", err)
		case <-deadline:
			t.Fatalf("the turn began no tool call in 90s; its updates were %v", h.kinds())
		}
	}
	if err := s.Steer(ctx, []acp.ContentBlock{acp.TextBlock("Also include the word MANGO.")}, nil); err != nil {
		t.Fatalf("Steer into a running turn = %v", err)
	}

	if err := s.Cancel(ctx); err != nil {
		t.Fatalf("Cancel = %v", err)
	}
	select {
	case err := <-turn:
		if err != nil {
			t.Fatalf("the cancelled turn = %v", err)
		}
	case <-time.After(90 * time.Second):
		t.Fatal("the turn did not end within 90s of Cancel")
	}

	// The session stays: it takes another prompt.
	answer, err := s.Prompt(ctx, acp.PromptRequest{Prompt: []acp.ContentBlock{acp.TextBlock("Reply with exactly one word: AGAIN")}})
	if err != nil {
		t.Fatalf("Prompt after Cancel = %v", err)
	}
	t.Logf("after the cancel the session answered %q, %s", h.text(), answer.StopReason)
}

// A second connection resumes the first one's session and the agent still knows what it learned.
// A resume of a session the agent does not hold is ErrNoSession, which is the control: it shows
// the check can fail.
func TestLiveResume(t *testing.T) {
	first := &liveHandler{came: make(chan struct{}, 1024)}
	c := connectLive(t, first)
	s := liveSession(t, c)

	ctx, cancel := context.WithTimeout(t.Context(), 180*time.Second)
	defer cancel()
	if _, err := s.Prompt(ctx, acp.PromptRequest{
		Prompt: []acp.ContentBlock{acp.TextBlock("Remember this word: ZEBRA42. Reply with exactly one word: OK")},
	}); err != nil {
		t.Fatalf("the first prompt = %v", err)
	}
	id := s.ID()
	_ = c.Close()

	second := &liveHandler{came: make(chan struct{}, 1024)}
	c2 := connectLive(t, second)
	if c2.agent.AgentCapabilities.SessionCapabilities.Resume == nil {
		t.Skip("the live agent does not offer session/resume")
	}

	// The control first: a session the agent does not hold.
	_, err := c2.Resume(ctx, acp.SessionId("00000000-0000-4000-8000-000000000000"), ReopenRequest{Cwd: os.Getenv(liveCwdEnv)})
	if !errors.Is(err, ErrNoSession) {
		t.Fatalf("Resume of a session the agent does not hold = %v, want ErrNoSession", err)
	}

	resumed, err := c2.Resume(ctx, id, ReopenRequest{Cwd: os.Getenv(liveCwdEnv)})
	if err != nil {
		t.Fatalf("Resume of %s = %v", id, err)
	}
	if _, err := resumed.Prompt(ctx, acp.PromptRequest{
		Prompt: []acp.ContentBlock{acp.TextBlock("What word did I ask you to remember? Reply with that word only.")},
	}); err != nil {
		t.Fatalf("the prompt after the resume = %v", err)
	}
	if got := second.text(); !strings.Contains(strings.ToUpper(got), "ZEBRA42") {
		t.Fatalf("the resumed session answered %q; it lost the conversation", got)
	}
	t.Logf("the resumed session answered %q", second.text())
}

// The daemon needs the session to carry an ID it chose, because it registers the pod's session
// with the broker under that ID before the agent has claimed its role. claude-agent-acp takes no
// ID over ACP: it answers -32002 for _meta.claudeCode.options.resume of an ID no transcript
// holds, and ignores both options.sessionId and options.reuseSessionId, which are its own
// internal names (/work/infra-8609/leadb-sessionid.mjs, run 2026-12-27).
//
// The route that works is to make the transcript first with the program itself, under our ID, and
// then Resume it. This test is that route, end to end through this package.
func TestLiveSeededSessionID(t *testing.T) {
	cli := os.Getenv(liveCLIEnv)
	if cli == "" {
		t.Skipf("no agent program: set %s to the program that makes a session under an ID we choose", liveCLIEnv)
	}
	chosen := newUUID(t)

	seed := exec.Command("/bin/sh", "-c", cli+" -p --session-id "+chosen+" 'Remember this word: NARWHAL8. Reply with exactly one word: OK'")
	seed.Dir = os.Getenv(liveCwdEnv)
	seed.Env = liveEnv()
	seed.Stderr = os.Stderr
	out, err := seed.Output()
	if err != nil {
		t.Fatalf("seeding a session under %s = %v", chosen, err)
	}
	t.Logf("the program seeded %s and answered %q", chosen, strings.TrimSpace(string(out)))

	h := &liveHandler{came: make(chan struct{}, 1024)}
	c := connectLive(t, h)
	ctx, cancel := context.WithTimeout(t.Context(), 180*time.Second)
	defer cancel()

	s, err := c.Resume(ctx, acp.SessionId(chosen), ReopenRequest{Cwd: os.Getenv(liveCwdEnv)})
	if err != nil {
		t.Fatalf("Resume of the ID we chose = %v", err)
	}
	if s.ID() != acp.SessionId(chosen) {
		t.Fatalf("the session came back as %q, want the ID we chose, %q", s.ID(), chosen)
	}
	if _, err := s.Prompt(ctx, acp.PromptRequest{
		Prompt: []acp.ContentBlock{acp.TextBlock("What word did I ask you to remember? Reply with that word only.")},
	}); err != nil {
		t.Fatalf("the prompt after the resume = %v", err)
	}
	if got := h.text(); !strings.Contains(strings.ToUpper(got), "NARWHAL8") {
		t.Fatalf("the session under our own ID answered %q; it is not the one the program seeded", got)
	}
	t.Logf("the session under our own ID %s answered %q", chosen, h.text())
}

// newUUID is a version 4 UUID, which is what the agent programs take as a session ID.
func newUUID(t *testing.T) string {
	t.Helper()
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatal(err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
