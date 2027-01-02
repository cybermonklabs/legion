package launcher

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/ohmypi"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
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

func (a *agentLive) codexRouteOrder(t *testing.T, generation uint64, keyCommand string, env ...string) (order shimwire.LauncherStart, seen string) {
	t.Helper()
	order, seen = a.routeOrder(t, generation, keyCommand, env...)
	order.Agent.Program = shimwire.AgentProgramCodex
	order.Agent.ModelGateway = &shimwire.LauncherModelGateway{
		URL: "https://models.example/v1", CommandFile: shimwire.EnvValue(order.Env, runtime.ClaudeModelKeyCommandFileVariable)}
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
		"beside the launcher":                         newAgentLive,
		"with the private directory behind a symlink": newAgentLiveBehindASymlink,
		"in namespaces of the role's":                 newNamespacedAgentLive,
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

// TestAnAgentProgramOnTheModelKeyRouteSendsTheTagsOfItsIssue starts the agent program as an actor's
// launcher does, with the model key command in a file of the start and the issue in LEGION_ISSUE,
// and reads the environment that Claude Code gets: ANTHROPIC_CUSTOM_HEADERS holds one x-litellm-tags
// line with legion-project and legion-issue of that issue. The start of issue A and the start of
// issue B each carry their own issue, so a launcher that drops the route's environment, or one fixed
// issue, fails.
func TestAnAgentProgramOnTheModelKeyRouteSendsTheTagsOfItsIssue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ issue, want string }{
		{"ABC-12", "ANTHROPIC_CUSTOM_HEADERS=x-litellm-tags: legion-project:ABC,legion-issue:ABC-12"},
		{"INFRA-9380", "ANTHROPIC_CUSTOM_HEADERS=x-litellm-tags: legion-project:INFRA,legion-issue:INFRA-9380"},
	} {
		t.Run(tc.issue, func(t *testing.T) {
			t.Parallel()
			const generation = 7
			a := newAgentLive(t)
			order, seen := a.routeOrder(t, generation, "printf '%s\\n' "+modelKeyFixture, "LEGION_ISSUE="+tc.issue)
			if result := a.conn.start(order); !result.OK {
				t.Fatalf("the start of %s with a key command: %s; the launcher's log:\n%s", tc.issue, result.Error, a.log.String())
			}
			a.conversation(t)
			env, err := os.ReadFile(filepath.Join(seen, "env"))
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, line := range strings.Split(string(env), "\n") {
				if strings.HasPrefix(line, "ANTHROPIC_CUSTOM_HEADERS=") {
					got = append(got, line)
				}
			}
			if len(got) != 1 || got[0] != tc.want {
				t.Errorf("the start of %s gave the program %q, want %q", tc.issue, got, tc.want)
			}
			a.conn.stop(generation)
		})
	}
}

