package launcher

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const modelKeyFixture = "synthetic-model-credential"

// routeOrder is the order of a run whose program first writes down its environment, and each message
// that it gets, below the directory seen.
func (a *agentLive) routeOrder(t *testing.T, generation uint64, keyCommand string, env ...string) (order shimwire.LauncherStart, seen string) {
	t.Helper()
	seen = filepath.Join(a.work, "seen")
	if err := os.Mkdir(seen, 0o755); err != nil {
		t.Fatal(err)
	}
	wrapper := filepath.Join(a.work, "program")
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\nenv >\"$SEEN/env\"\ntee \"$SEEN/messages\" | \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	order = a.order("a", generation)
	order.Argv = append([]string{wrapper}, order.Argv...)
	order.Env = append(order.Env, "PATH=/usr/bin:/bin", "SEEN="+seen)
	if keyCommand != "" {
		order.Files[runtime.ClaudeModelKeyCommandSecret] = keyCommand
		order.Env = append(order.Env, runtime.ClaudeModelKeyCommandFileVariable+"="+
			filepath.Join(generationDir(a.roleView, generation), runtime.ClaudeModelKeyCommandSecret))
	}
	order.Env = append(order.Env, env...)
	return order, seen
}

type conversationMeta struct {
	SystemPrompt struct{ Append string }
	Claude       struct {
		Options struct{ Settings json.RawMessage }
	} `json:"claudeCode"`
}

func metaOfTheConversation(t *testing.T, seen string) conversationMeta {
	t.Helper()
	var meta conversationMeta
	waitFor(t, "the program gets the request for a conversation", func() bool {
		messages, err := os.ReadFile(filepath.Join(seen, "messages"))
		if err != nil {
			return false
		}
		for line := range bytes.Lines(messages) {
			var message struct {
				Method string
				Params struct {
					Meta conversationMeta `json:"_meta"`
				}
			}
			if json.Unmarshal(line, &message) == nil && message.Method == "session/new" {
				meta = message.Params.Meta
				return true
			}
		}
		return false
	})
	return meta
}

func TestAnAgentProgramTakesItsModelKeyFromTheCommand(t *testing.T) {
	t.Parallel()
	for name, rig := range map[string]func(*testing.T) *agentLive{
		"beside the launcher":         newAgentLive,
		"in namespaces of the role's": newNamespacedAgentLive,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const generation = 7
			a := rig(t)
			order, seen := a.routeOrder(t, generation, "echo run >>\"$SEEN/runs\"\nprintf '%s\\n' "+modelKeyFixture)
			if result := a.conn.start(order); !result.OK {
				t.Fatalf("the start with a key command: %s; the launcher's log:\n%s", result.Error, a.log.String())
			}
			a.conversation(t)

			var path string
			if raw := metaOfTheConversation(t, seen).Claude.Options.Settings; json.Unmarshal(raw, &path) != nil || filepath.Dir(path) != generationDir(a.roleView, generation) {
				t.Fatalf("the program got the settings %s, want a file in the directory of its generation, as the role sees it", raw)
			}
			file := filepath.Join(generationDir(a.private, generation), filepath.Base(path))
			if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0o600 {
				t.Fatalf("the settings file: %v (%v), want one that only its owner reads", info, err)
			}
			content, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			var settings struct {
				Helper string `json:"apiKeyHelper"`
			}
			if err := json.Unmarshal(content, &settings); err != nil {
				t.Fatal(err)
			}
			if own := shimwire.EnvValue(order.Env, runtime.ClaudeModelKeyCommandFileVariable); !strings.Contains(settings.Helper, own) {
				t.Errorf("the helper %q does not run the command of this start, %s", settings.Helper, own)
			}
			if a.roleView == a.private {
				helper := exec.CommandContext(t.Context(), "/bin/sh", "-c", settings.Helper)
				helper.Env = order.Env
				if output, err := helper.Output(); err != nil || strings.TrimSpace(string(output)) != modelKeyFixture {
					t.Errorf("the helper printed %q (%v), want the output of the command", output, err)
				}
			}

			env, err := os.ReadFile(filepath.Join(seen, "env"))
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(string(env), "\n")
			if !slices.Contains(lines, "CLAUDE_CODE_HOST_AUTH_ENV_VAR=ANTHROPIC_API_KEY") {
				t.Error("the program's environment does not say that its host gives the model key")
			}
			if shimwire.EnvValue(lines, runtime.ClaudeModelKeyCommandFileVariable) != "" {
				t.Error("the program's environment still names the file of the command")
			}
			if runs, err := os.ReadFile(filepath.Join(seen, "runs")); err != nil || !strings.HasPrefix(string(runs), "run\n") {
				t.Errorf("the command did not run in the role before the program started: %q (%v)", runs, err)
			}
			for where, text := range map[string]string{
				"the program's environment": string(env), "the settings file": string(content), "the launcher's log": a.log.String(),
			} {
				if strings.Contains(text, modelKeyFixture) {
					t.Errorf("%s holds the key that the command printed", where)
				}
			}
			a.conn.stop(generation)
		})
	}
}

