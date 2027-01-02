package rolestart

import (
	"path"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/launcher"
)

// A runtime builds a role's start frame from RoleEnvironment, an actor's runtime too. The role's
// agent run saves its reports under the frame's XDG_STATE_HOME, and an actor's launcher answers
// launcher_saved_list from launcher.RoleStateHomeRoot, one directory for each slot. So the frame's
// XDG_STATE_HOME is launcher.RoleStateHome of the slot, directly under RoleStateHomeRoot and named
// for the slot. The control is a RoleEnvironment that sets XDG_STATE_HOME to another path: this
// test fails.
func TestARolesStartFrameSetsXDGStateHomeToTheLauncherRoleStateHome(t *testing.T) {
	t.Parallel()
	for _, slot := range []claim.Agent{claim.Agent(claim.RoleController), claim.Agent(claim.RoleImplementer), "tester-2"} {
		var homes []string
		for _, pair := range RoleEnvironment(slot) {
			if home, ok := strings.CutPrefix(pair, "XDG_STATE_HOME="); ok {
				homes = append(homes, home)
			}
		}
		if len(homes) != 1 {
			t.Fatalf("the start frame of slot %s sets XDG_STATE_HOME %d times (%q), want once", slot, len(homes), homes)
		}
		if want := launcher.RoleStateHome(string(slot)); homes[0] != want {
			t.Errorf("the start frame of slot %s sets XDG_STATE_HOME=%s, want launcher.RoleStateHome(%q) = %s", slot, homes[0], slot, want)
		}
		if dir, name := path.Split(homes[0]); path.Clean(dir) != launcher.RoleStateHomeRoot || name != string(slot) {
			t.Errorf("the start frame of slot %s sets XDG_STATE_HOME=%s, want the directory %s under %s, which an actor's launcher reads", slot, homes[0], slot, launcher.RoleStateHomeRoot)
		}
	}
}
