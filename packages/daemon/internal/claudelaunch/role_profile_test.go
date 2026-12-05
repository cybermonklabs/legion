package claudelaunch

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func TestClaudeRoleProfilesLoadOnlyTheirSelectedPlugins(t *testing.T) {
	for _, profile := range []string{"", "legacy", "rebuilt"} {
		for _, role := range []claim.Role{claim.RoleTester, "custom-checker"} {
			t.Run(profile+"/"+string(role), func(t *testing.T) {
				argv := Argv(testPaths, Args{Role: role, RoleProfile: profile, Session: "session", MCPConfig: "/mcp.json", PromptFile: "/prompt.md"})
				var plugins []string
				for i, word := range argv {
					if word == "--plugin-dir" && i+1 < len(argv) {
						plugins = append(plugins, argv[i+1])
					}
				}
				want := []string{testPaths.PluginDir}
				if profile != "rebuilt" {
					want = append(want, filepath.Join(testPaths.PluginDir, "legion"))
				} else if role == claim.RoleTester {
					want = append(want, RolePluginDirs(testPaths.PluginDir, role, "rebuilt")...)
				} else {
					want = append(want, rolePluginDir(testPaths.PluginDir, claim.RoleImplementer, "legion"))
				}
				if !slices.Equal(plugins, want) {
					t.Fatalf("profile %q role %s plugins = %v, want %v", profile, role, plugins, want)
				}
			})
		}
	}
}
