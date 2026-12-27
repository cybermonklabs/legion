// Command acpcontrol drives one real agent program through acpclient, as Legion does, and prints one
// line for each fact: its name, then PASS, FAIL or UNKNOWN, then why. scripts/e2e/acp-control.sh runs
// it. A name never changes, because other checks read it (dispatch://INFRA-9958, #c-acp).
//
// A fact that could not be read is UNKNOWN and never PASS. The exit status is 0 only where each fact
// is PASS.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
)

// model is the model that the agent uses. A real one costs money and holds a credential, so nothing
// here is taken from this process's own environment: the caller names both.
type model struct {
	url  string
	name string
	key  string // a command that prints the credential, or empty
}

// program is one agent program. Its methods say what differs between programs, and no more.
type program interface {
	// ready makes the program's files in home and gives back the adapter to start. It is called again
	// for a restart, with the same home.
	ready(ctx context.Context, home string, m model) (*exec.Cmd, error)
	// open opens the session that the program had before in home, or its first.
	open(ctx context.Context, c *acpclient.Conn, home string) (*acpclient.Session, error)
	// compact compacts the conversation.
	compact(ctx context.Context, s *acpclient.Session) error
	// failure is the HTTP status of the model's answer in a turn that failed, or 0.
	failure(err error, heard []heard) int
	// background asks for a job that ends by itself and is then followed by a turn of the agent's own.
	background() string
}

var programs = map[string]func() (program, error){}

type fact struct {
	name string
	read func(context.Context, *control) error
}

// unknown is a fact that could not be read.
type unknown string

func (u unknown) Error() string { return string(u) }

var facts = []fact{
	{"idle-message-one-turn", idleMessage},
	{"message-in-turn-seen", messageInTurn},
	{"message-in-background-turn-seen", messageInBackgroundTurn},
	{"stop-keeps-agent", stopKeepsAgent},
	{"word-after-restart", wordAfterRestart},
	{"word-after-compaction", wordAfterCompaction},
	{"model-error-status", modelErrorStatus},
	{"plugin-loads-once", needs("the plugins of a role, which a launch by the daemon gives")},
	{"role-claim-after-restart", needs("Envoy and the daemon")},
}

func needs(what string) func(context.Context, *control) error {
	return func(context.Context, *control) error {
		return unknown("this script does not read it yet: it needs " + what)
	}
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("acpcontrol", flag.ContinueOnError)
	flags.SetOutput(stderr)
	name := flags.String("program", "", "the agent program: claude-code, codex or oh-my-pi")
	only := flags.String("only", "", "the facts to read, with commas between them (default: all)")
	list := flags.Bool("list", false, "print the names of the facts and stop")
	var m model
	flags.StringVar(&m.url, "model-url", "", "the address of the model's API")
	flags.StringVar(&m.name, "model", "", "the model's name")
	flags.StringVar(&m.key, "model-key-command", "", "a command that prints the model's credential")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if *list {
		for _, f := range facts {
			fmt.Fprintln(stdout, f.name)
		}
		return 0
	}
	wanted := facts
	if *only != "" {
		wanted = nil
		for name := range strings.SplitSeq(*only, ",") {
			i := slices.IndexFunc(facts, func(f fact) bool { return f.name == name })
			if i < 0 {
				fmt.Fprintf(stderr, "acpcontrol: no fact is named %q\n", name)
				return 2
			}
			wanted = append(wanted, facts[i])
		}
	}
	if m.url == "" || m.name == "" {
		fmt.Fprintln(stderr, "acpcontrol: --model-url and --model are required: a real model is used only where it is named")
		return 2
	}
	code := 0
	for _, f := range wanted {
		if !read(f, *name, m, stdout, stderr) {
			code = 1
		}
	}
	return code
}

