// Command zzrun runs one agent as the launcher does, outside a pod: the real runner, with the program of STAND_PROGRAM
// behind it (omp, claude or codex). Its host
// starts processes here, and its daemon and its Dispatch only write down what they are told. It is never merged.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/claudecode"
	"github.com/sjawhar/legion/daemon/internal/agentrun/codex"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/agentrun/ohmypi"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
)

type process struct {
	cmd     *exec.Cmd
	in, out *os.File
	exited  chan struct{}
	err     error
}

func (p *process) Read(b []byte) (int, error)  { return p.out.Read(b) }
func (p *process) Write(b []byte) (int, error) { return p.in.Write(b) }
func (p *process) Close() error                { return errors.Join(p.in.Close(), p.out.Close()) }

func (p *process) Wait() error {
	<-p.exited
	return p.err
}

// End gives Oh My Pi the time to write, as the launcher does, and then ends its group.
func (p *process) End(ctx context.Context) error {
	_ = p.cmd.Process.Signal(os.Interrupt)
	select {
	case <-p.exited:
	case <-time.After(12 * time.Second):
	case <-ctx.Done():
	}
	_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
	select {
	case <-p.exited:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

type host struct{ said *os.File }

func (h host) Start(_ context.Context, command agentrun.Command) (agentrun.Process, error) {
	cmd := exec.Command(command.Argv[0], command.Argv[1:]...)
	cmd.Env, cmd.Dir, cmd.Stderr = command.Environment, command.Directory, h.said
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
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
	p := &process{cmd: cmd, in: inWrite, out: outRead, exited: make(chan struct{})}
	go func() {
		p.err = cmd.Wait()
		close(p.exited)
	}()
	return p, nil
}

// Run gives each command a group of its own and ends the whole group with it, as far as a host without a role-init can.
func (h host) Run(ctx context.Context, command agentrun.Command) error {
	cmd := exec.Command(command.Argv[0], command.Argv[1:]...)
	cmd.Env, cmd.Dir, cmd.Stdout, cmd.Stderr = command.Environment, command.Directory, h.said, h.said
	if command.Output != nil {
		cmd.Stdout, cmd.WaitDelay = command.Output, time.Second
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	ended := context.AfterFunc(ctx, func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) })
	defer ended()
	err := cmd.Wait()
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	if exit := (*exec.ExitError)(nil); ctx.Err() == nil && errors.As(err, &exit) {
		return &agentrun.ExitError{Code: exit.ExitCode(), Err: err}
	}
	return errors.Join(err, ctx.Err())
}

// book is the daemon and the Dispatch of the run: one line for each thing that they are told.
type book struct {
	mu           sync.Mutex
	file         *os.File
	conversation string
}

func (b *book) line(what string, value any) {
	b.mu.Lock()
	defer b.mu.Unlock()
	_ = json.NewEncoder(b.file).Encode(map[string]any{"at": time.Now().UTC().Format(time.RFC3339Nano), "what": what, "value": value})
}

func (b *book) TurnEnded(_ context.Context, end journal.End) error {
	b.line("turn ended", end)
	return nil
}

func (b *book) Opened(agentrun.Orders) { b.line("opened", nil) }

func (b *book) Changed(state agentrun.State) {
	b.line("state", state)
	if state.Conversation != "" {
		if err := os.WriteFile(b.conversation+".new", []byte(state.Conversation), 0o600); err == nil {
			_ = os.Rename(b.conversation+".new", b.conversation)
		}
	}
}

func (b *book) Send(_ context.Context, key string, _ launcherwire.SavedRequest) (int, string, error) {
	b.line("saved request", key)
	return 200, "{}", nil
}

func run() error {
	dir := os.Getenv("STAND_DIR")
	at := func(name string) string { return filepath.Join(dir, name) }
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	conn, err := ompsessions.Connect(ctx, at("dsn"))
	if err != nil {
		return err
	}
	if err := errors.Join(ompsessions.CreateTables(ctx, conn), conn.Close(ctx)); err != nil {
		return err
	}
	said, err := os.OpenFile(at("logs/omp.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	file, err := os.OpenFile(at("logs/states.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	before, _ := os.ReadFile(at("session"))
	environment := []string{
		"HOME=" + at("home"), "PATH=" + os.Getenv("PATH"), "LANG=C.UTF-8", "TMPDIR=" + at("tmp"),
		ompsessions.StorageVariable + "=" + ompsessions.SQLStorage, ompsessions.DSNFileVariable + "=" + at("dsn"),
	}
	settings := agentrun.Settings{
		Agent: agentrun.Agent{Issue: "INFRA-8609", Role: "infra-8609-implementer"}, Run: fmt.Sprintf("stand-%d", time.Now().Unix()),
		Conversation: strings.TrimSpace(string(before)), Directory: at("work"), Environment: environment,
		SkillInstaller: "/bin/true", RoleType: "implementer", NewTries: 1,
		Socket: at("agent.sock"), Clients: at("acp.sock"), Journal: at("journal"), Saved: at("saved"),
		Log: slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo})),
	}
	program, err := prepare(at, &settings)
	if err != nil {
		return err
	}
	if name := os.Getenv("STAND_PROGRAM"); name != "omp" && os.Getenv("OLD_WRITERS") == "" {
		settings.Writers = func(conversation string) string { return at(name + "/legion-writers-" + conversation + ".ndjson") }
	}
	b := &book{file: file, conversation: at("session")}
	return agentrun.Run(ctx, settings, program, host{said}, b, b)
}

