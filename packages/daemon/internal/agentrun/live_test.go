package agentrun_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/codex"
)

// The live tests run a real agent program behind its real ACP adapter, with a real model. Each one
// skips without the variables that name them:
//
//	LEGION_TEST_CODEX_ACP          the directory of an install of @agentclientprotocol/codex-acp
//	LEGION_TEST_MODEL_URL          the model gateway, which speaks OpenAI's responses API under /v1
//	LEGION_TEST_MODEL_TOKEN_FILE   the file of the gateway's bearer token
//	LEGION_TEST_MODEL_ROUTE        what the gateway puts before the name of a model, openai when it is empty
//
// scripts/e2e/agent-view.sh --case own-turns runs them.

// TestOwnTurnsOnCodex shows that the end of a background job of Codex reaches the agent once, and starts at
// most one turn: the end of a command and of a subagent, while the agent is idle and in a later turn, and of
// a command after a person stopped the turn that started it. Such a stop also ends a subagent, and that
// starts no turn. The subagents run with both versions of Codex's tools for them, each with a small model that
// has that version by itself: another one does not always see the task of a subagent of the second version.
//
// A case says "the model did not" when the model did other things than it was asked. Such a run says
// nothing about the launcher.
func TestOwnTurnsOnCodex(t *testing.T) {
	install := os.Getenv("LEGION_TEST_CODEX_ACP")
	gateway := os.Getenv("LEGION_TEST_MODEL_URL")
	tokenFile := os.Getenv("LEGION_TEST_MODEL_TOKEN_FILE")
	if install == "" || gateway == "" || tokenFile == "" {
		t.Skip("LEGION_TEST_CODEX_ACP, LEGION_TEST_MODEL_URL and LEGION_TEST_MODEL_TOKEN_FILE name no codex-acp and no model")
	}
	token, err := os.ReadFile(tokenFile)
	if err != nil {
		t.Fatal(err)
	}
	const task = "with exactly the message \"Run the shell command `%s`, wait until it ends, and answer with its output only.\" "
	command := liveJob{"a command", "Call your tool exec_command once, with exactly the cmd `%s` and with yield_time_ms 1000. " +
		"Add nothing to the cmd: no `&`, no nohup, no disown and no redirection. The call returns while the command still " +
		"runs, and that is right. "}
	subagent := liveJob{"a subagent", "Call your tool spawn_agent once, for a new subagent, with a name that no earlier one has if it takes a name, " + task}
	secondTask := func(tool string) liveJob {
		return liveJob{"a second task of a subagent", "Call your tool " + tool + " once, for the subagent that you started last, " + task}
	}
	for name, version := range map[string]struct {
		model, config string
		cases         []liveCase
	}{
		"the first version of subagents": {"gpt-5.4-nano", "", []liveCase{
			{command, whileIdle, notices{launcher: 1}},
			{command, inLaterTurn, notices{launcher: 1}},
			{command, afterStop, notices{launcher: 1}},
			{subagent, whileIdle, notices{launcher: 1, codex: 1}},
			{subagent, inLaterTurn, notices{codex: 1}},
			{secondTask("send_input"), inLaterTurn, notices{launcher: 1}},
			{subagent, byStop, notices{}},
		}},
		"the second version of subagents": {"gpt-6-luna", "[features]\nmulti_agent_v2 = true\n", []liveCase{
			{subagent, whileIdle, notices{launcher: 1, codex: 1}},
			{subagent, inLaterTurn, notices{codex: 1}},
			{secondTask("followup_task"), inLaterTurn, notices{codex: 1}},
			{subagent, byStop, notices{}},
		}},
	} {
		t.Run(name, func(t *testing.T) {
			model := cmp.Or(os.Getenv("LEGION_TEST_MODEL_ROUTE"), "openai") + "/" + version.model
			r, seen := liveCodex(t, install, gateway, strings.TrimSpace(string(token)), model, version.config)
			for _, tc := range version.cases {
				t.Run(tc.job.name+" that ends "+tc.ends, func(t *testing.T) { tc.run(t, r, seen) })
			}
		})
	}
}

const (
	whileIdle   = "while the agent is idle"
	inLaterTurn = "in a later turn"
	afterStop   = "after a stop"
	byStop      = "by a stop"
)

type liveJob struct{ name, ask string }

type liveCase struct {
	job     liveJob
	ends    string
	notices notices
}

