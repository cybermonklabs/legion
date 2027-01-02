package e2e

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

func TestBashInterceptorInSession(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		r := newRigWithScenario(t, m, "interceptor.yaml")
		const notes = "notes should not reach Bash"
		r.file("work/notes.txt", notes+"\n")
		r.file("work/f", "a\n")
		r.harnessConfig = r.file("interceptor-config.yaml", `harness:
  extensions:
    hooks:
      PreToolUse:
        - matcher: Bash
          hooks:
            - type: legion
              name: bash-interceptor
`)
		r.startAll()
		client := r.dial()
		sid := r.session(client)
		if end := client.prompt(sid, "e2e-bash-interceptor", "").wait(t, time.Minute); end.Code != string(event.CodeDone) {
			t.Fatalf("turn ended %s, want done", end.Code)
		}

		evs := r.events(sid)
		started := make(map[string]bool)
		for _, ev := range ofKind(evs, event.KindToolStarted) {
			started[decode[event.ToolStarted](t, ev).CallID] = true
		}
		decisions := make(map[string][]event.HookRan)
		for _, ev := range ofKind(evs, event.KindHookRan) {
			h := decode[event.HookRan](t, ev)
			decisions[h.CallID] = append(decisions[h.CallID], h)
		}
		want := map[string]string{
			"cat notes.txt":     "Use the `read` tool instead of cat/head/tail.",
			"ps | grep x":       "",
			"printf x | cat -":  "",
			"sed -i 's/a/b/' f": "Use the `edit` tool instead of sed -i.",
		}
		requests := r.model.forRule(t, "bash-interceptor")
		if len(requests) != len(want)+1 {
			t.Fatalf("model got %d requests, want %d tool calls and a final reply", len(requests), len(want))
		}
		for _, req := range requests {
			if strings.Contains(string(req.Request), notes) {
				t.Error("the model received the contents of the refused read")
				break
			}
		}
		modelResults := requests[len(requests)-1].toolResults()
		for _, ev := range ofKind(evs, event.KindToolPlanned) {
			call := decode[event.ToolPlanned](t, ev)
			var args struct{ Command string }
			if err := json.Unmarshal(call.Args, &args); err != nil {
				t.Fatal(err)
			}
			message, ok := want[args.Command]
			if !ok || call.Name != "bash" {
				t.Fatalf("unexpected planned call %s %s", call.Name, call.Args)
			}
			delete(want, args.Command)
			_, result, ok := resultOf(t, evs, call.CallID)
			if !ok {
				t.Fatalf("%q has no recorded result", args.Command)
			}
			hooks := decisions[call.CallID]
			if len(hooks) != 1 || hooks[0].Event != "PreToolUse" {
				t.Fatalf("%q: started=%t, result=%s, hooks=%v; want one before-tool hook decision", args.Command, started[call.CallID], result.Status, hooks)
			}
			h := hooks[0]
			if h.Source.Kind != "deployment" || h.Matcher != "Bash" {
				t.Errorf("%q: got hook source %q matcher %q, want deployment Bash hook", args.Command, h.Source.Kind, h.Matcher)
			}
			if message == "" {
				if h.Verdict != "allow" || !started[call.CallID] || result.ExitCode == nil || len(result.Result.Content) == 0 {
					t.Errorf("%q: pipeline did not run (hook=%s started=%t status=%s)", args.Command, h.Verdict, started[call.CallID], result.Status)
				} else {
					checkInterceptorPipeline(t, args.Command, *result.ExitCode, result.Result.Content[0].Text)
				}
				continue
			}
			text := resultText(result)
			refusal := fmt.Sprintf("PreToolUse hook %s (deployment): Blocked: %s", h.HookID, message)
			if hooks[0].Verdict != "deny" || started[call.CallID] || result.Status != event.StatusError || !result.Result.IsError ||
				!strings.Contains(text, refusal) || !strings.Contains(text, "Original command: "+args.Command) {
				t.Errorf("%q: hook %s, started %t, result %s %q; want refusal %q before execution", args.Command, hooks[0].Verdict, started[call.CallID], result.Status, text, message)
			}
			seen := false
			for _, res := range modelResults {
				seen = seen || (res.call == call.CallID && res.isError && strings.Contains(res.text, refusal))
			}
			if !seen {
				t.Errorf("the model did not receive the refusal for %q", args.Command)
			}
		}
		if data, err := os.ReadFile(filepath.Join(r.workDir, "f")); err != nil || string(data) != "a\n" {
			t.Errorf("sed target holds %q (%v), want the original file", data, err)
		}
		if len(want) != 0 {
			t.Fatalf("model did not call Bash for %v", want)
		}
	})
}

func checkInterceptorPipeline(t *testing.T, command string, exit int, output string) {
	t.Helper()
	switch {
	case command == "printf x | cat -":
		if exit != 0 || output != "x" {
			t.Errorf("%q: exit=%d output=%q, want exit 0 and x", command, exit, output)
		}
	case strings.Contains(output, "ps: command not found"):
		t.Errorf("%q: ps is missing from the harness tool PATH; install procps on the test runner", command)
	case exit == 1 && output == "":
		// grep found no matching process; stderr would share this output if ps had failed.
	case exit == 0 && output != "":
		for line := range strings.SplitSeq(strings.TrimSuffix(output, "\n"), "\n") {
			if !strings.Contains(line, "x") {
				t.Errorf("%q: grep emitted a nonmatching line %q", command, line)
			}
		}
	default:
		t.Errorf("%q: exit=%d output=%q, want grep matches or an empty exit 1", command, exit, output)
	}
}
