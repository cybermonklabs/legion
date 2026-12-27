package acpbridge

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
)

const (
	wait     = 10 * time.Second
	agentEnv = "ACPBRIDGE_TEST_AGENT"
)

// TestMain is the adapter too: the bridge starts this binary, and agentEnv says how it behaves.
func TestMain(m *testing.M) {
	if mode := os.Getenv(agentEnv); mode != "" {
		runAgent(mode)
		return
	}
	os.Exit(m.Run())
}

// runAgent serves as much ACP as the bridge itself needs. In the mode "outlived" it starts a
// process that ignores SIGTERM's usual meaning for nobody: a sleep that stays after its parent.
func runAgent(mode string) {
	if path, ok := strings.CutPrefix(mode, "outlived:"); ok {
		child := exec.Command("sleep", "600")
		if err := child.Start(); err != nil {
			os.Exit(9)
		}
		_ = os.WriteFile(path, []byte(strconv.Itoa(child.Process.Pid)), 0o600)
	}
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var m struct {
			ID     *json.RawMessage `json:"id"`
			Method string           `json:"method"`
		}
		_ = json.Unmarshal(scanner.Bytes(), &m)
		switch m.Method {
		case acp.AgentMethodInitialize:
			fmt.Printf(`{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":1,"agentCapabilities":{}}}`+"\n", *m.ID)
		case acp.AgentMethodSessionNew:
			if mode == "no session" {
				fmt.Printf(`{"jsonrpc":"2.0","id":%s,"error":{"code":-32603,"message":"no room"}}`+"\n", *m.ID)
				continue
			}
			fmt.Printf(`{"jsonrpc":"2.0","id":%s,"result":{"sessionId":"ses-1"}}`+"\n", *m.ID)
		case acp.AgentMethodSessionCancel:
			fmt.Println(`{"jsonrpc":"2.0","method":"_test/cancelled","params":{}}`)
		case "_test/exit":
			os.Exit(7)
		}
	}
}

// asked is one call that the bridge made of the program, which the test answers.
type asked struct {
	Message
	turn  Turn
	err   error
	reply chan struct{}
}

// program is a scripted agent program. The test decides how each prompt and each steer ends.
type program struct {
	mode            string
	env             []string
	opened          chan struct{}
	host            Host
	prompts, steers chan *asked
	extensions      chan string

	mu   sync.Mutex
	conn *acpclient.Conn
	due  []string
	runs []string
	shut bool
}

func (p *program) Open(_ context.Context, env []string, _ string) (Launch, error) {
	p.env = env
	close(p.opened)
	return p, nil
}

func (p *program) Adapter() Adapter {
	return Adapter{Argv: []string{os.Args[0]}, Env: append(slices.Clone(p.env), agentEnv+"="+p.mode)}
}

func (p *program) Capabilities() acp.ClientCapabilities { return acp.ClientCapabilities{} }

func (p *program) Session(ctx context.Context, c *acpclient.Conn) (*acpclient.Session, error) {
	p.mu.Lock()
	p.conn = c
	p.mu.Unlock()
	return c.New(ctx, acp.NewSessionRequest{Cwd: "/", McpServers: []acp.McpServer{}})
}

func (p *program) Turns(_ *slog.Logger, _ int, h Host) (Turns, error) { p.host = h; return p, nil }

func (p *program) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.shut = true
	return nil
}

func (p *program) Update(acpclient.Update)                    {}
func (p *program) Extension(method string, _ json.RawMessage) { p.extensions <- method }

func (p *program) ask(ctx context.Context, to chan *asked, m Message) *asked {
	a := &asked{Message: m, reply: make(chan struct{})}
	to <- a
	select {
	case <-a.reply:
	case <-ctx.Done():
		a.turn = Turn{Lost: true}
	}
	return a
}

func (p *program) Prompt(ctx context.Context, _ *acpclient.Session, m Message) (Turn, error) {
	a := p.ask(ctx, p.prompts, m)
	return a.turn, a.err
}

