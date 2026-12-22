//go:build devboxguards

package e2e

import (
	"bytes"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/hooks"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestDevboxGuards(t *testing.T) {
	guards := os.Getenv("LEGION_DEVBOX_GUARDS")
	if guards == "" {
		t.Fatal("LEGION_DEVBOX_GUARDS is unset; point it at the dev-box dotfiles' omp/extensions directory")
	}
	guards, err := filepath.Abs(guards)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"path-guard-core.ts", "running-script-guard.ts", "experiments/bash-gate-core.ts"} {
		path := filepath.Join(guards, name)
		if st, err := os.Stat(path); err != nil || !st.Mode().IsRegular() {
			t.Fatalf("LEGION_DEVBOX_GUARDS does not provide the guard file %s (stat: %v)", path, err)
		}
	}
	if _, err := exec.LookPath("bun"); err != nil {
		t.Fatalf("dev-box guards need Bun on PATH: %v", err)
	}

	forEachMode(t, func(t *testing.T, m mode) {
		t.Run("path_guard", func(t *testing.T) {
			outside := t.TempDir()
			written, patched := filepath.Join(outside, "x"), filepath.Join(outside, "y")
			r, c, sid := bootDevboxGuards(t, m, guards, nil, nil,
				guardCall("write", "path", written, "content", "outside"),
				guardCall("apply_patch", "input", "*** Begin Patch\n*** Add File: "+patched+"\n+outside\n*** End Patch"),
				guardCall("write", "path", "inside", "content", "inside"))
			runGuardPrompt(t, c, sid)
			if _, err := os.Stat(written); !os.IsNotExist(err) {
				t.Fatalf("outside file exists or stat failed: %s: %v", written, err)
			}
			checkGuardCalls(t, r, sid, "SCHED_ALLOW_WRITE", "SCHED_ALLOW_WRITE", "")
			if _, err := os.Stat(patched); !os.IsNotExist(err) {
				t.Fatalf("outside file exists or stat failed: %s: %v", patched, err)
			}
			checkGuardFile(t, filepath.Join(r.workDir, "inside"), "inside")
		})

		t.Run("session_env", func(t *testing.T) {
			for _, placement := range []string{"executor", "driver"} {
				t.Run(placement, func(t *testing.T) {
					outside := t.TempDir()
					r := newGuardScenarioRig(t, m,
						guardCall("bash", "command", `echo outside > "$OUT/f"`),
						guardCall("bash", "command", `echo inside > "$IN/f"`))
					adapter, err := filepath.Abs("testdata/devbox-guards/bin/omp-guard.ts")
					if err != nil {
						t.Fatal(err)
					}
					cmd := hookCommand{Type: "command", Command: "bun", Placement: placement, Args: []string{
						adapter, "--guards", guards, "path-guard", "--allow-write", "${CLAUDE_PROJECT_DIR}",
					}}
					r.hookConfig(hookGroups{"PreToolUse": {{"Bash", []hookCommand{cmd}}}}, "")
					r.startAll()
					c := r.dial()
					sid, err := r.log.Create(r.ctx, event.Person("e2e-owner@example.com"), sessionlog.SessionSpec{
						Agent: "worker", Workspace: &event.WorkspaceRef{ExecutorID: executorID, Dir: r.workDir},
						Env: map[string]string{"OUT": outside, "IN": r.workDir, "PATH": "/usr/bin:/bin"},
					})
					if err != nil {
						t.Fatal(err)
					}
					r.sessions = append(r.sessions, sid)
					runGuardPrompt(t, c, sid)
					file := filepath.Join(outside, "f")
					if _, err := os.Stat(file); !os.IsNotExist(err) {
						t.Fatalf("session variable allowed an outside write to %s: %v", file, err)
					}
					checkGuardCalls(t, r, sid, "SCHED_ALLOW_WRITE", "")
					checkGuardFile(t, filepath.Join(r.workDir, "f"), "inside\n")
				})
			}
		})

		t.Run("bash_gate", func(t *testing.T) {
			// Resolve with the caller's Bun cache before the rig gives hooks a clean HOME.
			cmd := exec.CommandContext(testwait.Context(t), "bun", "testdata/devbox-guards/bin/omp-guard.ts", "--guards", guards, "--resolve-omp")
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			source, err := cmd.Output()
			if err != nil {
				t.Fatalf("resolve the dev-box Oh My Pi pin: %v, stderr: %s", err, stderr.String())
			}
			options := []string{"--omp-source", strings.TrimSpace(string(source))}
			r, c, sid := bootDevboxGuards(t, m, guards, options, nil,
				guardCall("bash", "command", "cat notes.txt"),
				guardCall("bash", "command", "ls && echo x > f"),
				guardCall("bash", "command", "ls && cat notes.txt"),
				guardCall("bash", "command", "ps | head -n1"))
			r.file("work/notes.txt", "private fixture text")
			runGuardPrompt(t, c, sid)
			checkGuardCalls(t, r, sid, "has a dedicated tool, `read`", "has a dedicated tool, `write`", "has a dedicated tool, `read`", "")
			if _, err := os.Stat(filepath.Join(r.workDir, "f")); !os.IsNotExist(err) {
				t.Fatalf("denied redirection created f or stat failed: %v", err)
			}
			t.Run("without_read", func(t *testing.T) {
				r, c, sid := bootDevboxGuards(t, m, guards, options, []string{"bash"},
					guardCall("bash", "command", "cat notes.txt"))
				r.file("work/notes.txt", "read through Bash")
				runGuardPrompt(t, c, sid)
				checkGuardCalls(t, r, sid, "")
			})
		})

		t.Run("running_script_guard", func(t *testing.T) {
			const original = "#!/bin/bash\nprintf 'ready\\n' > ready\nread -r _ < go.fifo\n# original\n# patch me\n"
			r, c, sid := bootDevboxGuards(t, m, guards, nil, nil,
				guardCall("edit", "path", "victim.sh", "old_string", "# original", "new_string", "# edited"),
				guardCall("apply_patch", "input", "*** Begin Patch\n*** Update File: victim.sh\n@@\n-# patch me\n+# patched\n*** End Patch"))
			script := r.file("work/victim.sh", original)
			fifo := filepath.Join(r.workDir, "go.fifo")
			if err := syscall.Mkfifo(fifo, 0o600); err != nil {
				t.Fatal(err)
			}
			// Keep both ends open so setup and release cannot hang if bash exits early.
			gate, err := os.OpenFile(fifo, os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer gate.Close()
			victim := exec.CommandContext(r.ctx, "bash", "victim.sh")
			victim.Dir = r.workDir
			victim.Env = []string{"PATH=" + os.Getenv("PATH")}
			if err := victim.Start(); err != nil {
				t.Fatal(err)
			}
			exited := make(chan error, 1)
			go func() {
				exited <- victim.Wait()
				close(exited)
			}()
			t.Cleanup(func() {
				_ = victim.Process.Kill()
				<-exited
			})
			testwait.Eventually(t, "bash to open victim.sh before waiting on its FIFO", func() bool {
				select {
				case err := <-exited:
					t.Fatalf("victim shell exited without the FIFO release: %v", err)
				default:
				}
				data, _ := os.ReadFile(filepath.Join(r.workDir, "ready"))
				return string(data) == "ready\n"
			})
			runGuardPrompt(t, c, sid)
			running := fmt.Sprintf("is being run by pid %d (", victim.Process.Pid)
			checkGuardCalls(t, r, sid, running, running)
			checkGuardFile(t, script, original)
			if _, err := gate.WriteString("go\n"); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "victim shell to exit after its FIFO release", exited); err != nil {
				t.Fatal(err)
			}
			runGuardPrompt(t, c, sid)
			checkGuardCalls(t, r, sid, running, running, "", "")
			checkGuardFile(t, script, strings.NewReplacer("# original", "# edited", "# patch me", "# patched").Replace(original))
		})

		t.Run("running_script_tool_user", func(t *testing.T) {
			if os.Geteuid() != 0 {
				t.Fatal("the separate tool-user case needs a root test process")
			}
			toolUser, err := user.Lookup("nobody")
			if err != nil {
				t.Fatal(err)
			}
			const hold = "run victim through the tool"
			const original = "#!/bin/bash\nexec 3<go.fifo\nprintf '%s %s\\n' \"$(id -u)\" \"$$\" > ready\nread -r _ <&3\n# original\n"
			r := guardRig(t, m, map[string]any{
				"rules": []map[string]any{{"name": "hold-victim", "match": hold, "steps": guardSteps(
					guardCall("bash", "command", "exec bash victim.sh"))}},
				"default": guardSteps(guardCall("edit", "path", "victim.sh", "old_string", "# original", "new_string", "# edited")),
			})
			r.toolUser = toolUser.Username
			adapter, err := filepath.Abs("testdata/devbox-guards/bin/omp-guard.ts")
			if err != nil {
				t.Fatal(err)
			}
			// The victim only needs Bash to start; this case exercises the Edit guard.
			cmd := hookCommand{Type: "command", Command: "bun", ToolProcesses: true,
				Args: []string{adapter, "--guards", guards, "running-script-guard"}}
			r.hookConfig(hookGroups{"PreToolUse": {{"Edit", []hookCommand{cmd}}}}, "")
			for _, dir := range []string{filepath.Dir(r.dir), r.dir} {
				if err := os.Chmod(dir, 0o711); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Chmod(r.workDir, 0o777); err != nil {
				t.Fatal(err)
			}
			script := r.file("work/victim.sh", original)
			if err := os.Chmod(script, 0o666); err != nil {
				t.Fatal(err)
			}
			fifo := filepath.Join(r.workDir, "go.fifo")
			if err := syscall.Mkfifo(fifo, 0o644); err != nil {
				t.Fatal(err)
			}
			gate, err := os.OpenFile(fifo, os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			released := false
			defer func() {
				// Keep the writer open until Bash receives the release, even when an assertion fails.
				if !released {
					_, _ = gate.WriteString("go\n")
				}
				_ = gate.Close()
			}()
			r.startAll()
			c := r.dial()
			victim, sid := r.session(c), r.session(c)
			pending := c.prompt(victim, hold, "")
			var pid int
			testwait.Eventually(t, "the tool user's shell to hold victim.sh", func() bool {
				select {
				case <-pending.done:
					t.Fatal("the victim tool turn ended before opening its script")
				default:
				}
				data, _ := os.ReadFile(filepath.Join(r.workDir, "ready"))
				parts := strings.Fields(string(data))
				if len(parts) != 2 || !bytes.HasSuffix(data, []byte("\n")) {
					return false
				}
				if parts[0] != toolUser.Uid {
					t.Fatalf("victim UID is %s, want tool UID %s", parts[0], toolUser.Uid)
				}
				pid, err = strconv.Atoi(parts[1])
				if err != nil || pid <= 0 {
					t.Fatalf("invalid victim PID: %q", parts[1])
				}
				return true
			})
			runGuardPrompt(t, c, sid)
			running := fmt.Sprintf("is being run by pid %d (", pid)
			if os.Getenv("LEGION_TEST_SCRIPT_PROBE_FAILS") == "1" {
				checkGuardCalls(t, r, sid, "inspect tool scripts:")
				checkGuardFile(t, script, original)
				return
			}
			checkGuardCalls(t, r, sid, running)
			checkGuardFile(t, script, original)
			if _, err := gate.WriteString("go\n"); err != nil {
				t.Fatal(err)
			}
			released = true
			pending.wait(t, time.Minute)
			results := ofKind(r.events(victim), event.KindToolResult)
			if len(results) != 1 {
				t.Fatalf("victim tool returned %d results, want one", len(results))
			}
			if result := decode[event.ToolResult](t, results[0]); result.Status != event.StatusOK {
				t.Fatalf("victim tool did not exit cleanly: %s %q", result.Status, resultText(result))
			}
			runGuardPrompt(t, c, sid)
			checkGuardCalls(t, r, sid, running, "")
			checkGuardFile(t, script, strings.Replace(original, "# original", "# edited", 1))
		})

		t.Run("fails_closed", func(t *testing.T) {
			t.Run("missing_guards", func(t *testing.T) {
				r, c, sid := bootDevboxGuards(t, m, t.TempDir(), nil, nil,
					guardCall("bash", "command", "echo allowed"),
					guardCall("write", "path", "outside-never", "content", "not written"),
					guardCall("edit", "path", "notes.txt", "old_string", "old", "new_string", "new"),
					guardCall("apply_patch", "input", "*** Begin Patch\n*** Add File: patched\n+text\n*** End Patch"),
					guardCall("read", "path", "notes.txt"))
				r.file("work/notes.txt", "old")
				runGuardPrompt(t, c, sid)
				const want = "failed: it exited"
				checkGuardCalls(t, r, sid, want, want, want, want, want)
				failed := map[string]int{}
				for _, ev := range ofKind(r.events(sid), event.KindHookRan) {
					ran := decode[event.HookRan](t, ev)
					if ran.Status != hooks.StatusFailed {
						t.Errorf("hook %s (%s) on %s did not fail: %s", ran.HookID, ran.Matcher, ran.CallID, ran.Status)
					}
					failed[ran.Subject]++
				}
				if want := map[string]int{"bash": 2, "write": 2, "edit": 2, "apply_patch": 2, "read": 1}; !maps.Equal(failed, want) {
					t.Errorf("failed hooks per tool = %v, want %v", failed, want)
				}
			})
			t.Run("timeout", func(t *testing.T) {
				r, c, sid := bootDevboxGuards(t, m, guards, []string{"--sleep", "40"}, nil, guardCall("read", "path", "notes.txt"))
				r.file("work/notes.txt", "old")
				runGuardPrompt(t, c, sid)
				checkGuardCalls(t, r, sid, "timed out after 30s")
				evs := r.events(sid)
				elapsed := ofKind(evs, event.KindToolResult)[0].At.Sub(ofKind(evs, event.KindModelReply)[0].At)
				if elapsed < 30*time.Second || elapsed > 33*time.Second {
					t.Fatalf("timeout refusal committed %s after the tool call reply, want 30–33s", elapsed)
				}
				t.Logf("timeout refusal committed after %s", elapsed)
			})
			t.Run("malformed_output", func(t *testing.T) {
				r, c, sid := bootDevboxGuards(t, m, guards, []string{"--print", "{bad"}, nil, guardCall("read", "path", "notes.txt"))
				r.file("work/notes.txt", "old")
				runGuardPrompt(t, c, sid)
				checkGuardCalls(t, r, sid, "failed: its stdout starts with { and is no JSON object")
			})
		})
	})
}

type devboxCall struct {
	Name  string            `json:"name"`
	Input map[string]string `json:"input"`
}

func guardCall(name string, pairs ...string) devboxCall {
	input := make(map[string]string, len(pairs)/2)
	for i := 0; i < len(pairs); i += 2 {
		input[pairs[i]] = pairs[i+1]
	}
	return devboxCall{Name: name, Input: input}
}

type guardStep struct {
	Calls []devboxCall `json:"calls,omitempty"`
	Text  string       `json:"text,omitempty"`
}

func guardSteps(calls ...devboxCall) []guardStep {
	var steps []guardStep
	for _, call := range calls {
		steps = append(steps, guardStep{Calls: []devboxCall{call}})
	}
	return append(steps, guardStep{Text: "guard turn finished"})
}

func newGuardScenarioRig(t *testing.T, m mode, calls ...devboxCall) *rig {
	t.Helper()
	return guardRig(t, m, map[string][]guardStep{"default": guardSteps(calls...)})
}

func guardRig(t *testing.T, m mode, definition any) *rig {
	t.Helper()
	scenario := filepath.Join(t.TempDir(), "scenario.json")
	if err := os.WriteFile(scenario, []byte(hookJSON(t, definition)), 0o600); err != nil {
		t.Fatal(err)
	}
	dataDir, err := filepath.Abs("testdata")
	if err != nil {
		t.Fatal(err)
	}
	scenario, err = filepath.Rel(dataDir, scenario)
	if err != nil {
		t.Fatal(err)
	}
	return newRigWithScenario(t, m, scenario)
}

func bootDevboxGuards(t *testing.T, m mode, guards string, options, tools []string, calls ...devboxCall) (*rig, *client, uuid.UUID) {
	t.Helper()
	r := newGuardScenarioRig(t, m, calls...)
	configureDevboxGuards(t, r, guards, options, tools)
	r.startAll()
	c := r.dial()
	return r, c, r.session(c)
}

func configureDevboxGuards(t *testing.T, r *rig, guards string, options, tools []string) {
	t.Helper()
	bundle := t.TempDir()
	const fixture = "devbox-guards"
	for _, name := range []string{".claude-plugin/plugin.json", "bin/omp-guard.ts", "hooks/hooks.json"} {
		data, err := os.ReadFile(filepath.Join("testdata", fixture, name))
		if err != nil {
			t.Fatal(err)
		}
		if name == "hooks/hooks.json" {
			const token = `"@GUARDS@"`
			if !bytes.Contains(data, []byte(token)) {
				t.Fatal("dev-box hook template has no guard directory placeholder")
			}
			args := hookJSON(t, append([]string{guards}, options...))
			data = bytes.ReplaceAll(data, []byte(token), []byte(args[1:len(args)-1]))
		}
		dest := filepath.Join(bundle, name)
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dest, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r.driverArgs = []string{"--config", r.file("devbox.yaml", "harness:\n  extensions:\n    bundles: "+hookJSON(t, []string{bundle})+"\n")}
	if tools != nil {
		r.file("agents/worker.md", "---\nname: worker\ndescription: The end-to-end tests' agent.\nmodel: mock/mock-model\ntools: "+hookJSON(t, tools)+"\n---\nYou are the harness's end-to-end test agent. Do what the mock model's scenario says.\n")
	}
}

func runGuardPrompt(t *testing.T, c *client, sid uuid.UUID) {
	t.Helper()
	if end := c.prompt(sid, "run the guard fixture", "").wait(t, time.Minute); end.Code != string(event.CodeDone) {
		t.Fatalf("guard fixture turn ended %s, want done", end.Code)
	}
}

// Empty reasons require a real tool start; a refusal must come back in the very
// next model request without the executor starting that call.
func checkGuardCalls(t *testing.T, r *rig, sid uuid.UUID, reasons ...string) {
	t.Helper()
	evs := r.events(sid)
	planned := ofKind(evs, event.KindToolPlanned)
	replies := ofKind(evs, event.KindModelReply)
	// The separate-user case runs the FIFO victim on a different session and model rule.
	requests := r.model.forRule(t, "default")
	if len(planned) != len(reasons) || len(replies) != len(requests) {
		t.Fatalf("got %d planned calls, %d model replies and %d requests; want %d calls and one reply per request", len(planned), len(replies), len(requests), len(reasons))
	}
	started := map[string]bool{}
	for _, ev := range ofKind(evs, event.KindToolStarted) {
		started[decode[event.ToolStarted](t, ev).CallID] = true
	}
	for i, reason := range reasons {
		call := decode[event.ToolPlanned](t, planned[i])
		result, body, ok := resultOf(t, evs, call.CallID)
		if !ok {
			t.Fatalf("%s (%s) has no result", call.CallID, call.Name)
		}
		if reason == "" {
			if !started[call.CallID] || body.ExitCode == nil {
				t.Errorf("%s (%s) did not run: %s %q", call.CallID, call.Name, body.Status, resultText(body))
			}
			continue
		}
		if started[call.CallID] || body.Status != event.StatusError || !body.Result.IsError || !strings.Contains(resultText(body), reason) {
			t.Fatalf("%s (%s) was not denied before start with %q: %s %q", call.CallID, call.Name, reason, body.Status, resultText(body))
		}
		if strings.HasPrefix(reason, "failed:") && !strings.Contains(resultText(body), "PreToolUse hook ") {
			t.Errorf("%s failure does not name a PreToolUse hook: %q", call.CallID, resultText(body))
		}
		for j, reply := range replies {
			if reply.Seq <= result.Seq {
				continue
			}
			found := false
			for _, res := range requests[j].toolResults() {
				found = found || (res.call == call.CallID && res.isError && strings.Contains(res.text, reason))
			}
			if !found {
				t.Errorf("the next model request did not contain the refusal for %s", call.CallID)
			}
			break
		}
		if replies[len(replies)-1].Seq <= result.Seq {
			t.Errorf("no model request followed the refusal of %s", call.CallID)
		}
	}
}

func checkGuardFile(t *testing.T, path, want string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil || string(data) != want {
		t.Fatalf("%s = %q (%v), want %q", path, data, err, want)
	}
}
