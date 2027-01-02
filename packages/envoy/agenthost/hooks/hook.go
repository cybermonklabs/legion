// Package hooks holds the agent-host hook commands: the duties that Claude Code and Codex start
// before any plugin server runs, each as `agent-host hook <name> --host <claude|codex>`. A hook
// reads its host's JSON on stdin, writes its host's answer on stdout, and needs no running server.
// It links no nats.go and no command package.
package hooks

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sort"
	"strconv"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/agenthost/hooks/kit"
	"github.com/spf13/cobra"
)

// Host is the coding host that starts a hook.
type Host string

const (
	// Claude is Claude Code.
	Claude Host = "claude"
	// Codex is the Codex CLI.
	Codex Host = "codex"
)

// Process is what one hook run reads and writes. A hook run fills the zero fields from the running process.
// ProcRoot is where the process table is read: /proc unless a test moves it, and a directory that
// does not exist acts as a host with no /proc.
type Process struct {
	Stdin    io.Reader
	Stdout   io.Writer
	Stderr   io.Writer
	Lookup   func(string) (string, bool)
	Environ  func() []string
	Getwd    func() (string, error)
	Now      func() time.Time
	Getppid  func() int
	Self     []string
	ProcRoot string
}

func (p *Process) fill() {
	if p.Stdin == nil {
		p.Stdin = os.Stdin
	}
	if p.Stdout == nil {
		p.Stdout = kit.UTF8Writer(os.Stdout)
	}
	if p.Stderr == nil {
		p.Stderr = kit.UTF8Writer(os.Stderr)
	}
	if p.Lookup == nil {
		p.Lookup = os.LookupEnv
	}
	if p.Environ == nil {
		p.Environ = os.Environ
	}
	if p.Getwd == nil {
		p.Getwd = os.Getwd
	}
	if p.Now == nil {
		p.Now = time.Now
	}
	if len(p.Self) == 0 {
		if self, err := os.Executable(); err == nil {
			p.Self = []string{self}
		}
	}
	if p.Getppid == nil {
		p.Getppid = os.Getppid
	}
	if p.ProcRoot == "" {
		p.ProcRoot = "/proc"
	}
}

// Env is the value of the variable name, or "" when it is unset.
func (p *Process) Env(name string) string {
	value, _ := p.Lookup(name)
	return value
}

// Invocation is one hook run: the host that started it and the process it reads and writes.
type Invocation struct {
	*Process
	Host    Host
	Args    []string
	Started time.Time
	Held    kit.Held
	stdin   []byte
	failed  error
}

// SinceStart is the time since this process started, as performance.now() counts it in Bun.
func (r *Invocation) SinceStart() time.Duration { return r.Now().Sub(processStart) }

// ProcessStarted is when this process started.
func ProcessStarted() time.Time { return processStart }

// Duty is one hook. Hosts lists the hosts whose hooks.json start it, and Run does its work and
// gives the exit code.
type Duty struct {
	Name   string
	Short  string
	Hosts  []Host
	Hidden bool
	Run    func(ctx context.Context, run *Invocation) int
}

var duties = map[string]Duty{}

func register(duty Duty) {
	if _, taken := duties[duty.Name]; taken {
		panic("hook: duty " + duty.Name + " registered twice")
	}
	duties[duty.Name] = duty
}

// Names lists the registered hooks in order.
func Names() []string {
	names := make([]string, 0, len(duties))
	for name := range duties {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// ExitError carries a hook's exit code out of cobra.
type ExitError struct{ Code int }

func (e *ExitError) Error() string { return fmt.Sprintf("hook exited %d", e.Code) }

// Command is the `hook` group with one leaf for each duty. A leaf's exit code other than 0 comes back
// as an *ExitError.
func Command(process *Process) *cobra.Command {
	if process == nil {
		process = &Process{}
	}
	group := &cobra.Command{
		Use:   "hook",
		Short: "Run one hook duty of Claude Code or Codex",
		Args:  cobra.NoArgs,
	}
	for _, name := range Names() {
		group.AddCommand(leaf(process, duties[name]))
	}
	return group
}

func leaf(process *Process, duty Duty) *cobra.Command {
	var host string
	command := &cobra.Command{
		Use:           duty.Name,
		Short:         duty.Short,
		Hidden:        duty.Hidden,
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			code, err := runDuty(cmd.Context(), process, duty, host, args)
			if err != nil {
				return err
			}
			if code != 0 {
				return &ExitError{Code: code}
			}
			return nil
		},
	}
	command.Flags().StringVar(&host, "host", string(Claude), "the host that starts the hook: claude or codex")
	return command
}

func runDuty(ctx context.Context, process *Process, duty Duty, host string, args []string) (int, error) {
	started := time.Now()
	catchBrokenPipe()
	closeInheritedOnExec()
	process.fill()
	chosen, err := hostOf(host, duty)
	if err != nil {
		return 0, err
	}
	code := duty.Run(ctx, &Invocation{Process: process, Host: chosen, Args: args, Started: started})
	logRun(process, chosen, duty.Name, started, code)
	return code, nil
}

var brokenPipe = make(chan os.Signal, 1)

func catchBrokenPipe() { signal.Notify(brokenPipe, syscall.SIGPIPE) }

func closeInheritedOnExec() {
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return
	}
	for _, entry := range entries {
		if fd, err := strconv.Atoi(entry.Name()); err == nil && fd > 2 {
			syscall.CloseOnExec(fd)
		}
	}
}

func hostOf(raw string, duty Duty) (Host, error) {
	host := Host(raw)
	if host != Claude && host != Codex {
		return "", fmt.Errorf("--host must be claude or codex, not %q", raw)
	}
	for _, allowed := range duty.Hosts {
		if allowed == host {
			return host, nil
		}
	}
	return "", fmt.Errorf("the %s hook does not run for --host %s", duty.Name, host)
}

// Execute runs the hook group as a program's whole command line and gives the exit code.
func Execute(ctx context.Context, process *Process, args []string) int {
	if process == nil {
		process = &Process{}
	}
	process.fill()
	root := &cobra.Command{Use: "agent-host", SilenceUsage: true, SilenceErrors: true}
	root.AddCommand(Command(process))
	root.SetArgs(args)
	root.SetOut(process.Stdout)
	root.SetErr(process.Stderr)
	err := root.ExecuteContext(ctx)
	var exit *ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &exit):
		return exit.Code
	default:
		fmt.Fprintf(process.Stderr, "agent-host: %v\n", err)
		return 2
	}
}
