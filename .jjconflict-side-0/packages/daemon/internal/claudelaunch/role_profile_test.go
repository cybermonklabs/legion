package claudelaunch

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func TestClaudeLaunchesLoadOnlyTheRebuiltRolePlugins(t *testing.T) {
	for _, role := range []claim.Role{claim.RoleTester, "custom-checker"} {
		t.Run(string(role), func(t *testing.T) {
			argv := Argv(testPaths, Args{Role: role, Session: "session", MCPConfig: "/mcp.json", PromptFile: "/prompt.md"})
			var plugins []string
			for i, word := range argv {
				if word == "--plugin-dir" && i+1 < len(argv) {
					plugins = append(plugins, argv[i+1])
				}
			}
			want := []string{testPaths.PluginDir}
			if role == claim.RoleTester {
				want = append(want, RolePluginDirs(testPaths.PluginDir, role)...)
			} else {
				want = append(want, rolePluginDir(testPaths.PluginDir, claim.RoleImplementer, "legion"))
			}
			if !slices.Equal(plugins, want) {
				t.Fatalf("role %s plugins = %v, want %v", role, plugins, want)
			}
		})
	}
}
