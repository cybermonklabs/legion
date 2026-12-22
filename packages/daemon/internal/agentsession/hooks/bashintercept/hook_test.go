package bashintercept

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentsession/hooks"
)

func TestRegisteredHook(t *testing.T) {
	specs, err := hooks.ParseHooks(hooks.Source{Kind: hooks.SourceDeployment}, json.RawMessage(`{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"legion","name":"bash-interceptor"}]}]}`))
	if err != nil || len(specs) != 1 {
		t.Fatalf("parse Bash hook: %v; specs: %v", err, specs)
	}
	run := func(ev hooks.Event, tool string, available []string) hooks.Output {
		return runCommand(t, specs[0], ev, tool, "cat notes.txt", available)
	}
	t.Cleanup(func() { Configure(nil) })
	Configure(nil)
	for _, command := range []string{
		"cat notes.txt",
		"cat > out <<'EOF'\n" + strings.Repeat("a", 6000) + "\nEOF",
		"cat > out <<'EOF'\n" + strings.Repeat("<>&", 60_000) + "\nEOF",
	} {
		tools := []string{"bash", "read", "write"}
		block, want, _ := Check(command, tools, Default)
		if !block {
			t.Fatalf("fixture command was not blocked: %q", command)
		}
		out := runCommand(t, specs[0], hooks.PreToolUse, "bash", command, tools)
		decision := hooks.Parse(hooks.PreToolUse, specs[0], out)
		if out.Exit != 2 || decision.Verdict != hooks.VerdictDeny || decision.Reason != want {
			t.Errorf("command of %d bytes: exit = %d, verdict = %s, reason length = %d, starts with %q; want exit 2, deny, and the full %d-byte message", len(command), out.Exit, decision.Verdict, len(decision.Reason), decision.Reason[:min(len(decision.Reason), 120)], len(want))
		}
	}
	post := specs[0]
	post.Event = hooks.PostToolUse
	postInput := []byte(`{"tool_name":"Bash","tool_input":{"command":"cat notes.txt"},"legion_tools":["read"]}`)
	for _, out := range []hooks.Output{
		run(hooks.PreToolUse, "bash", []string{"bash"}),
		run(hooks.PreToolUse, "read", []string{"bash", "read"}),
		hooks.Run(t.Context(), post, postInput, hooks.Env{}, "", nil),
	} {
		if out.Exit != 0 || len(out.Stderr) != 0 {
			t.Errorf("irrelevant input returned exit %d, stderr %q; want an allow", out.Exit, out.Stderr)
		}
	}
	if err := Configure([]Rule{{Pattern: "^cat ", Tool: "read", Message: "Custom read rule."}}); err != nil {
		t.Fatal(err)
	}
	for _, flags := range []string{"iu", "v"} {
		err := Configure([]Rule{{Pattern: ".", Flags: flags, Tool: "read"}})
		if err == nil || !strings.Contains(err.Error(), `rule 1 for "read"`) || !strings.Contains(err.Error(), flags) {
			t.Errorf("unsupported flags %q: want an error naming the rule, got %v", flags, err)
		}
	}
	badRules := []Rule{{Pattern: "^cat ", Tool: "read", Message: "Do not install."}, {Pattern: "(", Tool: "bash"}}
	if err := Configure(badRules); err == nil || !strings.Contains(err.Error(), `rule 2 for "bash"`) {
		t.Errorf("second rule's compile error does not identify it: %v", err)
	}
	custom := run(hooks.PreToolUse, "bash", []string{"bash", "read"})
	if d := hooks.Parse(hooks.PreToolUse, specs[0], custom); custom.Exit != 2 || d.Verdict != hooks.VerdictDeny || d.Reason != "Blocked: Custom read rule.\n\nOriginal command: cat notes.txt" {
		t.Errorf("configured hook exit %d, verdict %s, reason %q, want the configured refusal", custom.Exit, d.Verdict, d.Reason)
	}
	Configure([]Rule{})
	allowed := run(hooks.PreToolUse, "bash", []string{"bash", "read"})
	if allowed.Exit != 0 || len(allowed.Stderr) != 0 {
		t.Errorf("hook with no rules returned exit %d, stderr %q; want an allow", allowed.Exit, allowed.Stderr)
	}
}

