package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// `legion harness hooks run` runs the configuration's hooks that match the event and the harness
// tool, each a real process that reads the call on stdin, prints one line per hook and the combined
// decision, and exits 2 when the call is refused. Each hook here reads its input with grep, so a
// hook that decided on another input would answer otherwise.
func TestHarnessHooksRunPrintsEachHooksDecisionAndExitsByTheCombinedOne(t *testing.T) {
	t.Parallel()
	deny := `{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":"/etc is guarded"}}`
	note := `{"hookSpecificOutput":{"hookEventName":"PreToolUse","additionalContext":"checked"}}`
	config := harnessHooksConfigFile(t, map[string]any{
		"PreToolUse": []any{
			map[string]any{"matcher": "Write|Edit", "hooks": []any{
				map[string]any{"type": "command", "command": `grep -q '"file_path":"/etc/' && printf '%s' '` + deny + `' || true`},
				map[string]any{"type": "command", "command": `grep -q '"tool_name":"Write"' && printf '%s' '` + note + `'`},
			}},
			map[string]any{"matcher": "Bash", "hooks": []any{map[string]any{"type": "command", "command": "echo broken >&2; exit 1"}}},
		},
	})
	hooksRun := func(t *testing.T, tool, input string) (int, []map[string]any) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), []string{"legion", "harness", "hooks", "run", "--config", config, "--event", "PreToolUse",
			"--tool", tool, "--input", input, "--cwd", t.TempDir()}, &stdout, &stderr)
		var lines []map[string]any
		for line := range strings.Lines(stdout.String()) {
			var v map[string]any
			if err := json.Unmarshal([]byte(line), &v); err != nil {
				t.Fatalf("a line that is no JSON object: %q (%v)\nstderr: %s", line, err, stderr.String())
			}
			lines = append(lines, v)
		}
		if len(lines) == 0 || lines[len(lines)-1]["combined"] != true {
			t.Fatalf("no combined line last:\n%s\nstderr: %s", stdout.String(), stderr.String())
		}
		return code, lines
	}

	code, lines := hooksRun(t, "write", `{"path":"/etc/x","content":"y"}`)
	if code != 2 || len(lines) != 3 || lines[0]["verdict"] != "deny" || lines[0]["reason"] != "/etc is guarded" || lines[1]["verdict"] != "allow" ||
		lines[2]["verdict"] != "deny" || lines[2]["reason"] != "PreToolUse hook "+lines[0]["hook_id"].(string)+" (deployment): /etc is guarded" {
		t.Fatalf("write /etc/x: exit %d, lines %v; want the first hook's deny, the second's allow, and a combined deny, exit 2", code, lines)
	}

	code, lines = hooksRun(t, "write", `{"path":"/tmp/x","content":"y"}`)
	if code != 0 || len(lines) != 3 || lines[2]["verdict"] != "allow" || lines[2]["context"] != "PreToolUse hook "+lines[1]["hook_id"].(string)+" (deployment): checked" {
		t.Fatalf("write /tmp/x: exit %d, lines %v; want a combined allow with the second hook's note, exit 0", code, lines)
	}

	if code, lines = hooksRun(t, "read", `{"path":"/etc/x"}`); code != 0 || len(lines) != 1 || lines[0]["hooks"] != float64(0) || lines[0]["verdict"] != "allow" {
		t.Fatalf("read: exit %d, lines %v; want no hook and an allow", code, lines)
	}

	code, lines = hooksRun(t, "bash", `{"command":"ls"}`)
	if code != 2 || len(lines) != 2 || lines[1]["status"] != "failed" ||
		lines[1]["reason"] != "PreToolUse hook "+lines[0]["hook_id"].(string)+" (deployment) failed: it exited 1: broken; the call was refused" {
		t.Fatalf("bash: exit %d, lines %v; want the failed hook to refuse the call, exit 2", code, lines)
	}
}

// A configuration with a hook part the harness does not carry out runs no hook and names the part,
// and so does a SessionStart source no window begins with.
func TestHarnessHooksRunRefusesAPartItCannotRunAndASourceItDoesNotKnow(t *testing.T) {
	t.Parallel()
	config := harnessHooksConfigFile(t, map[string]any{
		"PreToolUse": []any{map[string]any{"matcher": "Bash", "hooks": []any{
			map[string]any{"type": "command", "command": "true", "if": "Bash(git *)"},
		}}},
	})
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"legion", "harness", "hooks", "run", "--config", config, "--event", "PreToolUse", "--tool", "bash"}, &stdout, &stderr)
	if code != 1 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "PreToolUse[0].hooks[0]: if") {
		t.Fatalf("exit %d, stdout %q, stderr %q; want exit 1 naming the if field and no hook run", code, stdout.String(), stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	code = run(context.Background(), []string{"legion", "harness", "hooks", "run", "--config", config, "--event", "SessionStart", "--source", "clear"}, &stdout, &stderr)
	if code != 1 || stdout.Len() != 0 || !strings.Contains(stderr.String(), `--source "clear" is none of startup, resume, compact`) {
		t.Fatalf("--source clear: exit %d, stdout %q, stderr %q; want exit 1 naming the source", code, stdout.String(), stderr.String())
	}
}

// harnessHooksConfigFile writes a harness configuration whose harness.extensions.hooks is hooks,
// as JSON, which YAML reads as it is.
func harnessHooksConfigFile(t *testing.T, hooks map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"harness": map[string]any{"extensions": map[string]any{"hooks": hooks}}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "harness.yaml")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
