package bashintercept

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/agentsession/hooks"
)

func TestRegisteredHook(t *testing.T) {
	specs, err := hooks.ParseHooks(hooks.Source{Kind: hooks.SourceDeployment}, json.RawMessage(`{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"legion","name":"bash-interceptor"}]}]}`))
	if err != nil || len(specs) != 1 {
		t.Fatalf("parse Bash hook: %v; specs: %v", err, specs)
	}
	run := func(ev hooks.Event, tool string, available []string) hooks.Output {
		spec := specs[0]
		spec.Event = ev
		input := hooks.Input(ev, hooks.InputCtx{
			Tools: available,
			Call:  &hooks.Call{Name: tool, Args: json.RawMessage(`{"command":"cat notes.txt"}`)},
		})
		return hooks.Run(t.Context(), spec, input, hooks.Env{}, "", nil)
	}
	t.Cleanup(func() { Configure(nil) })
	Configure(nil)
	blocked := run(hooks.PreToolUse, "bash", []string{"bash", "read"})
	want := "Blocked: Use the `read` tool instead of cat/head/tail. It provides better context and handles binary files.\n\nOriginal command: cat notes.txt"
	if blocked.Exit != 2 || string(blocked.Stderr) != want {
		t.Fatalf("default hook exit %d, stderr %q, want 2 and %q", blocked.Exit, blocked.Stderr, want)
	}
	for _, out := range []hooks.Output{
		run(hooks.PreToolUse, "bash", []string{"bash"}),
		run(hooks.PreToolUse, "read", []string{"bash", "read"}),
		run(hooks.PostToolUse, "bash", []string{"bash", "read"}),
	} {
		if out.Exit != 0 || len(out.Stderr) != 0 {
			t.Errorf("irrelevant input returned exit %d, stderr %q; want an allow", out.Exit, out.Stderr)
		}
	}
	Configure([]Rule{{Pattern: "^cat ", Tool: "read", Message: "Custom read rule."}})
	custom := run(hooks.PreToolUse, "bash", []string{"bash", "read"})
	if custom.Exit != 2 || string(custom.Stderr) != "Blocked: Custom read rule.\n\nOriginal command: cat notes.txt" {
		t.Errorf("configured hook exit %d, stderr %q, want the configured refusal", custom.Exit, custom.Stderr)
	}
	Configure([]Rule{})
	allowed := run(hooks.PreToolUse, "bash", []string{"bash", "read"})
	if allowed.Exit != 0 || len(allowed.Stderr) != 0 {
		t.Errorf("hook with no rules returned exit %d, stderr %q; want an allow", allowed.Exit, allowed.Stderr)
	}
}
