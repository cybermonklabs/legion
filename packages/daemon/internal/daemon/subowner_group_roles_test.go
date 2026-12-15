package daemon

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The boot reading by issue reads each claim by the slot its pod holds a launcher under
// (groupRoles). A sub-owner agent's claim is named for the role claim.RoleSubOwner, which no issue
// pod builds, so a complete pod that holds the agent's own slot (`sub-owner-2`) must not read as
// lacking a `sub-owner` launcher. An ordinary worker and a numbered own-role agent are read by
// their step role, unchanged.
func TestGroupRolesReadsASubOwnerByItsSlot(t *testing.T) {
	t.Parallel()
	group := []supervise.Claim{
		{Token: "legion-legion-legion-208-implementer", Role: claim.RoleImplementer},
		{Token: "legion-legion-legion-208-implementer-2", Role: claim.RoleImplementer},
		{Token: "legion-legion-legion-208-sub-owner-2", Role: claim.RoleSubOwner},
		{Token: "legion-legion-legion-208-sub-owner", Role: claim.RoleSubOwner},
	}
	want := []claim.Role{claim.RoleImplementer, claim.RoleImplementer, "sub-owner-2", "sub-owner"}
	if got := groupRoles(group); !slices.Equal(got, want) {
		t.Fatalf("groupRoles = %v, want %v", got, want)
	}
}
