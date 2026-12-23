package tmux

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testexec"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const bigPromptBytes = 200_000

const longestArgument = 4096

func stubAgent(t *testing.T) string {
	t.Helper()
	stub := filepath.Join(t.TempDir(), "agent-stub")
	if err := testexec.WriteFile(stub, []byte("#!/bin/sh\n"+`printf '%s\0' "$@" > "$STUB_ARGV"`+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return stub
}

func bigRolePrompt(t *testing.T) (path, text string) {
	t.Helper()
	var b strings.Builder
	for b.Len() < bigPromptBytes {
		b.WriteString("You are the stand-in tester; this line pads your role prompt past one argument's bound.\n")
	}
	text = b.String()[:bigPromptBytes-1] + "."
	path = filepath.Join(t.TempDir(), "role.md")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path, text
}

func execAsThePane(t *testing.T, words string) []string {
	t.Helper()
	recorded := filepath.Join(t.TempDir(), "argv")
	cmd := exec.CommandContext(testwait.Context(t), shell, "-c", words)
	cmd.Dir = t.TempDir()
	cmd.Env = []string{"PATH=/usr/bin:/bin", "STUB_ARGV=" + recorded}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		status := -1
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			status = exitErr.ExitCode()
		}
		t.Fatalf("sh -c on the pane's command exited %d (%v); its stderr:\n%s\nthe command: %s", status, err, stderr.String(), words)
	}
	raw, err := os.ReadFile(recorded)
	if err != nil {
		t.Fatalf("the stub recorded no arguments: %v; sh's stderr:\n%s", err, stderr.String())
	}
	return strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")
}

func checkPromptFileArgument(t *testing.T, args []string, flag, text string) {
	t.Helper()
	for i, arg := range args {
		if len(arg) > longestArgument {
			t.Errorf("the agent's argument %d is %d bytes, want none over %d: the prompt rode its argv", i, len(arg), longestArgument)
		}
	}
	i := slices.Index(args, flag)
	if i < 0 || i+1 >= len(args) {
		t.Fatalf("the agent's %d arguments name no %s value", len(args), flag)
	}
	path := args[i+1]
	if len(path) > longestArgument || !filepath.IsAbs(path) {
		t.Fatalf("the agent's %s value is %d bytes and no absolute path, want the path of the prompt's file", flag, len(path))
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the agent's %s file: %v", flag, err)
	}
	if string(got) != text {
		t.Errorf("the agent's %s file %s holds %d bytes, want the whole %d-byte prompt byte for byte", flag, path, len(got), len(text))
	}
}

// A role whose system prompt is 200,000 bytes launches in an Oh My Pi pane: the words the shim
// execs, run the way the pane's shell runs them, start the agent with no argument longer than a
// path, and its --append-system-prompt value is the absolute path of a file that holds the whole
// prompt. Were the prompt carried as one argument, by the text itself or by a command substitution
// the pane's shell expands into one, the shell's exec of the agent would fail with E2BIG ("Argument
// list too long"), which the failure prints.
func TestAPromptOver131072BytesLaunchesInAPaneAsAPath(t *testing.T) {
	t.Parallel()
	stub := stubAgent(t)
	f := newFakeServerRuntimeWith(t, staticCredential, nil, func(o *Options) { o.Launchers = ompOnly(shellprefix.Word(stub)) })
	spec := f.spec(t, claim.RoleTester)
	role, text := bigRolePrompt(t)
	spec.Prompt = runtime.PromptParts{RolePromptPaths: []string{role}}

	argv, _ := newWindow(t, f, spec)
	_, inner, ok := strings.Cut(argv[len(argv)-1], " -- ")
	if !ok {
		t.Fatalf("the pane's command runs no shim:\n%s", argv[len(argv)-1])
	}
	checkPromptFileArgument(t, execAsThePane(t, inner), "--append-system-prompt", text)
}

// A Claude Code role whose system prompt is 200,000 bytes launches in its pane the same way: the
// words the bridge runs Claude Code with, run the way the pane's shell runs them, start it with no
// argument longer than a path, and its --append-system-prompt-file value is the absolute path of a
// file that holds the whole prompt.
func TestAPromptOver131072BytesLaunchesInAClaudeCodePaneAsAPath(t *testing.T) {
	t.Parallel()
	stub := stubAgent(t)
	f := newFakeServerRuntimeWith(t, staticCredential, nil, func(o *Options) {
		o.Launchers = map[runtime.Backend]Launcher{
			runtime.BackendClaude: NewClaudeLauncher(ClaudeLaunch{Binary: stub, PluginDir: t.TempDir(), Bun: "/bin/true"}),
		}
	})
	spec := f.spec(t, claim.RoleImplementer)
	spec.Backend = runtime.BackendClaude
	role, text := bigRolePrompt(t)
	spec.Prompt = runtime.PromptParts{RolePromptPaths: []string{role}}

	argv, _ := newWindow(t, f, spec)
	_, claude, ok := strings.Cut(argv[len(argv)-1], " claude-bridge -- ")
	if !ok {
		t.Fatalf("the pane's command runs no Claude Code bridge:\n%s", argv[len(argv)-1])
	}
	checkPromptFileArgument(t, execAsThePane(t, claude), "--append-system-prompt-file", text)
}