func (p *program) Steer(ctx context.Context, _ *acpclient.Session, m Message) error {
	return p.ask(ctx, p.steers, m).err
}

func (p *program) Compact(context.Context, *acpclient.Session) error { return nil }

func (p *program) Due() (string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.due) == 0 {
		return "", false
	}
	text := p.due[0]
	p.due = p.due[1:]
	return text, true
}

func (p *program) Running() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.runs)
}

func (a *asked) ends(turn Turn)  { a.turn = turn; close(a.reply) }
func (a *asked) fails(err error) { a.err = err; close(a.reply) }

// clock gives each wait to the test, by its length.
type clock struct {
	mu    sync.Mutex
	waits map[time.Duration]chan time.Time
}

func (c *clock) After(d time.Duration) <-chan time.Time { return c.wait(d) }

func (c *clock) wait(d time.Duration) chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.waits[d] == nil {
		c.waits[d] = make(chan time.Time)
	}
	return c.waits[d]
}

type rig struct {
	t       *testing.T
	p       *program
	clock   *clock
	frames  chan map[string]any
	reports chan map[string]any
	shim    io.WriteCloser
	stop    context.CancelFunc
	done    chan struct{}
	code    int
	err     error
}

func start(t *testing.T, mode string) *rig {
	t.Helper()
	r := &rig{t: t, clock: &clock{waits: map[time.Duration]chan time.Time{}},
		frames: make(chan map[string]any, 256), reports: make(chan map[string]any, 16), done: make(chan struct{})}
	r.p = &program{mode: mode, opened: make(chan struct{}), prompts: make(chan *asked), steers: make(chan *asked), extensions: make(chan string, 16)}
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var report map[string]any
		_ = json.NewDecoder(req.Body).Decode(&report)
		r.reports <- report
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(daemon.Close)
	token := filepath.Join(t.TempDir(), "boot")
	if err := os.WriteFile(token, []byte("boot-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	in, shim := io.Pipe()
	out, frames := io.Pipe()
	r.shim = shim
	go func() {
		scanner := bufio.NewScanner(out)
		for scanner.Scan() {
			var frame map[string]any
			_ = json.Unmarshal(scanner.Bytes(), &frame)
			r.frames <- frame
		}
	}()
	ctx, stop := context.WithCancel(context.Background())
	r.stop = stop
	go func() {
		defer close(r.done)
		r.code, r.err = Run(ctx, Config{
			Program: r.p, Env: []string{"PATH=" + os.Getenv("PATH")}, Dir: "/", DaemonURL: daemon.URL, BootTokenFile: token, Generation: 3,
			Stdin: in, Stdout: frames, Log: testLog{t}, Clock: r.clock,
		})
	}()
	t.Cleanup(func() { r.end() })
	r.within("the program was opened", r.p.opened)
	return r
}

type testLog struct{ t *testing.T }

func (l testLog) Write(p []byte) (int, error) {
	fmt.Fprint(l.t.Output(), string(p))
	return len(p), nil
}

func (r *rig) within(what string, ch <-chan struct{}) {
	r.t.Helper()
	select {
	case <-ch:
	case <-time.After(wait):
		r.t.Fatalf("not within %s: %s", wait, what)
	}
}

func (r *rig) end() {
	r.stop()
	r.within("the bridge ended", r.done)
}

func got[T any](r *rig, what string, ch <-chan T) T {
	r.t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(wait):
		r.t.Fatalf("not within %s: %s", wait, what)
		panic("unreachable")
	}
}

// none holds that nothing comes. It is asked only after a later fact has shown the bridge past it.
func none[T any](r *rig, what string, ch <-chan T) {
	r.t.Helper()
	select {
	case v := <-ch:
		r.t.Fatalf("%s: %+v", what, v)
	default:
	}
}

// line sends the plugin's socket one line and gives back the channel of its answers.
func (r *rig) line(line string) <-chan map[string]any {
	r.t.Helper()
	conn, err := net.Dial("unix", envOf(r.p.env, InboxVariable))
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { _ = conn.Close() })
	if _, err := fmt.Fprintln(conn, line); err != nil {
		r.t.Fatal(err)
	}
	answers := make(chan map[string]any, 16)
	go func() {
		scanner := bufio.NewScanner(conn)
		for scanner.Scan() {
			var answer map[string]any
			_ = json.Unmarshal(scanner.Bytes(), &answer)
			answers <- answer
		}
	}()
	return answers
}