// read reads one fact in a home of its own, so that no fact depends on another.
func read(f fact, name string, m model, stdout, stderr io.Writer) bool {
	err := func() error {
		start, ok := programs[name]
		if !ok {
			return unknown(fmt.Sprintf("this script does not start %q yet", name))
		}
		p, err := start()
		if err != nil {
			return unknown(err.Error())
		}
		home, err := os.MkdirTemp("", "acp-control-")
		if err != nil {
			return unknown(err.Error())
		}
		defer os.RemoveAll(home)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		c := &control{program: p, home: home, model: m, log: stderr}
		defer c.end()
		return f.read(ctx, c)
	}()
	var u unknown
	switch {
	case err == nil:
		fmt.Fprintf(stdout, "%s PASS\n", f.name)
	case errors.As(err, &u):
		fmt.Fprintf(stdout, "%s UNKNOWN %s\n", f.name, u)
	default:
		fmt.Fprintf(stdout, "%s FAIL %s\n", f.name, strings.ReplaceAll(err.Error(), "\n", " "))
	}
	return err == nil
}

// heard is one message of the agent, in the order in which it came.
type heard struct {
	kind   string // an update's kind, or an extension's method
	text   string // of an agent_message_chunk
	params json.RawMessage
}

// control is one agent and the client of it.
type control struct {
	program program
	home    string
	model   model
	log     io.Writer

	cmd     *exec.Cmd
	conn    *acpclient.Conn
	session *acpclient.Session

	mu    sync.Mutex
	heard []heard
	more  chan struct{}
}

func (c *control) hear(h heard) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.heard = append(c.heard, h)
	close(c.more)
	c.more = make(chan struct{})
}

func (c *control) Update(u acpclient.Update) {
	h := heard{kind: u.Kind, params: u.Raw}
	if u.Typed != nil && u.Typed.Update.AgentMessageChunk != nil && u.Typed.Update.AgentMessageChunk.Content.Text != nil {
		h.text = u.Typed.Update.AgentMessageChunk.Content.Text.Text
	}
	c.hear(h)
}

func (c *control) Extension(_ context.Context, method string, params json.RawMessage) (any, *acp.RequestError) {
	c.hear(heard{kind: method, params: params})
	return nil, acp.NewMethodNotFound(method)
}

func (c *control) Permission(context.Context, acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	c.hear(heard{kind: "a permission request"})
	return acp.RequestPermissionResponse{Outcome: acp.NewRequestPermissionOutcomeCancelled()}, nil
}

type stdio struct {
	io.Reader
	io.WriteCloser
}

// start starts the program and opens its session. What fails here is no fact about the program's
// control, so it is unknown.
func (c *control) start(ctx context.Context) error {
	c.mu.Lock()
	c.heard, c.more = nil, make(chan struct{})
	c.mu.Unlock()
	cmd, err := c.program.ready(ctx, c.home, c.model)
	if err != nil {
		return unknown("the program could not be readied: " + err.Error())
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Stderr = c.log
	in, err := cmd.StdinPipe()
	if err != nil {
		return unknown(err.Error())
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return unknown(err.Error())
	}
	if err := cmd.Start(); err != nil {
		return unknown("the adapter did not start: " + err.Error())
	}
	c.cmd = cmd
	c.conn, err = acpclient.Connect(ctx, stdio{out, in}, acpclient.Options{
		Client: acp.Implementation{Name: "legion-acp-control", Version: "1"}, Handler: c,
		Log: slog.New(slog.NewTextHandler(c.log, &slog.HandlerOptions{Level: slog.LevelWarn})),
	})
	if err != nil {
		return unknown("the adapter did not answer: " + err.Error())
	}
	c.session, err = c.program.open(ctx, c.conn, c.home)
	return err
}

// end ends the adapter and everything in its process group.
func (c *control) end() {
	if c.cmd == nil {
		return
	}
	if c.conn != nil {
		_ = c.conn.Close()
	}
	_ = syscall.Kill(-c.cmd.Process.Pid, syscall.SIGTERM)
	done := make(chan struct{})
	go func() {
		_ = c.cmd.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
	}
	_ = syscall.Kill(-c.cmd.Process.Pid, syscall.SIGKILL)
	<-done
	c.cmd, c.conn, c.session = nil, nil, nil
}

func blocks(text string) []acp.ContentBlock { return []acp.ContentBlock{acp.TextBlock(text)} }

// ask prompts, and gives back what the agent said in that turn.
func (c *control) ask(ctx context.Context, text string) (string, error) {
	from := c.now()
	answer, err := c.session.Prompt(ctx, acp.PromptRequest{Prompt: blocks(text)})
	if err != nil {
		return "", fmt.Errorf("the prompt %q failed: %w", text, err)
	}
	if answer.StopReason != acp.StopReasonEndTurn {
		return "", fmt.Errorf("the prompt %q ended with %s", text, answer.StopReason)
	}
	return c.said(from), nil
}

func (c *control) now() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.heard)
}

