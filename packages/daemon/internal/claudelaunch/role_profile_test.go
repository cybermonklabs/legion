package claudelaunch

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func TestClaudeLaunchesLoadOnlyTheRebuiltRolePlugins(t *testing.T) {
	argv := Argv(testPaths, Args{Role: claim.RoleTester, Session: "session", MCPConfig: "/mcp.json", PromptFile: "/prompt.md"})
	var plugins []string
	for i, word := range argv {
		if word == "--plugin-dir" && i+1 < len(argv) {
			plugins = append(plugins, argv[i+1])
		}
	}
	if want := append([]string{testPaths.PluginDir}, RolePluginDirs(testPaths.PluginDir, claim.RoleTester)...); !slices.Equal(plugins, want) {
		t.Fatalf("the tester's plugins = %v, want %v", plugins, want)
	}
}