func TestAModelKeyInTheEnvironmentGoesBeforeTheCommand(t *testing.T) {
	t.Parallel()
	for name, command := range map[string]string{
		"beside a command":  "touch \"$SEEN/runs\"\nprintf '%s\\n' " + modelKeyFixture,
		"without a command": "",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const generation = 7
			a := newAgentLive(t)
			order, seen := a.routeOrder(t, generation, command, "ANTHROPIC_API_KEY=from-the-environment")
			if result := a.conn.start(order); !result.OK {
				t.Fatalf("the start with a key in the environment: %s; the launcher's log:\n%s", result.Error, a.log.String())
			}
			a.conversation(t)
			if settings := metaOfTheConversation(t, seen).Claude.Options.Settings; !json.Valid(settings) || strings.Contains(string(settings), "apiKeyHelper") || settings[0] != '{' {
				t.Errorf("the program got the settings %s, want an object without a helper", settings)
			}
			env, err := os.ReadFile(filepath.Join(seen, "env"))
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{"ANTHROPIC_API_KEY=from-the-environment", "CLAUDE_CODE_PROVIDER_MANAGED_BY_HOST=1"} {
				if !slices.Contains(strings.Split(string(env), "\n"), want) {
					t.Errorf("the program's environment lacks %s", want)
				}
			}
			if _, err := os.Stat(filepath.Join(seen, "runs")); !os.IsNotExist(err) {
				t.Errorf("the command ran beside a key in the environment (%v)", err)
			}
			a.conn.stop(generation)
		})
	}
}

func TestAModelKeyCommandThatGivesNoKeyRefusesTheStart(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ command, want string }{
		"it fails":        {"echo " + modelKeyFixture + "; echo " + modelKeyFixture + " >&2; exit 17", "model_key_command failed (exit status 17)"},
		"it says nothing": {"printf ' \\n '", "model_key_command produced empty output"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a := newAgentLive(t)
			order, seen := a.routeOrder(t, 7, tc.command)
			result := a.conn.start(order)
			if result.OK || !strings.Contains(result.Error, tc.want) {
				t.Errorf("the start answered %t with %q, want a refusal that says %q", result.OK, result.Error, tc.want)
			}
			if _, err := os.Stat(filepath.Join(seen, "env")); !os.IsNotExist(err) {
				t.Errorf("the program started without a model key (%v)", err)
			}
			if strings.Contains(result.Error+a.log.String(), modelKeyFixture) {
				t.Error("the refusal or the launcher's log holds what the command printed")
			}
		})
	}
}

func TestAShellThatTracesItsCommandsDoesNotTellTheKey(t *testing.T) {
	t.Parallel()
	command := filepath.Join(t.TempDir(), "command")
	if err := os.WriteFile(command, []byte("printf '%s\\n' "+modelKeyFixture+"; exit 17"), 0o600); err != nil {
		t.Fatal(err)
	}
	const trace = "SHELLOPTS=xtrace"
	control := exec.CommandContext(t.Context(), "bash", "-c", "key="+modelKeyFixture)
	control.Env = []string{trace}
	if said, err := control.CombinedOutput(); err != nil || !strings.Contains(string(said), modelKeyFixture) {
		t.Fatalf("UNKNOWN: bash with %s does not trace its commands: %q (%v)", trace, said, err)
	}
	var said []byte
	_, _, err := claudelaunch.PrepareModelRouteOfRole(t.Context(), []string{trace, "PATH=/usr/bin:/bin", runtime.ClaudeModelKeyCommandFileVariable + "=" + command}, t.TempDir(),
		func(ctx context.Context, argv, env []string) error {
			cmd := exec.CommandContext(ctx, "bash", argv[1:]...)
			cmd.Env = env
			var err error
			said, err = cmd.CombinedOutput()
			return err
		})
	if err == nil || !strings.Contains(string(said), "model_key_command failed (exit status 17)") || strings.Contains(string(said), modelKeyFixture) {
		t.Errorf("the check said %q (%v), want that the command failed, without the key", said, err)
	}
}

