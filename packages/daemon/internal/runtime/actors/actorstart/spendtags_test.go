package actorstart_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/actorstart"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const otherIssue = "LEGION-31"

func issueSpecOf(t *testing.T, issue string, role claim.Role, backend runtime.Backend) runtime.SpawnSpec {
	t.Helper()
	token, err := claim.NewToken(testProject, issue, role)
	if err != nil {
		t.Fatal(err)
	}
	spec := promptedSpec(t, token, role)
	spec.Tree, spec.Issue, spec.Backend = issue, issue, backend
	spec.Repository, spec.DefaultBranch = testRepository, "main"
	return spec
}

func writeFile(t *testing.T, path, body string, mode os.FileMode) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func realTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// TestAnActorsCodexStartSendsTheTagsOfItsSpecsIssue runs the startup shell of a Codex role's start
// frame in an actor, with the frame's own environment and its paths moved into a temporary
// directory, up to a stand-in legion executable: Codex gets LEGION_CODEX_TAGS, which it sends as the
// x-litellm-tags header, with legion-project and legion-issue of the spec's issue. The start of
// issue A and the start of issue B each get their own issue, so a start that sends no header, or
// one fixed issue, fails.
func TestAnActorsCodexStartSendsTheTagsOfItsSpecsIssue(t *testing.T) {
	t.Parallel()
	for _, issue := range []string{testIssue, otherIssue} {
		t.Run(issue, func(t *testing.T) {
			t.Parallel()
			dir := realTempDir(t)
			plugin := filepath.Join(dir, "plugin")
			writeFile(t, filepath.Join(plugin, ".codex-plugin", "plugin.json"), "{}", 0o600)
			writeFile(t, filepath.Join(plugin, "hooks", "hooks.json"), "{}", 0o600)
			writeFile(t, filepath.Join(plugin, "dist", "envoy-channel.js"), "", 0o600)
			in := input(t, issueSpecOf(t, issue, claim.RoleImplementer, runtime.BackendCodex))
			in.Codex.Install = runtime.CodexInstall{
				Binary: "/bin/true", Bun: writeFile(t, filepath.Join(dir, "bin", "bun"), "#!/bin/sh\n", 0o700), Plugin: plugin,
				RoleEntry: writeFile(t, filepath.Join(dir, "codex-role-server.js"), "", 0o600),
			}
			in.Legion = writeFile(t, filepath.Join(dir, "bin", "legion"),
				"#!/bin/sh\nprintf '%s|%s' \"${"+runtime.CodexTagsVariable+"+set}\" \"${"+runtime.CodexTagsVariable+"-}\"\n", 0o700)
			frame := frameOf(t, in)
			if got := shimwire.EnvValue(frame.Env, "LEGION_ISSUE"); got != issue {
				t.Fatalf("the Codex start's LEGION_ISSUE is %q, want the spec's %q", got, issue)
			}
			argv := agentArgv(t, frame)
			home := filepath.Join(dir, "codex", "1")
			env := shimwire.WithoutEnv(frame.Env, runtime.CodexHomeVariable, runtime.CodexWorkDirectoryVariable,
				runtime.CodexPromptVariable, runtime.CodexThreadFileVariable)
			env = append(env, runtime.CodexHomeVariable+"="+home, runtime.CodexWorkDirectoryVariable+"="+filepath.Join(dir, "codex", "work"),
				runtime.CodexPromptVariable+"="+writeFile(t, filepath.Join(dir, "system-prompt.md"), frame.Files[runtime.SystemPromptFile], 0o600),
				runtime.CodexThreadFileVariable+"="+filepath.Join(home, "thread-1.json"))
			cmd := exec.Command(argv[0], argv[1:]...)
			cmd.Env = env
			out, err := cmd.CombinedOutput()
			if want := "set|legion-project:LEGION,legion-issue:" + issue; err != nil || string(out) != want {
				t.Errorf("the Codex start of %s ended with %v and gave Codex %q, want %q", issue, err, out, want)
			}
		})
	}
}

// TestAnActorsClaudeCodeStartReportsItsSpecsIssueOnTheModelKeyRoute builds the start frame of a
// Claude Code role in an actor whose spec carries the operator's model_key_command, as the daemon
// gives it, for the role that Claude Code's bridge starts and for an agent program, and prepares the
// model route from the frame's own environment: Claude Code sends, on that held route, the
// x-litellm-tags header with legion-project and legion-issue of the spec's issue. The start of issue
// A and the start of issue B each report their own issue.
func TestAnActorsClaudeCodeStartReportsItsSpecsIssueOnTheModelKeyRoute(t *testing.T) {
	t.Parallel()
	const command = "printf '%s\\n' synthetic-key\n"
	keyFile := actorstart.GenerationDir(1) + "/" + runtime.ClaudeModelKeyCommandSecret
	for _, issue := range []string{testIssue, otherIssue} {
		for _, program := range []string{"", shimwire.AgentProgramClaudeCode} {
			t.Run(issue+"/program="+program, func(t *testing.T) {
				t.Parallel()
				spec := issueSpecOf(t, issue, claim.RoleImplementer, runtime.BackendClaude)
				spec.Secrets[runtime.ClaudeModelKeyCommandSecret] = command
				spec.AgentProgram = program
				in := input(t, spec)
				in.ProviderEnvDir, in.ProviderSecrets = "", nil
				frame := frameOf(t, in)
				if got := shimwire.EnvValue(frame.Env, runtime.ClaudeModelKeyCommandFileVariable); got != keyFile {
					t.Fatalf("the Claude Code start's %s is %q, want %q", runtime.ClaudeModelKeyCommandFileVariable, got, keyFile)
				}
				if got := frame.Files[runtime.ClaudeModelKeyCommandSecret]; got != command {
					t.Fatalf("the Claude Code start writes the model key command %q, want the spec's %q", got, command)
				}
				dir := realTempDir(t)
				env := shimwire.WithoutEnv(frame.Env, runtime.ClaudeModelKeyCommandFileVariable, runtime.ClaudeConfigDirVariable)
				env = append(env, runtime.ClaudeModelKeyCommandFileVariable+"="+writeFile(t, filepath.Join(dir, "model-key"), command, 0o600),
					runtime.ClaudeConfigDirVariable+"="+dir)
				prepare := claudelaunch.PrepareModelRoute
				if program != "" {
					prepare = func(ctx context.Context, env []string) (claudelaunch.ModelRouteSettings, []string, error) {
						return claudelaunch.PrepareModelRouteOfRole(ctx, env, dir, nil, func(ctx context.Context, argv, env []string) error {
							cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
							cmd.Env = env
							if said, err := cmd.CombinedOutput(); err != nil {
								return fmt.Errorf("%w: %s", err, said)
							}
							return nil
						})
					}
				}
				settings, got, err := prepare(t.Context(), env)
				if err != nil {
					t.Fatal(err)
				}
				if settings.File == "" {
					t.Errorf("the route is not the model key command's: its settings are %+v", settings)
				}
				headers := strings.Split(shimwire.EnvValue(got, "ANTHROPIC_CUSTOM_HEADERS"), "\n")
				want := "x-litellm-tags: legion-project:LEGION,legion-issue:" + issue
				if len(headers) != 1 || headers[0] != want {
					t.Errorf("the start of %s gives Claude Code ANTHROPIC_CUSTOM_HEADERS %q, want %q", issue, headers, want)
				}
			})
		}
	}
}
