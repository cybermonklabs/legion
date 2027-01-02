package tmux

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const bigPromptBytes = 200_000

const longestArgument = 4096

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

func TestAPromptOver131072BytesLaunchesInAPaneAsAPath(t *testing.T) {
	t.Parallel()
	f := newFakeServerRuntime(t, staticCredential, nil)
	spec := f.spec(t, claim.RoleTester)
	role, text := bigRolePrompt(t)
	spec.Prompt = runtime.PromptParts{RolePromptPaths: []string{role}}

	newWindow(t, f, spec)
	checkOrderedRoleText(t, f.lastOrder(t), text)
}

func TestAPromptOver131072BytesLaunchesInAClaudeCodePaneAsAPath(t *testing.T) {
	t.Parallel()
	f := newFakeServerRuntimeWith(t, staticCredential, nil, func(o *Options) {
		o.Launchers = map[runtime.Backend]Launcher{
			runtime.BackendClaude: NewClaudeLauncher(ClaudeLaunch{Binary: "/bin/true", PluginDir: t.TempDir(), Bun: "/bin/true", Adapter: []string{"/bin/true"}, SkillInstaller: "/bin/true"}),
		}
	})
	spec := f.spec(t, claim.RoleImplementer)
	spec.Backend, spec.AgentProgram = runtime.BackendClaude, shimwire.AgentProgramClaudeCode
	role, text := bigRolePrompt(t)
	spec.Prompt = runtime.PromptParts{RolePromptPaths: []string{role}}

	newWindow(t, f, spec)
	checkOrderedRoleText(t, f.lastOrder(t), text)
}