func (r *rig) message(id string) <-chan map[string]any {
	return r.line(fmt.Sprintf(`{"id":%q,"content":"text of %s"}`, id, id))
}

// turn is the next prompt, once the agent has shown that it took it.
func (r *rig) turn() *asked {
	r.t.Helper()
	a := got(r, "a prompt", r.p.prompts)
	r.p.host.Took(a.ID)
	return a
}

func envOf(env []string, name string) string {
	for _, pair := range env {
		if value, ok := strings.CutPrefix(pair, name+"="); ok {
			return value
		}
	}
	return ""
}

// frame is the next frame of one of the types, past every other.
func (r *rig) frame(types ...string) map[string]any {
	r.t.Helper()
	for {
		frame := got(r, "a frame of "+strings.Join(types, " or "), r.frames)
		if slices.Contains(types, frame["type"].(string)) {
			return frame
		}
	}
}

func (r *rig) wantAnswer(answers <-chan map[string]any, ok bool, text string) map[string]any {
	r.t.Helper()
	answer := got(r, "an answer to the plugin", answers)
	message, _ := answer["error"].(string)
	if answer["ok"] != ok || !strings.Contains(message, text) {
		r.t.Fatalf("the plugin was answered %v, want ok %t with %q", answer, ok, text)
	}
	return answer
}

// A message to an idle agent starts one turn. Its sender hears that the agent took it while the
// turn still runs, and the daemon gets the turn's frames and one report.
func TestAMessageToAnIdleAgentStartsOneTurn(t *testing.T) {
	t.Parallel()
	r := start(t, "plain")
	answers := r.line(`{"id":"m1","content":"do it","carried":"task-9"}`)
	turn := got(r, "a prompt", r.p.prompts)
	if turn.ID != "m1" || len(turn.Blocks) != 1 || turn.Blocks[0].Text.Text != "do it" {
		t.Fatalf("the agent was prompted with %+v", turn.Message)
	}
	r.frame("agent_start")
	r.p.host.Answered("anthropic", "haiku")
	if m := r.frame("message_end")["message"].(map[string]any); m["role"] != "assistant" || m["model"] != "haiku" {
		t.Errorf("the model's answer was shown as %v", m)
	}
	r.p.host.Took("m1")
	r.wantAnswer(answers, true, "")
	if m := r.frame("message_end")["message"].(map[string]any); m["customType"] != "envoy-message" || m["details"].(map[string]any)["event_id"] != "m1" {
		t.Errorf("the message's card was shown as %v", m)
	}
	turn.ends(Turn{Taken: []string{"m1"}})
	r.frame("agent_end")
	report := got(r, "a report of the turn", r.reports)
	if report["outcome"] != "clean" || report["carried"] != "task-9" || report["generation"] != 3.0 {
		t.Errorf("the turn was reported as %v", report)
	}
	none(r, "the sender was answered twice", answers)
	none(r, "a second turn started", r.p.prompts)
}

// A message during a turn goes into that turn, and starts none.
func TestAMessageDuringATurnIsSteeredIntoIt(t *testing.T) {
	t.Parallel()
	r := start(t, "plain")
	r.message("m1")
	turn := got(r, "a prompt", r.p.prompts)
	answers := r.message("m2")
	// The agent has not shown that it is in the turn, and a steer now would find it idle.
	if f := r.frame("agent_start"); f == nil {
		t.Fatal("no turn")
	}
	none(r, "a steer overtook the prompt", r.p.steers)
	r.p.host.Took("m1")
	steer := got(r, "a steer", r.p.steers)
	if steer.ID != "m2" {
		t.Fatalf("the agent was steered with %+v", steer.Message)
	}
	steer.fails(nil)
	turn.ends(Turn{Taken: []string{"m1", "m2"}})
	r.wantAnswer(answers, true, "")
	r.frame("agent_end")
	none(r, "a second turn started", r.p.prompts)
}

