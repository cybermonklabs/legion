package claim

import "testing"

func TestResolveSlotUsesTheNamedClaimOrTheRolesOwn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		project   string
		issue     string
		role      Role
		named     Token
		wantToken Token
		wantSlot  Agent
		wantError bool
	}{
		{name: "own", project: "legion", issue: "LEGION-1", role: RoleImplementer,
			wantToken: "legion-legion-legion-1-implementer", wantSlot: "implementer"},
		{name: "deployment role", project: "legion", issue: "LEGION-1", role: "checker",
			wantToken: "legion-legion-legion-1-checker", wantSlot: "checker"},
		{name: "named own", project: "legion", issue: "LEGION-1", role: RoleImplementer,
			named:     "legion-legion-legion-1-implementer",
			wantToken: "legion-legion-legion-1-implementer", wantSlot: "implementer"},
		{name: "named agent differs from the step role", project: "legion", issue: "LEGION-1", role: "checker",
			named:     "legion-legion-legion-1-implementer-2",
			wantToken: "legion-legion-legion-1-implementer-2", wantSlot: "implementer-2"},
		{name: "malformed claim", project: "legion", issue: "LEGION-1", role: RoleImplementer,
			named: "not-a-claim-token", wantError: true},
		{name: "another project", project: "legion", issue: "LEGION-1", role: RoleImplementer,
			named: "legion-other-legion-1-implementer-2", wantError: true},
		{name: "controller claim", project: "legion", issue: "LEGION-1", role: RoleImplementer,
			named: "legion-legion-controller", wantError: true},
		{name: "invalid project", project: "LEGION", issue: "LEGION-1", role: RoleImplementer,
			wantError: true},
		{name: "invalid issue", project: "legion", issue: "not-an-issue", role: RoleImplementer,
			wantError: true},
		{name: "invalid role", project: "legion", issue: "LEGION-1", role: RoleController,
			wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			token, slot, err := ResolveSlot(tc.project, tc.issue, tc.role, tc.named)
			if tc.wantError {
				if err == nil || token != "" || slot != "" {
					t.Fatalf("ResolveSlot = %q, %q, %v; want no claim or slot and an error", token, slot, err)
				}
				return
			}
			if err != nil || token != tc.wantToken || slot != tc.wantSlot {
				t.Fatalf("ResolveSlot = %q, %q, %v; want %q, %q, nil", token, slot, err, tc.wantToken, tc.wantSlot)
			}
		})
	}
}