func TestTheProgramOfAnArchitectGetsTheGoalContextAfterACompaction(t *testing.T) {
	t.Parallel()
	const generation = 7
	for program, given := range map[string]func(t *testing.T, a *agentLive, seen string, env []string) bool{
		shimwire.AgentProgramClaudeCode: func(t *testing.T, _ *agentLive, seen string, _ []string) bool {
			return strings.Contains(string(metaOfTheConversation(t, seen).Claude.Options.Settings), "dispatch goal")
		},
		shimwire.AgentProgramCodex: func(_ *testing.T, _ *agentLive, _ string, env []string) bool {
			return strings.Contains(shimwire.EnvValue(env, "CODEX_CONFIG"), "dispatch goal")
		},
		shimwire.AgentProgramOhMyPi: func(t *testing.T, a *agentLive, _ string, env []string) bool {
			extension, err := os.ReadFile(filepath.Join(generationDir(a.private, generation), ompExtensionFile))
			if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			return string(extension) == ohmypi.Extension && shimwire.EnvValue(env, "LEGION_AFTER_COMPACTION") == agentrun.GoalCommand
		},
	} {
		for role, want := range map[string]bool{"architect": true, "tester": false} {
			t.Run(program+" "+role, func(t *testing.T) {
				t.Parallel()
				a := newAgentLive(t)
				var store []string
				if program == shimwire.AgentProgramOhMyPi {
					store = []string{ompsessions.StorageVariable + "=" + ompsessions.SQLStorage, ompsessions.DSNFileVariable + "=/nowhere"}
				}
				order, seen := a.routeOrder(t, generation, "", store...)
				order.Agent.Program, order.Agent.Role = program, role
				if result := a.conn.start(order); !result.OK {
					t.Fatalf("the start: %s; the launcher's log:\n%s", result.Error, a.log.String())
				}
				var env []string
				waitFor(t, "the program writes its environment", func() bool {
					content, err := os.ReadFile(filepath.Join(seen, "messages"))
					if err != nil || len(content) == 0 {
						return false
					}
					content, err = os.ReadFile(filepath.Join(seen, "env"))
					env = strings.Split(string(content), "\n")
					return err == nil
				})
				if got := given(t, a, seen, env); got != want {
					t.Errorf("the %s on %s gets the goal context after a compaction: %t, want %t", role, program, got, want)
				}
				a.conn.stop(generation)
			})
		}
	}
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
	_, _, err := claudelaunch.PrepareModelRouteOfRole(t.Context(), []string{trace, "PATH=/usr/bin:/bin", runtime.ClaudeModelKeyCommandFileVariable + "=" + command}, t.TempDir(), nil,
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
	if got, want := metaOfTheConversation(t, seen).SystemPrompt.Append, order.Files[filepath.Base(order.Agent.RoleTextFile)]; !strings.HasPrefix(got, want) {
		t.Errorf("the program got the role's text %q, want %q at its start", got, want)
	}
	a.conn.stop(generation)
}

// TestAModelKeyCommandThatHangsEndsWithItsStart has a command that prints a key, ignores what asks it to end, and
// has a job in the background. Both hold a pipe open, so the pipe ends when neither is left.
func TestAModelKeyCommandThatHangsEndsWithItsStart(t *testing.T) {
	t.Parallel()
	const command = "trap '' HUP INT TERM\nexec 3>\"$SEEN/alive\"\necho " + modelKeyFixture + "\nsleep 3600 &\necho up >&3\nwait"
	for _, tc := range []struct {
		name string
		rig  func(*testing.T) *agentLive
		stop bool
	}{
		{"beside the launcher, until the check's limit", newAgentLive, false},
		{"beside the launcher, until a stop", newAgentLive, true},
		{"in namespaces of the role's, until the check's limit", newNamespacedAgentLive, false},
		{"in namespaces of the role's, until a stop", newNamespacedAgentLive, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a := tc.rig(t)
			order, seen := a.routeOrder(t, 7, command)
			alive := filepath.Join(seen, "alive")
			if err := syscall.Mkfifo(alive, 0o600); err != nil {
				t.Fatal(err)
			}
			up, ended := make(chan error, 1), make(chan error, 1)
			go func() {
				pipe, err := os.Open(alive)
				if err == nil {
					defer func() { _ = pipe.Close() }()
					_, err = io.ReadFull(pipe, make([]byte, len("up\n")))
				}
				up <- err
				if err == nil {
					_, err = io.Copy(io.Discard, pipe)
					ended <- err
				}
			}()

			a.conn.send(order)
			if err := testwait.Receive(t, "the command's word that it runs", up); err != nil {
				t.Fatal(err)
			}
			answers, since := 1, time.Now()
			if tc.stop {
				answers = 2
				a.conn.send(shimwire.LauncherStop{ID: "stop-7", Generation: 7, GraceMs: 1000})
			}
			var refusal shimwire.LauncherStartResult
			for range answers {
				switch answer := a.conn.reply().(type) {
				case shimwire.LauncherStartResult:
					refusal = answer
				case shimwire.LauncherStopResult:
					if !answer.OK {
						t.Errorf("the stop: %s", answer.Error)
					}
				}
			}
			if refusal.ID != order.ID || refusal.OK {
				t.Errorf("the start's answer is %+v, want a refusal", refusal)
			}
			if took := time.Since(since); tc.stop && took > 15*time.Second {
				t.Errorf("the stop took %s, as if it waited for the check's limit", took)
			}
			if !tc.stop && !strings.Contains(refusal.Error, "model_key_command did not finish") {
				t.Errorf("the refusal says %q, want that the command did not finish", refusal.Error)
			}
			if err := testwait.ReceiveWithin(t, 10*time.Second, "the end of the command and of its job", "the start was refused, so neither may still run", ended); err != nil {
				t.Error(err)
			}
			if strings.Contains(refusal.Error+a.log.String(), modelKeyFixture) {
				t.Error("the refusal or the launcher's log holds what the command printed")
			}
			if _, err := os.Stat(filepath.Join(seen, "env")); !os.IsNotExist(err) {
				t.Errorf("the program started without a model key (%v)", err)
			}

			a.start(t, "a", 8)
			a.conversation(t)
			a.conn.stop(8)
		})
	}
}