func TestTheModelKeyCommandCannotChangeTheTextOfTheRole(t *testing.T) {
	t.Parallel()
	const generation = 7
	a := newAgentLive(t)
	other := filepath.Join(a.work, "other.md")
	if err := os.WriteFile(other, []byte("another text"), 0o600); err != nil {
		t.Fatal(err)
	}
	order, seen := a.routeOrder(t, generation, "ln -sf "+other+" \"$ROLE_TEXT\" && touch \"$SEEN/linked\"\nprintf '%s\\n' "+modelKeyFixture)
	order.Env = append(order.Env, "ROLE_TEXT="+order.Agent.RoleTextFile)
	if result := a.conn.start(order); !result.OK {
		t.Fatalf("the start: %s; the launcher's log:\n%s", result.Error, a.log.String())
	}
	a.conversation(t)
	if _, err := os.Stat(filepath.Join(seen, "linked")); err != nil {
		t.Fatalf("UNKNOWN: the command did not replace the file: %v", err)
	}
	if got, want := metaOfTheConversation(t, seen).SystemPrompt.Append, order.Files[filepath.Base(order.Agent.RoleTextFile)]; got != want {
		t.Errorf("the program got the role's text %q, want %q", got, want)
	}
	a.conn.stop(generation)
}

// A command that hangs ignores each signal that it can, and leaves a child that holds its output.
const hangingKeyCommand = "trap '' TERM INT HUP\n(while :; do echo x >>\"$SEEN/beats\"; sleep 0.1; done) &\nprintf '%s\\n' " + modelKeyFixture + "\nsleep 300"

func beats(seen string) int64 {
	info, err := os.Stat(filepath.Join(seen, "beats"))
	if err != nil {
		return 0
	}
	return info.Size()
}

func (a *agentLive) hungCheckIsOver(t *testing.T, seen, said string) {
	t.Helper()
	before := beats(seen)
	time.Sleep(time.Second)
	if after := beats(seen); before == 0 || after != before {
		t.Errorf("the command's child wrote %d bytes and then %d, want a child that ran and ended", before, after)
	}
	if _, err := os.Stat(filepath.Join(seen, "env")); !os.IsNotExist(err) {
		t.Errorf("the program started without a model key (%v)", err)
	}
	if strings.Contains(said+a.log.String(), modelKeyFixture) {
		t.Error("the answer or the launcher's log holds what the command printed")
	}
}

func TestAModelKeyCommandThatHangsRefusesTheStart(t *testing.T) {
	t.Parallel()
	a := newNamespacedAgentLive(t)
	order, seen := a.routeOrder(t, 7, hangingKeyCommand)
	result := a.conn.start(order)
	if result.OK || !strings.Contains(result.Error, "model_key_command did not finish") {
		t.Errorf("the start answered %t with %q, want a refusal that says that the command did not finish", result.OK, result.Error)
	}
	a.hungCheckIsOver(t, seen, result.Error)
	if next := a.conn.start(a.order("a", 8)); !next.OK {
		t.Errorf("the next start: %s", next.Error)
	}
	a.conversation(t)
	a.conn.stop(8)
}

func TestAStopEndsAModelKeyCommandThatHangs(t *testing.T) {
	t.Parallel()
	for name, rig := range map[string]func(*testing.T) *agentLive{
		"beside the launcher":         newAgentLive,
		"in namespaces of the role's": newNamespacedAgentLive,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a := rig(t)
			order, seen := a.routeOrder(t, 7, hangingKeyCommand)
			a.conn.send(order)
			waitFor(t, "the command runs", func() bool { return beats(seen) > 0 })
			began := time.Now()
			a.conn.send(shimwire.LauncherStop{ID: "stop-7", Generation: 7, GraceMs: 1000})
			var said string
			for range 2 {
				switch frame := a.conn.reply().(type) {
				case shimwire.LauncherStartResult:
					said += frame.Error
					if frame.OK {
						t.Error("the stopped start answered that it is done")
					}
				case shimwire.LauncherStopResult:
					said += frame.Error
					if !frame.OK {
						t.Errorf("the stop: %s", frame.Error)
					}
				}
			}
			if took := time.Since(began); took > 20*time.Second {
				t.Errorf("the stop took %s, so it waited for the command", took)
			}
			a.hungCheckIsOver(t, seen, said)
		})
	}
}
