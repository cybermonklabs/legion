package agentrun_test

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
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
//	LEGION_TEST_MODEL              the model, openai/gpt-5.4-nano when it is empty
//
// scripts/e2e/agent-view.sh --case own-turns runs them.

// TestOwnTurnsOnCodex shows that a background job of Codex that ends after the turn that started it
// gives the agent a turn with its result: a command, a subagent, a command that ends in a later turn,
// and a command that ends after a person stopped the turn.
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
	r := liveCodex(t, install, gateway, strings.TrimSpace(string(token)))

	start := "Run this shell command so that it goes on running after you end your turn: `%s`. " +
		"Start it with a yield time of 1000 ms, so that the call returns while the command still runs. " +
		"Do not wait for it and do not ask for its output. "
	write := "When you later learn the output of that command, write exactly that output into the file %s " +
		"with one shell command, and then end your turn."

	t.Run("a command that ends after its turn", func(t *testing.T) {
		command, want := marked(20)
		file := filepath.Join(r.settings.Directory, "command.txt")
		r.liveTurn(t, fmt.Sprintf(start+"End your turn at once. "+write, command, file))
		r.wantFile(t, file, want, 3*time.Minute)
	})

	t.Run("a subagent that ends after its turn", func(t *testing.T) {
		command, want := marked(20)
		file := filepath.Join(r.settings.Directory, "subagent.txt")
		r.liveTurn(t, fmt.Sprintf("Start one subagent with this task: run the shell command `%s` and answer with its "+
			"output only. Do not wait for the subagent: end your turn at once after you started it. When you later "+
			"learn the subagent's answer, write exactly that answer into the file %s with one shell command, and then "+
			"end your turn.", command, file))
		r.wantFile(t, file, want, 4*time.Minute)
	})

	t.Run("a command that ends in a later turn", func(t *testing.T) {
		command, want := marked(30)
		file := filepath.Join(r.settings.Directory, "later.txt")
		r.liveTurn(t, fmt.Sprintf(start+"End your turn at once. "+write, command, file))
		r.liveTurn(t, "Run the shell command `sleep 60` in the foreground, wait until it ends, and then end your turn.")
		r.wantFile(t, file, want, 4*time.Minute)
	})

	t.Run("a command that ends after a stop", func(t *testing.T) {
		command, want := marked(30)
		file := filepath.Join(r.settings.Directory, "stopped.txt")
		turn := r.liveTurn(t, fmt.Sprintf(start+"Then run the shell command `sleep 300` in the foreground and wait "+
			"until it ends. "+write, command, file))
		time.Sleep(15 * time.Second)
		answer := send(r, launcherwire.StopRequest{ID: uuid.NewString(), Conversation: r.opened, Turn: turn},
			launcherwire.DecodeStopAnswer).within(time.Minute)
		t.Logf("the stop: %+v", answer)
		r.wantFile(t, file, want, 4*time.Minute)
	})
}

// marked gives a shell command that prints a mark after seconds, and that mark. The command holds
// the mark only as a product, so the model knows it only from the output.
func marked(seconds int) (command, mark string) {
	a, b := 1000+rand.IntN(9000), 1000+rand.IntN(9000)
	return fmt.Sprintf("sleep %d; echo BGW$((%d*%d))", seconds, a, b), fmt.Sprintf("BGW%d", a*b)
}

func liveCodex(t *testing.T, install, gateway, token string) *rig {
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
		``,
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
		Model:       cmp.Or(os.Getenv("LEGION_TEST_MODEL"), "openai/gpt-5.4-nano"),
	})
	if err != nil {
		t.Fatal(err)
	}
	host := &liveHost{errors: r.settings.Log}
	ctx, stop := context.WithCancel(context.Background())
	r.listener = &pipes{open: make(chan net.Conn), closed: make(chan struct{})}
	r.clients = &pipes{open: make(chan net.Conn), closed: make(chan struct{})}
	r.ended = make(chan error, 1)
	r.stop = stop
	go func() {
		r.ended <- agentrun.RunOn(ctx, r.settings, program, host, r.daemon, r.listener, r.clients, time.Now)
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
	return r
}

// liveTurn sends a turn and returns its ID, when it has ended.
func (r *rig) liveTurn(t *testing.T, text string) string {
	t.Helper()
	ends := len(r.daemon.ends())
	answer := send(r, launcherwire.TurnRequest{ID: uuid.NewString(), Conversation: r.opened, Message: uuid.NewString(),
		Blocks: []acp.ContentBlock{acp.TextBlock(text)}}, launcherwire.DecodeTurnAnswer).within(2 * time.Minute)
	started, ok := answer.(launcherwire.TurnStarted)
	if !ok {
		t.Fatalf("the turn got the answer %+v, want started", answer)
	}
	if !strings.Contains(text, "sleep 300") {
		for deadline := time.Now().Add(3 * time.Minute); len(r.daemon.ends()) == ends; time.Sleep(time.Second) {
			if time.Now().After(deadline) {
				t.Fatalf("the turn %s did not end in three minutes", started.Turn)
			}
		}
	}
	return started.Turn
}

// wantFile waits until the agent has written the mark into the file, in a turn that nobody but the
// runner started.
func (r *rig) wantFile(t *testing.T, file, mark string, wait time.Duration) {
	t.Helper()
	for deadline := time.Now().Add(wait); ; time.Sleep(time.Second) {
		got, err := os.ReadFile(file)
		if err == nil && strings.TrimSpace(string(got)) == mark {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the file %s holds %q (%v) after %s, want %q", file, got, err, wait, mark)
		}
	}
	var reasons []string
	for _, end := range r.daemon.ends() {
		reasons = append(reasons, end.Turn+" "+string(end.Reason))
	}
	t.Logf("the ends so far: %s", strings.Join(reasons, ", "))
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
