package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/agentsession/hooks"
	"github.com/sjawhar/legion/daemon/internal/agentsession/tools"
)

func init() {
	registerHarnessCommand(newHarnessHooksCommand)
}

// newHarnessHooksCommand is `legion harness hooks`: the hooks of a harness configuration, run by
// an operator outside any session.
func newHarnessHooksCommand(stdout, stderr io.Writer) *cobra.Command {
	return group(&cobra.Command{Use: "hooks", Short: "run the Claude Code-format hooks of a harness configuration by hand"},
		newHarnessHooksRunCommand(stdout, stderr))
}

type harnessHooksFlags struct {
	sources                                harnessBundleSources
	event, tool, input, source, cwd, agent string
}

// newHarnessHooksRunCommand is `legion harness hooks run`: the hooks a session would run at one
// point, run once on this host as its executor or driver would run them.
func newHarnessHooksRunCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "run",
		Short: "run the hooks of a harness configuration that match one event, print each hook's decision and the combined one, and exit 0 (allowed or nothing to decide), 2 (denied) or 1 (an error)",
		Args:  noArguments,
	}
	var f harnessHooksFlags
	f.sources.register(cmd)
	cmd.Flags().StringVar(&f.event, "event", "", "the event: "+eventNames())
	cmd.Flags().StringVar(&f.tool, "tool", "", "the harness tool a PreToolUse or PostToolUse call is of (bash, read, write, edit, apply_patch, task, notes, history, or an MCP tool's mcp__<server>__<tool>)")
	cmd.Flags().StringVar(&f.input, "input", "{}", "the call's arguments, as the harness tool takes them (JSON)")
	cmd.Flags().StringVar(&f.source, "source", "startup", "how a SessionStart's window began: startup, resume or compact")
	cmd.Flags().StringVar(&f.cwd, "cwd", "", "the workspace the hooks run in and are told of; this directory when empty")
	cmd.Flags().StringVar(&f.agent, "agent", "", "the session's agent definition by name; a SubagentStart's matcher reads it")
	cmd.RunE = runs(func(ctx context.Context, _ []string) int {
		return runHarnessHooks(ctx, f, stdout, stderr)
	})
	return cmd
}

func eventNames() string {
	names := make([]string, len(hooks.Events))
	for i, ev := range hooks.Events {
		names[i] = string(ev)
	}
	return strings.Join(names, ", ")
}

// harnessHookLine is one hook's line of the command's output.
type harnessHookLine struct {
	HookID     string   `json:"hook_id"`
	Source     string   `json:"source"`
	Status     string   `json:"status"`
	Verdict    string   `json:"verdict"`
	Reason     string   `json:"reason"`
	Context    string   `json:"context"`
	Exit       int      `json:"exit"`
	DurationMS int64    `json:"duration_ms"`
	Ignored    []string `json:"ignored,omitempty"`
}

// harnessCombinedLine is the command's last line: what every hook that ran decided together.
type harnessCombinedLine struct {
	Combined bool     `json:"combined"`
	Hooks    int      `json:"hooks"`
	Status   string   `json:"status"`
	Verdict  string   `json:"verdict"`
	Reason   string   `json:"reason"`
	Context  string   `json:"context"`
	Ignored  []string `json:"ignored,omitempty"`
}

// sessionStartSources are the ways a window begins that a SessionStart hook is told of.
var sessionStartSources = []string{"startup", "resume", "compact"}

func runHarnessHooks(ctx context.Context, f harnessHooksFlags, stdout, stderr io.Writer) int {
	fail := func(format string, a ...any) int {
		fmt.Fprintf(stderr, "legion harness hooks run: "+format+"\n", a...)
		return 1
	}
	ev := hooks.Event(f.event)
	if !slices.Contains(hooks.Events, ev) {
		return fail("--event %q is none of %s", f.event, eventNames())
	}
	if (ev == hooks.PreToolUse || ev == hooks.PostToolUse) && f.tool == "" {
		return fail("--event %s needs --tool", ev)
	}
	if !slices.Contains(sessionStartSources, f.source) {
		return fail("--source %q is none of %s", f.source, strings.Join(sessionStartSources, ", "))
	}
	cwd := f.cwd
	if cwd == "" {
		var err error
		if cwd, err = os.Getwd(); err != nil {
			return fail("%v", err)
		}
	}
	cfg, err := f.sources.loadConfig(cwd)
	if err != nil {
		return fail("%v", err)
	}
	if err := configureHarnessInterceptor(cfg.Extensions.BashInterceptor); err != nil {
		return fail("%v", err)
	}
	ext, err := f.sources.resolve(cfg, cwd)
	if err != nil {
		return fail("%v", err)
	}
	registry, err := tools.NewRegistry()
	if err != nil {
		return fail("%v", err)
	}
	names := registry.Allowed(nil)
	slices.Sort(names)
	session := uuid.New()
	in := hooks.InputCtx{Session: session, Root: session, Agent: f.agent, Turn: 1, Tools: names, Cwd: cwd, Source: f.source}
	subject := ""
	switch ev {
	case hooks.PreToolUse, hooks.PostToolUse:
		if !json.Valid([]byte(f.input)) {
			return fail("--input is no JSON: %s", f.input)
		}
		in.Call = &hooks.Call{Name: f.tool, Args: json.RawMessage(f.input), ID: "cli"}
		subject = f.tool
	case hooks.SessionStart:
		subject = f.source
	case hooks.SubagentStart:
		subject = f.agent
	}
	input := hooks.Input(ev, in)
	var decisions []hooks.Decision
	for _, s := range hooks.Match(ext.Hooks, ev, subject) {
		env := hooks.Env{ProjectDir: cwd, PluginRoot: s.Source.Root, PluginData: s.Source.DataDir, Session: session, Root: session, HookID: s.ID}
		var out hooks.Output
		if s.ToolProcesses {
			out = hooks.Output{Exit: -1, StartFailed: true, Stderr: []byte("tool script inspection needs a bound executor")}
		} else {
			out = hooks.Run(ctx, s, input, env, cwd, nil)
		}
		d := hooks.Parse(ev, s, out)
		decisions = append(decisions, d)
		if err := printJSONLine(stdout, harnessHookLine{
			HookID: d.Hook, Source: d.Source, Status: d.Status, Verdict: d.Verdict, Reason: d.Reason, Context: d.Context,
			Exit: out.Exit, DurationMS: out.Duration.Milliseconds(), Ignored: d.Ignored,
		}); err != nil {
			return fail("%v", err)
		}
	}
	c := hooks.Combine(ev, decisions)
	if err := printJSONLine(stdout, harnessCombinedLine{
		Combined: true, Hooks: len(decisions), Status: c.Status, Verdict: c.Verdict, Reason: c.Reason, Context: c.Context, Ignored: c.Ignored,
	}); err != nil {
		return fail("%v", err)
	}
	if c.Verdict == hooks.VerdictDeny {
		return 2
	}
	return 0
}

func printJSONLine(w io.Writer, v any) error {
	line, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "%s\n", line)
	return err
}