func (tc liveCase) run(t *testing.T, r *rig, seen *recorder) {
	free := func() bool { return r.daemon.last().Turn == "" }
	eventually(t, 2*time.Minute, "the turn of the case before did not end", free)
	before := len(r.daemon.ends())
	command, mark := marked(30)
	file := filepath.Join(r.settings.Directory, uuid.NewString()+".txt")
	ask := fmt.Sprintf(tc.job.ask+"Do not wait for it, and do not ask for its output. When its output reaches you later, "+
		"write exactly that output into the file %s with one shell command, and then end your turn. ", command, file)
	runs := func() bool { return seen.command(command) || tc.job.name != "a command" && seen.subagent() }
	if tc.ends == afterStop || tc.ends == byStop {
		turn := r.liveTurn(t, ask+"Then call exec_command with the cmd `sleep 300` and with yield_time_ms 30000.")
		eventually(t, time.Minute, "the model did not start the job and `sleep 300`",
			func() bool { return runs() && seen.command("sleep 300") })
		answer := send(r, launcherwire.StopRequest{ID: uuid.NewString(), Conversation: r.opened, Turn: turn},
			launcherwire.DecodeStopAnswer).within(time.Minute)
		t.Logf("the stop: %+v", answer)
	} else {
		r.liveTurn(t, ask+"Now end your turn at once.")
		eventually(t, 3*time.Minute, "the turn did not end", func() bool { return len(r.daemon.ends()) > before })
	}
	turns, quiet := 1, 40*time.Second // The job would have ended by then.
	if tc.ends != byStop {
		turns, quiet = 2, 15*time.Second
		if !runs() {
			t.Fatal("the model did not leave the job running when its turn ended")
		}
		if tc.ends == inLaterTurn {
			r.liveTurn(t, "Call exec_command with the cmd `sleep 25` and with yield_time_ms 30000. When it has ended, make the same "+
				"call once more. As soon as the output of the job from before reaches you, write it into its file as I asked. "+
				"End your turn when both calls have ended.")
		}
		eventually(t, 4*time.Minute, "the agent did not write the job's output "+mark, func() bool {
			got, err := os.ReadFile(file)
			return err == nil && strings.TrimSpace(string(got)) == mark
		})
		eventually(t, 2*time.Minute, "the turn with the result did not end", free)
	}
	time.Sleep(quiet)
	eventually(t, 2*time.Minute, "a second turn did not end", free)
	ends := r.daemon.ends()[before:]
	for _, end := range ends {
		t.Logf("the turn %s: %s", end.Turn, end.Reason)
	}
	if len(ends) != turns {
		t.Errorf("%d turns, want %d: the one that started the job, and one more if the job ended by itself", len(ends), turns)
	}
	said := messagesOf(t, r)
	var got notices
	for _, m := range said {
		switch {
		case !strings.Contains(m.text, mark):
		case m.codex:
			got.codex++
		case m.role == "user":
			got.launcher++
		}
	}
	if got != tc.notices {
		t.Errorf("the model got the result by %+v, want %+v", got, tc.notices)
	}
	if tc.ends == byStop {
		if seen.subagent() {
			t.Error("the updates, which each client gets, still show the subagent as running")
		}
		r.liveTurn(t, "Call no tool. Does the subagent that you started last still run? Answer with the word RUNS or the word ENDED only.")
		eventually(t, time.Minute, "the turn with the question did not end", func() bool { return len(r.daemon.ends()) > before+turns })
		said = messagesOf(t, r)[len(said):]
		t.Logf("after the stop: %+v", said)
		if answer := said[len(said)-1]; answer.role != "assistant" || strings.TrimSpace(answer.text) != "ENDED" {
			t.Errorf("the model says %q of the subagent that the stop ended", answer.text)
		}
	}
}

// notices counts the messages that gave the model a result: those of the launcher, and Codex's own.
type notices struct{ launcher, codex int }

// message is one of the conversation as Codex recorded it. Codex says that it is Codex's own about a subagent.
type message struct {
	role, text string
	codex      bool
}

