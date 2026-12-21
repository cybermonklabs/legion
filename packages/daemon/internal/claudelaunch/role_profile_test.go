package claudelaunch

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// Legion's role loads its own row's plugins. A role that is none of Legion's loads the plugins of
// the row of Legion's role of its step's type; with no type, or a type with no row (design, or a
// deployment's own), it loads the implementer's Legion plugin alone.
func TestClaudeLaunchesLoadOnlyTheRebuiltRolePlugins(t *testing.T) {
	roleRoot := filepath.Join(testPaths.PluginDir, "legion", "roles")
	implementerLegion := []string{filepath.Join(roleRoot, "implementer", "legion")}
	wantRolePlugins := func(row string) []string {
		return []string{
			filepath.Join(roleRoot, row, "legion"),
			filepath.Join(roleRoot, row, "superpowers"),
			filepath.Join(roleRoot, row, "compound-engineering"),
		}
	}
	for _, tc := range []struct {
		name string
		args Args
		want []string
	}{
		{"Legion's tester told a type", Args{Role: claim.RoleTester, Type: "review"}, wantRolePlugins("tester")},
		{"a role with no type", Args{Role: "custom-checker"}, implementerLegion},
		{"a role of the design type", Args{Role: "custom-checker", Type: "design"}, implementerLegion},
		{"a role of a deployment's own type", Args{Role: "custom-checker", Type: "security"}, implementerLegion},
		{"a role of the planning type", Args{Role: "custom-checker", Type: "planning"}, wantRolePlugins("planner")},
		{"a role of the implementation type", Args{Role: "custom-checker", Type: "implementation"}, wantRolePlugins("implementer")},
		{"a role of the testing type", Args{Role: "custom-checker", Type: "testing"}, wantRolePlugins("tester")},
		{"a role of the review type", Args{Role: "custom-checker", Type: "review"}, wantRolePlugins("reviewer")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := tc.args
			args.Session, args.MCPConfig, args.PromptFile = "session", "/mcp.json", "/prompt.md"
			argv := Argv(testPaths, args)
			var plugins []string
			for i, word := range argv {
				if word == "--plugin-dir" && i+1 < len(argv) {
					plugins = append(plugins, argv[i+1])
				}
			}
			want := append([]string{testPaths.PluginDir}, tc.want...)
			if !slices.Equal(plugins, want) {
				t.Fatalf("%s loads the plugins %v, want %v", tc.name, plugins, want)
			}
			current, _ := Layouts(testPaths, args)
			if wantManifest := tc.want[0] + "/.claude-plugin/plugin.json"; current.Manifest != wantManifest {
				t.Errorf("%s's current layout checks %s, want the Legion plugin it loads, %s", tc.name, current.Manifest, wantManifest)
			}
		})
	}
}