func TestBashRefusalsGiveSupportedAdvice(t *testing.T) {
	spec := hooks.Spec{Event: hooks.PreToolUse, Type: hooks.TypeLegion, GoName: "bash-interceptor"}
	for _, tc := range []struct{ command, advice string }{
		{"nohup server", "Run the command in the foreground within the `bash` tool's `timeout`."},
		{"sleep 1 &", "Run the command in the foreground within the `bash` tool's `timeout`."},
		{"npm run dev", "Use a finite check, or run the service in the foreground within the `bash` tool's `timeout`."},
		{"tsc --watch", "Run a single pass without watch mode, within the `bash` tool's `timeout`."},
	} {
		out := runCommand(t, spec, hooks.PreToolUse, "bash", tc.command, []string{"bash", "read"})
		decision := hooks.Parse(hooks.PreToolUse, spec, out)
		want := "Blocked: " + tc.advice + "\n\nOriginal command: " + tc.command
		if out.Exit != 2 || decision.Verdict != hooks.VerdictDeny || decision.Reason != want {
			t.Errorf("%q: exit=%d verdict=%s reason=%q, want denial %q", tc.command, out.Exit, decision.Verdict, decision.Reason, want)
		}
	}
}

func TestUnsafeRegexDialectIsRefused(t *testing.T) {
	t.Cleanup(func() { Configure(nil) })
	for _, rule := range []Rule{
		{Pattern: `^*cat `},
		{Pattern: `\b{2}cat`},
		{Pattern: `(?i)^CAT `},
		{Pattern: `(?s:a.b)`},
		{Pattern: `(?m:^b)`},
		{Pattern: `σ`, Flags: "i"},
		{Pattern: `\u03c3`, Flags: "i"},
		{Pattern: `(.)\1`, Flags: "i"},
		{Pattern: `(`},
		{Pattern: `cat`, Flags: "ii"},
		{Pattern: `cat`, Flags: "q"},
		{Pattern: `a)(b`, Flags: "y"},
		{Pattern: `^[\d-a-z]$`},
		{Pattern: `^(?<n>a)$`},
		{Pattern: `^\k<n>$`},
		{Pattern: `^(a)\1$`},
		{Pattern: `^a{0,9999999999}$`},
		{Pattern: `x|a{65536}`},
		{Pattern: `x|a{0,65536}`},
		{Pattern: `(?!(a|)+?z)`, Flags: "y"},
	} {
		rule.Tool = "read"
		if err := Configure([]Rule{rule}); err == nil || !strings.Contains(err.Error(), `rule 1 for "read"`) {
			t.Errorf("Configure(%q, %q) = %v, want a dialect error naming the rule", rule.Pattern, rule.Flags, err)
		}
	}
	long := Rule{Pattern: strings.Repeat("é", 32769), Tool: "read"}
	if err := Configure([]Rule{long}); err == nil || !strings.Contains(err.Error(), `rule 1 for "read": regex pattern exceeds 64 KiB`) {
		t.Fatalf("oversized rule: want a rule-specific size error, got %v", err)
	}
	deep := Rule{Pattern: strings.Repeat("(", 1001) + "a" + strings.Repeat(")", 1001), Tool: "read"}
	if err := Configure([]Rule{deep}); err == nil || !strings.Contains(err.Error(), `rule 1 for "read": regex group nesting exceeds 1000`) {
		t.Fatalf("deep rule: want a rule-specific depth error, got %v", err)
	}
}

func TestRuleTimeoutRefuses(t *testing.T) {
	t.Cleanup(func() { Configure(nil) })
	if err := Configure([]Rule{{Pattern: "^(a+)+$", Tool: "read"}}); err != nil {
		t.Fatal(err)
	}
	spec := hooks.Spec{Event: hooks.PreToolUse, GoName: "bash-interceptor", Type: hooks.TypeLegion, Timeout: 3 * time.Second}
	out := runCommand(t, spec, hooks.PreToolUse, "bash", strings.Repeat("a", 65)+"!", []string{"read"})
	d := hooks.Parse(hooks.PreToolUse, spec, out)
	if d.Verdict != hooks.VerdictDeny || !strings.Contains(d.Reason, `bash-interceptor rule for "read" timed out`) {
		t.Fatalf("matcher timeout returned verdict %s, reason %q; want a refusal naming the timeout", d.Verdict, d.Reason)
	}
}

func runCommand(t *testing.T, spec hooks.Spec, ev hooks.Event, tool, command string, available []string) hooks.Output {
	t.Helper()
	spec.Event = ev
	args, err := json.Marshal(map[string]string{"command": command})
	if err != nil {
		t.Fatal(err)
	}
	input := hooks.Input(ev, hooks.InputCtx{
		Tools: available,
		Call:  &hooks.Call{Name: tool, Args: args},
	})
	return hooks.Run(t.Context(), spec, input, hooks.Env{}, "", nil)
}
