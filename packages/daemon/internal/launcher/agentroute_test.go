package launcher

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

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
	order.Files[runtime.ClaudeModelKeyCommandSecret] = keyCommand
	order.Env = append(order.Env, "PATH=/usr/bin:/bin", "SEEN="+seen, runtime.ClaudeModelKeyCommandFileVariable+"="+
		filepath.Join(generationDir(a.roleView, generation), runtime.ClaudeModelKeyCommandSecret))
	order.Env = append(order.Env, env...)
	return order, seen
}

func (a *agentLive) codexRouteOrder(t *testing.T, generation uint64, keyCommand string, env ...string) (order shimwire.LauncherStart, seen string) {
	t.Helper()
	order, seen = a.routeOrder(t, generation, keyCommand, env...)
	order.Agent.Program = shimwire.AgentProgramCodex
	order.Agent.ModelGateway = &shimwire.LauncherModelGateway{
		URL: "https://models.example/v1", CommandFile: shimwire.EnvValue(order.Env, runtime.ClaudeModelKeyCommandFileVariable)}
	return order, seen
}

func settingsOfTheConversation(t *testing.T, seen string) json.RawMessage {
	t.Helper()
	var settings json.RawMessage
	waitFor(t, "the program gets the request for a conversation", func() bool {
		messages, err := os.ReadFile(filepath.Join(seen, "messages"))
		if err != nil {
			return false
		}
		for line := range bytes.Lines(messages) {
			var message struct {
				Method string
				Params struct {
					Meta struct {
						Claude struct {
							Options struct{ Settings json.RawMessage }
						} `json:"claudeCode"`
					} `json:"_meta"`
				}
			}
			if json.Unmarshal(line, &message) == nil && message.Method == "session/new" {
				settings = message.Params.Meta.Claude.Options.Settings
				return true
			}
		}
		return false
	})
	return settings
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
			if raw := settingsOfTheConversation(t, seen); json.Unmarshal(raw, &path) != nil || filepath.Dir(path) != generationDir(a.roleView, generation) {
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

func TestCodexTakesItsModelKeyFromTheCommand(t *testing.T) {
	t.Parallel()
	for name, rig := range map[string]func(*testing.T) *agentLive{
		"beside the launcher":         newAgentLive,
		"in namespaces of the role's": newNamespacedAgentLive,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const generation = 7
			a := rig(t)
			order, seen := a.codexRouteOrder(t, generation, "echo run >>\"$SEEN/runs\"\nprintf '%s\\n' "+modelKeyFixture)
			if result := a.conn.start(order); !result.OK {
				t.Fatalf("the start with a key command: %s; the launcher's log:\n%s", result.Error, a.log.String())
			}
			a.conversation(t)
			env, err := os.ReadFile(filepath.Join(seen, "env"))
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(string(env), "\n")
			var config struct {
				Providers map[string]struct {
					Auth struct {
						Command string
						Args    []string
					}
				} `json:"model_providers"`
			}
			if err := json.Unmarshal([]byte(shimwire.EnvValue(lines, "CODEX_CONFIG")), &config); err != nil {
				t.Fatal(err)
			}
			auth := config.Providers["legion"].Auth
			if auth.Command != "/bin/sh" || !slices.Equal(auth.Args, []string{order.Agent.ModelGateway.CommandFile}) {
				t.Errorf("Codex gets its key with %s %q, want a shell that runs the private file of this start", auth.Command, auth.Args)
			}
			if shimwire.EnvValue(lines, runtime.ClaudeModelKeyCommandFileVariable) != "" {
				t.Error("the program's environment still names the file of the command")
			}
			if runs, err := os.ReadFile(filepath.Join(seen, "runs")); err != nil || !strings.HasPrefix(string(runs), "run\n") {
				t.Errorf("the command did not run in the role before the program started: %q (%v)", runs, err)
			}
			for where, text := range map[string]string{"the program's environment": string(env), "the launcher's log": a.log.String()} {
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
	const generation = 7
	a := newAgentLive(t)
	order, seen := a.routeOrder(t, generation, "touch \"$SEEN/runs\"\nprintf '%s\\n' "+modelKeyFixture, "ANTHROPIC_API_KEY=from-the-environment")
	if result := a.conn.start(order); !result.OK {
		t.Fatalf("the start with both keys: %s; the launcher's log:\n%s", result.Error, a.log.String())
	}
	a.conversation(t)
	if settings := settingsOfTheConversation(t, seen); !json.Valid(settings) || strings.Contains(string(settings), "apiKeyHelper") || settings[0] != '{' {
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
}

func TestAModelKeyCommandThatGivesNoKeyRefusesTheStart(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		order         func(*agentLive, *testing.T, uint64, string, ...string) (shimwire.LauncherStart, string)
		command, want string
	}{
		"it fails":                 {(*agentLive).routeOrder, "echo " + modelKeyFixture + "; echo " + modelKeyFixture + " >&2; exit 17", "model_key_command failed (exit status 17)"},
		"it says nothing":          {(*agentLive).routeOrder, "printf ' \\n '", "model_key_command produced empty output"},
		"it fails for Codex":       {(*agentLive).codexRouteOrder, "echo " + modelKeyFixture + "; echo " + modelKeyFixture + " >&2; exit 17", "model_key_command failed (exit status 17)"},
		"it says nothing to Codex": {(*agentLive).codexRouteOrder, "printf ' \\n '", "model_key_command produced empty output"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a := newAgentLive(t)
			order, seen := tc.order(a, t, 7, tc.command)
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
