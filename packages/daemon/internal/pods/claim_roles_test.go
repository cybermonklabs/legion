package pods

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func TestClaimNameReservedUsesTheSuppliedCatalogue(t *testing.T) {
	t.Parallel()
	roles := []claim.Role{claim.RoleImplementer, "acceptance"}
	for _, tc := range []struct {
		name  claim.Agent
		role  claim.Role
		roles []claim.Role
		want  bool
	}{
		{"acceptance", claim.RoleTester, roles, true},
		{"acceptance", claim.RoleTester, nil, false},
		{"acceptance", "acceptance", roles, false},
		{"acceptance-2", claim.RoleTester, roles, false},
		{"", claim.RoleTester, roles, false},
	} {
		if got := ClaimNameReserved(tc.roles, tc.name, tc.role); got != tc.want {
			t.Errorf("ClaimNameReserved(%v, %q, %q) = %t, want %t", tc.roles, tc.name, tc.role, got, tc.want)
		}
	}
	if !ClaimNameReserved(ClaimRoles(), "acceptance", claim.RoleTester) {
		t.Fatal("the canonical catalogue does not reserve acceptance")
	}
}