// A steer that the agent refused starts the next turn, before a message that came after it.
func TestARefusedSteerStartsTheNextTurnInItsPlace(t *testing.T) {
	t.Parallel()
	r := start(t, "plain")
	r.message("m1")
	turn := r.turn()
	second := r.message("m2")
	steer := got(r, "a steer", r.p.steers)
	third := r.message("m3")
	steer.fails(acpclient.ErrIdle)
	turn.ends(Turn{Taken: []string{"m1"}})

	turn = r.turn()
	if turn.ID != "m2" {
		t.Fatalf("the next turn is for %s, want m2, which came first", turn.ID)
	}
	steer = got(r, "the third message", r.p.steers)
	if steer.ID != "m3" {
		t.Fatalf("the agent was steered with %s, want m3", steer.ID)
	}
	steer.fails(nil)
	turn.ends(Turn{Taken: []string{"m2", "m3"}})
	r.wantAnswer(second, true, "")
	r.wantAnswer(third, true, "")
}

// A steer that the turn ended without starts the next turn, and its sender is answered once.
func TestASteerThatCameTooLateStartsTheNextTurn(t *testing.T) {
	t.Parallel()
	r := start(t, "plain")
	r.message("m1")
	turn := r.turn()
	answers := r.message("m2")
	steer := got(r, "a steer", r.p.steers)
	steer.fails(nil)
	turn.ends(Turn{Taken: []string{"m1"}, Left: []Message{steer.Message}})
	turn = got(r, "the next turn", r.p.prompts)
	if turn.ID != "m2" {
		t.Fatalf("the next turn is for %s, want m2", turn.ID)
	}
	none(r, "the sender was answered before the agent took it", answers)
	turn.ends(Turn{Taken: []string{"m2"}})
	r.wantAnswer(answers, true, "")
}

// A turn that failed gives its message back to the sender, and is reported with its status.
func TestAFailedTurnIsReportedAndGivesItsMessageBack(t *testing.T) {
	t.Parallel()
	r := start(t, "plain")
	answers := r.message("m1")
	turn := got(r, "a prompt", r.p.prompts)
	turn.ends(Turn{Failure: &TurnFailure{Message: "overloaded", HTTPStatus: 529, Code: "server_error"}, Left: []Message{turn.Message}})
	r.wantAnswer(answers, false, "had not taken")
	if m := r.frame("message_end")["message"].(map[string]any); m["stopReason"] != "error" || m["errorMessage"] != "overloaded" {
		t.Errorf("the failure was shown as %v", m)
	}
	report := got(r, "a report of the turn", r.reports)
	if report["outcome"] != "refused" || report["httpStatus"] != 529.0 || report["code"] != "server_error" || report["message"] != "overloaded" {
		t.Errorf("the turn was reported as %v", report)
	}
}

// What the program says nothing about is answered at the end of the next turn, and not lost.
func TestAMessageOfUnknownFateIsAnsweredAfterTheNextTurn(t *testing.T) {
	t.Parallel()
	r := start(t, "plain")
	r.message("m1")
	turn := r.turn()
	answers := r.message("m2")
	got(r, "a steer", r.p.steers).fails(nil)
	// One steer is on its way at a time, so this one shows that the first has come back.
	r.message("m3")
	got(r, "a second steer", r.p.steers).fails(acpclient.ErrIdle)
	turn.ends(Turn{Taken: []string{"m1"}})
	r.frame("agent_end")
	next := got(r, "the next turn", r.p.prompts)
	none(r, "the sender was answered at once", answers)
	next.ends(Turn{Taken: []string{"m3"}})
	r.wantAnswer(answers, false, "had not taken")
}