func (c *control) since(from int) []heard {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.heard[from:])
}

func (c *control) said(from int) string {
	var text strings.Builder
	for _, h := range c.since(from) {
		text.WriteString(h.text)
	}
	return text.String()
}

// until waits for the first message since from that is wanted.
func (c *control) until(ctx context.Context, from int, wanted func(heard) bool) bool {
	for {
		c.mu.Lock()
		more, found := c.more, slices.ContainsFunc(c.heard[from:], wanted)
		c.mu.Unlock()
		if found {
			return true
		}
		select {
		case <-more:
		case <-ctx.Done():
			return false
		case <-c.conn.Done():
			return false
		}
	}
}

func isTool(h heard) bool { return h.kind == string("tool_call") }

func holds(said, word string) bool { return strings.Contains(strings.ToUpper(said), word) }

const (
	longCommand = "Use your shell tool to run exactly this command: sleep 20 && echo SLEPT. Then reply with its output."
	recall      = "What code word did I ask you to remember earlier in this conversation? Reply with the word only, or NONE if you were not given one."
)

func idleMessage(ctx context.Context, c *control) error {
	if err := c.start(ctx); err != nil {
		return err
	}
	said, err := c.ask(ctx, "Reply with exactly one word: PONG")
	if err != nil {
		return err
	}
	if n := strings.Count(strings.ToUpper(said), "PONG"); n != 1 {
		return fmt.Errorf("the agent said PONG %d times: %q", n, said)
	}
	return nil
}

func messageInTurn(ctx context.Context, c *control) error {
	if err := c.start(ctx); err != nil {
		return err
	}
	from := c.now()
	turn := make(chan error, 1)
	go func() {
		_, err := c.session.Prompt(ctx, acp.PromptRequest{Prompt: blocks(longCommand)})
		turn <- err
	}()
	if !c.until(ctx, from, isTool) {
		return unknown("the agent used no tool, so no turn was long enough to send into")
	}
	if err := c.session.Steer(ctx, blocks("Additional instruction: end your final reply with the word MANGO."), nil); err != nil {
		return fmt.Errorf("the running turn did not take the message: %w", err)
	}
	if err := <-turn; err != nil {
		return fmt.Errorf("the turn failed: %w", err)
	}
	if said := c.said(from); !holds(said, "MANGO") {
		return fmt.Errorf("the agent did not follow the message in that turn: %q", said)
	}
	return nil
}

func messageInBackgroundTurn(ctx context.Context, c *control) error {
	if err := c.start(ctx); err != nil {
		return err
	}
	if _, err := c.ask(ctx, c.program.background()); err != nil {
		return err
	}
	from := c.now()
	if !c.until(ctx, from, isTool) {
		return unknown("the agent started no turn of its own with a tool in it")
	}
	err := c.session.Steer(ctx, blocks("Additional instruction: end your final reply with the word MANGO."), nil)
	if err != nil {
		return fmt.Errorf("the turn that the agent started did not take the message: %w", err)
	}
	if !c.until(ctx, from, func(h heard) bool { return holds(c.said(from), "MANGO") }) {
		return fmt.Errorf("the agent did not follow the message in its own turn: %q", c.said(from))
	}
	return nil
}

