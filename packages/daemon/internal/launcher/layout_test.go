package launcher

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/leakguard"
)

func TestTheGuardsVisibilityKeepIsInTheRolesOwnStateDirectory(t *testing.T) {
	t.Parallel()
	if want := FixedRoot + "/" + RoleStateDir; leakguard.RoleStateBase != want {
		t.Fatalf("leakguard.RoleStateBase = %s, want the state directory role-init binds for the role alone, %s", leakguard.RoleStateBase, want)
	}
}