// A stop ends the turn that it names. A person's message that the turn left is withdrawn, and an
// agent's starts the next turn.
func TestAStopEndsTheTurnThatItNames(t *testing.T) {
	t.Parallel()
	r := start(t, "plain")
	watch := r.line(`{"id":"w","kind":"turns"}`)
	if state := got(r, "the watch's first state", watch); state["running"] != false {
		t.Fatalf("a turn runs before any message: %v", state)
	}
	r.message("m1")
	turn := r.turn()
	name := got(r, "the watch's next state", watch)["turn"].(string)
	person := r.line(`{"id":"p","content":"from a person","message":"dispatch-1"}`)
	fromPerson := got(r, "a steer", r.p.steers)
	fromPerson.fails(nil)
	agent := r.message("a")
	fromAgent := got(r, "a steer", r.p.steers)
	fromAgent.fails(nil)

	r.wantAnswer(r.line(`{"id":"s0","kind":"stop","turn":"another"}`), true, "")
	none(r, "the agent was cancelled for a turn that does not run", r.p.extensions)
	stopped := r.line(fmt.Sprintf(`{"id":"s1","kind":"stop","turn":%q}`, name))
	if method := got(r, "session/cancel at the agent", r.p.extensions); method != "_test/cancelled" {
		t.Fatalf("the agent said %s", method)
	}
	turn.ends(Turn{Cancelled: true, Taken: []string{"m1"}, Left: []Message{fromPerson.Message, fromAgent.Message}})
	answer := r.wantAnswer(stopped, true, "")
	if answer["outcome"] != "stopped" || fmt.Sprint(answer["withdrawn"]) != "[dispatch-1]" {
		t.Errorf("the stop was answered %v", answer)
	}
	if answer := r.wantAnswer(person, false, "withdrawn by a stop"); answer["code"] != "withdrawn" {
		t.Errorf("the person's message was answered %v", answer)
	}
	next := got(r, "the next turn", r.p.prompts)
	if next.ID != "a" {
		t.Fatalf("the next turn is for %s, want the agent's message", next.ID)
	}
	next.ends(Turn{Taken: []string{"a"}})
	r.wantAnswer(agent, true, "")
}

// A stop that the agent does not follow is answered at its bound, and messages flow again.
func TestAStopThatIsNotTakenIsAnsweredAtItsBound(t *testing.T) {
	t.Parallel()
	r := start(t, "plain")
	watch := r.line(`{"id":"w","kind":"turns"}`)
	got(r, "the watch's first state", watch)
	r.message("m1")
	turn := r.turn()
	name := got(r, "the watch's next state", watch)["turn"].(string)
	stopped := r.line(fmt.Sprintf(`{"id":"s1","kind":"stop","turn":%q}`, name))
	got(r, "session/cancel at the agent", r.p.extensions)
	r.message("m2")
	select {
	case r.clock.wait(turnStopTimeout) <- time.Time{}:
	case <-time.After(wait):
		t.Fatal("the bridge does not wait for the stop's bound")
	}
	if answer := r.wantAnswer(stopped, true, ""); answer["outcome"] != "not_taken" {
		t.Errorf("the stop was answered %v", answer)
	}
	got(r, "the message that waited for the stop", r.p.steers).fails(nil)
	turn.ends(Turn{Taken: []string{"m1", "m2"}})
}

// A turn that the agent starts by itself is shown and reported like any other.
func TestATurnOfTheAgentsOwn(t *testing.T) {
	t.Parallel()
	r := start(t, "plain")
	r.message("m1")
	got(r, "a prompt", r.p.prompts).ends(Turn{Taken: []string{"m1"}})
	r.frame("agent_end")
	got(r, "the first report", r.reports)
	r.p.host.TurnBegan()
	r.frame("agent_start")
	r.p.host.UsedTool("c1", "Bash", json.RawMessage(`{"command":"make"}`))
	if f := r.frame("tool_execution_start"); f["toolName"] != "Bash" || f["args"].(map[string]any)["command"] != "make" {
		t.Errorf("the tool was shown as %v", f)
	}
	r.p.host.TurnEnded(Turn{})
	r.frame("agent_end")
	if report := got(r, "a report of the agent's turn", r.reports); report["outcome"] != "clean" {
		t.Errorf("the turn was reported as %v", report)
	}
}

