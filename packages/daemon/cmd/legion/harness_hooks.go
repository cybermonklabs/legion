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
	"gopkg.in/yaml.v3"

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
	config, event, tool, input, source, cwd, agent string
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
	cmd.Flags().StringVar(&f.config, "config", "", "the harness configuration file whose harness.extensions.hooks run")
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

// harnessHooksConfig is the part of a harness configuration file the command reads.
type harnessHooksConfig struct {
	Harness struct {
		Extensions struct {
			Hooks map[string]any `yaml:"hooks"`
		} `yaml:"extensions"`
	} `yaml:"harness"`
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
	if f.config == "" {
		return fail("--config names no file")
	}
	specs, err := harnessConfigHooks(f.config)
	if err != nil {
		return fail("%v", err)
	}
	cwd := f.cwd
	if cwd == "" {
		if cwd, err = os.Getwd(); err != nil {
			return fail("%v", err)
		}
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
	for _, s := range hooks.Match(specs, ev, subject) {
		env := hooks.Env{ProjectDir: cwd, PluginRoot: s.Source.Root, PluginData: s.Source.DataDir, Session: session, Root: session, HookID: s.ID}
		out := hooks.Run(ctx, s, input, env, cwd, nil)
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

// harnessConfigHooks is the hook specs of the configuration file at path: its
// harness.extensions.hooks, the deployment's own.
func harnessConfigHooks(path string) ([]hooks.Spec, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var config harnessHooksConfig
	if err := yaml.Unmarshal(raw, &config); err != nil {
		return nil, fmt.Errorf("%s: %v", path, err)
	}
	object, err := json.Marshal(config.Harness.Extensions.Hooks)
	if err != nil {
		return nil, fmt.Errorf("%s: harness.extensions.hooks: %v", path, err)
	}
	specs, err := hooks.ParseHooks(hooks.Source{Kind: hooks.SourceDeployment, Name: hooks.SourceDeployment}, object)
	if err != nil {
		return nil, fmt.Errorf("%s: harness.extensions.hooks: %v", path, err)
	}
	return specs, nil
}

func printJSONLine(w io.Writer, v any) error {
	line, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "%s\n", line)
	return err
}
