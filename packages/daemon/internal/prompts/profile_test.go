package prompts

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
)

func TestRoleProfilesSelectSeparateSnapshotsAndCanSwitchBack(t *testing.T) {
	state := t.TempDir()
	var legacyPaths []string
	for _, profile := range []config.RoleProfile{"", "legacy", "rebuilt", "legacy", "rebuilt"} {
		c, err := New(state, profile)
		if err != nil {
			t.Fatal(err)
		}
		for _, role := range ComposedRoles() {
			parts, err := c.Compose(role, role == claim.RoleArchitect)
			if err != nil {
				t.Fatal(err)
			}
			for _, path := range parts.RolePromptPaths {
				body, err := os.ReadFile(path)
				if err != nil || len(body) == 0 {
					t.Fatalf("%s/%s path %s is not readable: %v", profile, role, path, err)
				}
				legacy := strings.Contains(path, string(filepath.Separator)+"legacy"+string(filepath.Separator))
				if legacy != (profile != "rebuilt") {
					t.Fatalf("%s/%s uses another catalog: %s", profile, role, path)
				}
			}
			if role == claim.RoleTester && profile != "rebuilt" {
				if legacyPaths == nil {
					legacyPaths = parts.RolePromptPaths
				} else if !slices.Equal(parts.RolePromptPaths, legacyPaths) {
					t.Fatalf("return to legacy changed the selected paths: %v", parts.RolePromptPaths)
				}
			}
		}
		for _, headless := range []bool{false, true} {
			paths, err := c.ControllerPromptPaths(headless)
			if err != nil || len(paths) == 0 {
				t.Fatalf("controller %s/%t: %v", profile, headless, err)
			}
		}
		if got := c.ComposeStep("/deployment/role.md").RolePromptPaths; !slices.Contains(got, "/deployment/role.md") {
			t.Fatalf("profile %s lost the deployment role's prompt: %v", profile, got)
		}
	}
}