func stopKeepsAgent(ctx context.Context, c *control) error {
	if err := c.start(ctx); err != nil {
		return err
	}
	from := c.now()
	type ended struct {
		answer acp.PromptResponse
		err    error
	}
	turn := make(chan ended, 1)
	go func() {
		answer, err := c.session.Prompt(ctx, acp.PromptRequest{Prompt: blocks(longCommand)})
		turn <- ended{answer, err}
	}()
	if !c.until(ctx, from, isTool) {
		return unknown("the agent used no tool, so no turn was long enough to stop")
	}
	began := time.Now()
	if err := c.session.Cancel(ctx); err != nil {
		return err
	}
	e := <-turn
	if e.err != nil || e.answer.StopReason != acp.StopReasonCancelled {
		return fmt.Errorf("the stopped turn ended with %q, %v", e.answer.StopReason, e.err)
	}
	if took := time.Since(began); took > 15*time.Second {
		return fmt.Errorf("the turn ended %s after the stop, so its command may have ended it", took.Round(time.Second))
	}
	said, err := c.ask(ctx, "Reply with exactly one word: AGAIN")
	if err == nil && !holds(said, "AGAIN") {
		err = fmt.Errorf("the agent answered %q after the stop", said)
	}
	return err
}

func wordAfterRestart(ctx context.Context, c *control) error {
	if err := c.start(ctx); err != nil {
		return err
	}
	if said, err := c.ask(ctx, recall); err != nil {
		return err
	} else if holds(said, "ZEBRA42") {
		return unknown("the agent knew the word before it was told")
	}
	if _, err := c.ask(ctx, "Remember this code word: ZEBRA42. Reply only OK."); err != nil {
		return err
	}
	id := c.session.ID()
	c.end()
	if err := c.start(ctx); err != nil {
		return fmt.Errorf("the session did not open again: %w", err)
	}
	if c.session.ID() != id {
		return fmt.Errorf("the session is %s after the restart, and was %s", c.session.ID(), id)
	}
	said, err := c.ask(ctx, recall)
	if err == nil && !holds(said, "ZEBRA42") {
		err = fmt.Errorf("the agent answered %q after the restart", said)
	}
	return err
}

func wordAfterCompaction(ctx context.Context, c *control) error {
	if err := c.start(ctx); err != nil {
		return err
	}
	if _, err := c.ask(ctx, "Remember this code word: WALRUS7. Reply only OK."); err != nil {
		return err
	}
	if err := c.program.compact(ctx, c.session); err != nil {
		return fmt.Errorf("the conversation was not compacted: %w", err)
	}
	said, err := c.ask(ctx, recall)
	if err == nil && !holds(said, "WALRUS7") {
		err = fmt.Errorf("the agent answered %q after the compaction", said)
	}
	return err
}

// modelErrorStatus answers each call of the model with 529 from a server of its own, so it uses no
// real model.
func modelErrorStatus(ctx context.Context, c *control) error {
	overloaded := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "0")
		w.WriteHeader(529)
		_, _ = io.WriteString(w, `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`)
	}))
	defer overloaded.Close()
	c.model.url = overloaded.URL
	if err := c.start(ctx); err != nil {
		return err
	}
	from := c.now()
	_, err := c.session.Prompt(ctx, acp.PromptRequest{Prompt: blocks("Reply with exactly one word: OK")})
	if ctx.Err() != nil {
		return unknown("the program had not given up when the time was over")
	}
	if status := c.program.failure(err, c.since(from)); status != 529 {
		return fmt.Errorf("the turn reads as status %d with the error %v", status, err)
	}
	return nil
}