func messagesOf(t *testing.T, r *rig) []message {
	t.Helper()
	found, err := filepath.Glob(filepath.Join(r.dir, "codex/sessions/*/*/*/rollout-*-"+r.opened+".jsonl"))
	if err != nil || len(found) != 1 {
		t.Fatalf("Codex's file of the conversation: %v, %v", found, err)
	}
	raw, err := os.ReadFile(found[0])
	if err != nil {
		t.Fatal(err)
	}
	var all []message
	for row := range strings.Lines(string(raw)) {
		var item struct {
			Type    string `json:"type"`
			Payload struct {
				Type    string `json:"type"`
				Role    string `json:"role"`
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"payload"`
		}
		if json.Unmarshal([]byte(row), &item) != nil || item.Type != "response_item" || item.Payload.Content == nil {
			continue
		}
		var texts []string
		for _, block := range item.Payload.Content {
			texts = append(texts, block.Text)
		}
		text := strings.Join(texts, "\n")
		all = append(all, message{item.Payload.Role, text, item.Payload.Type == "agent_message" || strings.Contains(text, "<subagent_notification>")})
	}
	return all
}

func eventually(t *testing.T, wait time.Duration, not string, holds func() bool) {
	t.Helper()
	for deadline := time.Now().Add(wait); !holds(); time.Sleep(200 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%s in %s", not, wait)
		}
	}
}

// marked gives a shell command that prints a mark after seconds, and that mark. The command holds
// the mark only as a product, so the model knows it only from the output.
func marked(seconds int) (command, mark string) {
	a, b := 1000+rand.IntN(9000), 1000+rand.IntN(9000)
	return fmt.Sprintf("sleep %d; echo BGW$((%d*%d))", seconds, a, b), fmt.Sprintf("BGW%d", a*b)
}

func liveCodex(t *testing.T, install, gateway, token, model, more string) (*rig, *recorder) {
	t.Helper()
	dir, err := os.MkdirTemp("", "own-turns-")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("the run's directory: %s", dir)
	for _, name := range []string{"work", "home", "codex"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	config := strings.Join([]string{
		`model_provider = "gateway"`,
		`model_reasoning_effort = "low"`,
		`check_for_update_on_startup = false`,
		`[model_providers.gateway]`,
		`name = "gateway"`,
		`base_url = "` + strings.TrimSuffix(gateway, "/") + `/v1"`,
		`wire_api = "responses"`,
		`env_key = "LEGION_TEST_MODEL_KEY"`,
		more,
	}, "\n")
	files := map[string]string{"role.md": "You are the implementer.", "codex/config.toml": config}
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	environment := []string{"PATH=/usr/local/bin:/usr/bin:/bin", "LANG=C.UTF-8", "HOME=" + filepath.Join(dir, "home"),
		"LEGION_TEST_MODEL_KEY=" + token}
	r := &rig{t: t, dir: dir, daemon: &daemon{}, settings: agentrun.Settings{
		Agent:          agentrun.Agent{Issue: "LEG-7", Role: "leg-7-implementer"},
		Run:            "live",
		Directory:      filepath.Join(dir, "work"),
		Environment:    environment,
		SkillInstaller: "/bin/true",
		RoleType:       "implementer",
		NewTries:       1,
		Socket:         filepath.Join(dir, "agent.sock"),
		Clients:        filepath.Join(dir, "acp.sock"),
		Journal:        filepath.Join(dir, "journal"),
		Saved:          filepath.Join(dir, "saved"),
		Log:            slog.New(slog.NewTextHandler(t.Output(), &slog.HandlerOptions{Level: slog.LevelInfo})),
	}}
	program, err := codex.Prepare(codex.Settings{
		Adapter:     []string{"/usr/local/bin/node", filepath.Join(install, "node_modules/@agentclientprotocol/codex-acp/dist/index.js")},
		Codex:       filepath.Join(install, "node_modules/@openai/codex-linux-x64/vendor/x86_64-unknown-linux-musl/bin/codex"),
		Environment: environment,
		Directory:   r.settings.Directory,
		Home:        filepath.Join(dir, "codex"),
		Socket:      r.settings.Socket,
		RoleText:    filepath.Join(dir, "role.md"),
		Model:       model,
	})
	if err != nil {
		t.Fatal(err)
	}
	updates, err := os.Create(filepath.Join(dir, "updates.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	seen := &recorder{Program: program, updates: updates, commands: make(map[acp.ToolCallId]string), subagents: make(map[acp.SessionId]bool)}
	host := &liveHost{errors: r.settings.Log}
	ctx, stop := context.WithCancel(context.Background())
	r.listener = &pipes{open: make(chan net.Conn), closed: make(chan struct{})}
	r.clients = &pipes{open: make(chan net.Conn), closed: make(chan struct{})}
	r.ended = make(chan error, 1)
	r.stop = stop
	go func() {
		r.ended <- agentrun.RunOn(ctx, r.settings, seen, host, r.daemon, r.listener, r.clients, time.Now)
	}()
	t.Cleanup(func() {
		stop()
		select {
		case err := <-r.ended:
			t.Logf("the runner ended: %v", err)
		case <-time.After(time.Minute):
			t.Error("the runner did not end in a minute")
		}
		host.end()
	})
	for deadline := time.Now().Add(2 * time.Minute); r.daemon.last().Conversation == ""; time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the conversation did not open in two minutes")
		}
	}
	r.opened = r.daemon.last().Conversation
	return r, seen
}

// liveTurn starts a turn and returns its ID.
func (r *rig) liveTurn(t *testing.T, text string) string {
	t.Helper()
	answer := send(r, launcherwire.TurnRequest{ID: uuid.NewString(), Conversation: r.opened, Message: uuid.NewString(),
		Blocks: []acp.ContentBlock{acp.TextBlock(text)}}, launcherwire.DecodeTurnAnswer).within(2 * time.Minute)
	started, ok := answer.(launcherwire.TurnStarted)
	if !ok {
		t.Fatalf("the turn got the answer %+v, want started", answer)
	}
	return started.Turn
}

// recorder writes each update of the program into the run's directory, with the job's end that the
// launcher read in it, and knows which jobs run.
type recorder struct {
	agentrun.Program
	updates *os.File

	mu        sync.Mutex
	commands  map[acp.ToolCallId]string
	subagents map[acp.SessionId]bool
}

func (p *recorder) Update(update acpclient.Update) agentrun.Signal {
	signal := p.Program.Update(update)
	row, err := json.Marshal(struct {
		At     time.Time       `json:"at"`
		Params json.RawMessage `json:"params"`
		Ended  []agentrun.Job  `json:"ended,omitempty"`
	}{time.Now(), update.Raw, signal.Ended})
	if err == nil {
		_, _ = p.updates.Write(append(row, '\n'))
	}
	var line struct {
		Update struct {
			Call    acp.ToolCallId `json:"toolCallId"`
			Title   string         `json:"title"`
			Status  string         `json:"status"`
			Session acp.SessionId  `json:"sessionId"`
			State   *struct {
				State string `json:"state"`
			} `json:"state"`
		} `json:"update"`
	}
	if json.Unmarshal(update.Raw, &line) != nil || p.Nested(update) {
		return signal
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	switch u := line.Update; {
	case update.Kind == "tool_call":
		p.commands[u.Call] = u.Title
	case u.Status == "completed" || u.Status == "failed":
		delete(p.commands, u.Call)
	case update.Kind == "subagent_update" && u.State != nil:
		p.subagents[u.Session] = u.State.State == "running"
	}
	return signal
}

// command says whether this command of the agent runs, and subagent whether any subagent does.
func (p *recorder) command(title string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Contains(slices.Collect(maps.Values(p.commands)), title)
}

func (p *recorder) subagent() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Contains(slices.Collect(maps.Values(p.subagents)), true)
}

// liveHost starts each command as a process of this machine, in a process group of its own.
type liveHost struct {
	errors    *slog.Logger
	processes []*liveProcess
}

func (h *liveHost) Start(_ context.Context, command agentrun.Command) (agentrun.Process, error) {
	cmd := exec.Command(command.Argv[0], command.Argv[1:]...)
	cmd.Env, cmd.Dir = command.Environment, command.Directory
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Stderr = logWriter{h.errors}
	inRead, inWrite, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	outRead, outWrite, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	cmd.Stdin, cmd.Stdout = inRead, outWrite
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	_, _ = inRead.Close(), outWrite.Close()
	p := &liveProcess{cmd: cmd, in: inWrite, out: outRead, exited: make(chan struct{})}
	go func() {
		p.err = cmd.Wait()
		close(p.exited)
	}()
	h.processes = append(h.processes, p)
	return p, nil
}

func (*liveHost) Run(context.Context, agentrun.Command) error { return nil }

func (h *liveHost) end() {
	for _, p := range h.processes {
		_ = p.End(context.Background())
	}
}

type liveProcess struct {
	cmd     *exec.Cmd
	in, out *os.File
	exited  chan struct{}
	err     error
}

func (p *liveProcess) Read(b []byte) (int, error)  { return p.out.Read(b) }
func (p *liveProcess) Write(b []byte) (int, error) { return p.in.Write(b) }
func (p *liveProcess) Close() error                { return errors.Join(p.in.Close(), p.out.Close()) }

func (p *liveProcess) Wait() error {
	<-p.exited
	return p.err
}

func (p *liveProcess) End(ctx context.Context) error {
	_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
	select {
	case <-p.exited:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

type logWriter struct{ log *slog.Logger }

func (w logWriter) Write(b []byte) (int, error) {
	w.log.Info("the program wrote", "text", strings.TrimSpace(string(b)))
	return len(b), nil
}