// A turn that the program asks for starts when the bridge next looks, with nobody to answer.
func TestADueTurnStarts(t *testing.T) {
	t.Parallel()
	r := start(t, "plain")
	r.p.mu.Lock()
	r.p.due, r.p.runs = []string{"the job has ended"}, []string{"job"}
	r.p.mu.Unlock()
	turn := make(chan *asked)
	go func() { turn <- <-r.p.prompts }()
	deadline := time.After(wait)
	for {
		select {
		case r.clock.wait(dueInterval) <- time.Time{}:
			continue
		case due := <-turn:
			if due.Blocks[0].Text.Text != "the job has ended" {
				t.Errorf("the turn is for %+v", due.Message)
			}
			due.ends(Turn{Taken: []string{due.ID}})
			r.frame("agent_end")
			return
		case <-deadline:
			t.Fatal("the turn that was due did not start")
		}
	}
}

// Everyone who waits hears that the agent ended, and the shim gets the agent's status.
func TestTheAgentsEndAnswersEveryoneWhoWaits(t *testing.T) {
	t.Parallel()
	r := start(t, "plain")
	answers := r.message("m1")
	got(r, "a prompt", r.p.prompts)
	r.p.mu.Lock()
	conn := r.p.conn
	r.p.mu.Unlock()
	_ = conn.Notify(t.Context(), "_test/exit", nil)
	r.wantAnswer(answers, false, "")
	r.within("the bridge ended", r.done)
	if r.code != 7 || r.err != nil {
		t.Errorf("Run = %d, %v, want the agent's own status 7", r.code, r.err)
	}
	if !r.p.shut {
		t.Error("the launch was not closed")
	}
}

// A stop of the bridge ends what the adapter started too, also a process that would outlive it.
func TestTheEndTakesTheWholeGroup(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "pid")
	r := start(t, "outlived:"+path)
	r.message("m1")
	got(r, "a prompt", r.p.prompts)
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	pid, _ := strconv.Atoi(string(body))
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("the process that the adapter started does not run, so this shows nothing: %v", err)
	}
	r.end()
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) && !zombie(pid) {
		t.Errorf("process %d still runs after the bridge ended (%v)", pid, err)
	}
}

func zombie(pid int) bool {
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return true
	}
	after := string(stat[strings.LastIndexByte(string(stat), ')')+1:])
	return strings.HasPrefix(strings.TrimSpace(after), "Z")
}

// An agent whose session does not open ends the bridge with the reason, and starts no turn.
func TestASessionThatDoesNotOpenEndsTheBridge(t *testing.T) {
	t.Parallel()
	r := start(t, "no session")
	r.within("the bridge ended", r.done)
	if r.code != 1 || r.err == nil || !strings.Contains(r.err.Error(), "no room") {
		t.Errorf("Run = %d, %v, want 1 with the agent's own words", r.code, r.err)
	}
	none(r, "a turn started", r.p.prompts)
}

// The shim asks for the state at any time.
func TestTheShimReadsTheState(t *testing.T) {
	t.Parallel()
	r := start(t, "plain")
	r.message("m1")
	turn := got(r, "a prompt", r.p.prompts)
	for _, want := range []bool{true, false} {
		_, _ = fmt.Fprintln(r.shim, `{"id":"q","type":"get_state"}`)
		if data := r.frame("response")["data"].(map[string]any); data["isStreaming"] != want {
			t.Errorf("the state is %v, want isStreaming %t", data, want)
		}
		if want {
			turn.ends(Turn{Taken: []string{"m1"}})
			r.frame("agent_end")
		}
	}
}