// prepare gives the program of STAND_PROGRAM, and settings its environment. All of them speak with the stand's model proxy.
func prepare(at func(string) string, settings *agentrun.Settings) (agentrun.Program, error) {
	proxy, model := "http://127.0.0.1:"+os.Getenv("STAND_MODEL_PORT"), os.Getenv("STAND_MODEL")
	adapter := func(name string) []string {
		return []string{"node", filepath.Join(os.Getenv("STAND_ADAPTER"), "node_modules/@agentclientprotocol", name, "dist/index.js")}
	}
	switch name := os.Getenv("STAND_PROGRAM"); name {
	case "omp":
		return ohmypi.Prepare(ohmypi.Settings{
			Program: []string{os.Getenv("STAND_OMP"), "acp"}, Environment: settings.Environment, Directory: settings.Directory,
			Socket: settings.Socket, RoleText: at("role.md"), Model: model,
		})
	case "claude":
		settings.Environment = append(settings.Environment, "ANTHROPIC_BASE_URL="+proxy, "ANTHROPIC_API_KEY=stand", "DISABLE_TELEMETRY=1",
			"DISABLE_ERROR_REPORTING=1", "DISABLE_AUTOUPDATER=1", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1")
		for _, each := range []string{"ANTHROPIC_MODEL", "ANTHROPIC_DEFAULT_HAIKU_MODEL", "ANTHROPIC_DEFAULT_SONNET_MODEL",
			"ANTHROPIC_DEFAULT_OPUS_MODEL", "ANTHROPIC_SMALL_FAST_MODEL", "CLAUDE_CODE_SUBAGENT_MODEL"} {
			settings.Environment = append(settings.Environment, each+"="+model)
		}
		return claudecode.Prepare(claudecode.Settings{
			Adapter: adapter("claude-agent-acp"), Claude: os.Getenv("STAND_CLAUDE"), Environment: settings.Environment, Directory: settings.Directory,
			ConfigDir: at("claude"), Temporary: at("tmp"), Socket: settings.Socket, RoleText: at("role.md"), Model: model,
		})
	case "codex":
		settings.Environment = append(settings.Environment, "STAND_MODEL_KEY=stand")
		return codex.Prepare(codex.Settings{
			Adapter: adapter("codex-acp"), Codex: os.Getenv("STAND_CODEX"), Environment: settings.Environment, Directory: settings.Directory,
			Home: at("codex"), Socket: settings.Socket, RoleText: at("role.md"), Model: model,
		})
	default:
		return nil, fmt.Errorf("STAND_PROGRAM is %q, and not omp, claude or codex", name)
	}
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "zzrun:", err)
		os.Exit(1)
	}
}
