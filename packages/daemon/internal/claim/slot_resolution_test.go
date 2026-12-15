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

func TestSubOwnerClaimsAreDistinctRecoverableAndReserved(t *testing.T) {
	t.Parallel()
	architect, err := NewToken("legion", "LEGION-1", RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	other, err := NewToken("legion", "LEGION-1", RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[Token]bool{architect: true, other: true, ControllerToken("legion"): true}
	for _, agent := range []Agent{"sub-owner", "sub-owner-2", "sub-owner-10"} {
		token, err := AgentToken("legion", "LEGION-1", agent)
		if err != nil {
			t.Errorf("claim for %s: %v", agent, err)
			continue
		}
		if seen[token] {
			t.Errorf("claim %s for %s aliases another agent", token, agent)
		}
		seen[token] = true
		if issue, ok := token.IssueKey(); !ok || issue != "LEGION-1" {
			t.Errorf("%s IssueKey = %q, %t", token, issue, ok)
		}
		if project, ok := token.Project(); !ok || project != "legion" {
			t.Errorf("%s Project = %q, %t", token, project, ok)
		}
		if slot, ok := token.Slot(); !ok || slot != agent {
			t.Errorf("%s Slot = %q, %t; want %q", token, slot, ok, agent)
		}
		got, slot, err := ResolveSlot("legion", "LEGION-1", RoleSubOwner, token)
		if err != nil || got != token || slot != agent {
			t.Errorf("resolve %s = %q, %q, %v", token, got, slot, err)
		}
		if IsRole(Role(agent)) {
			t.Errorf("%q can also be used as a deployment or plan role", agent)
		}
		if alias, err := NewToken("legion", "LEGION-1", Role(agent)); err == nil {
			t.Errorf("role %q aliases the sub-owner's claim %q", agent, alias)
		}
	}
	for _, role := range []Role{"sub-owner-0", "sub-owner-1", "sub-owner-02", "sub-owner-helper", "sub-owner-9223372036854775808"} {
		if !IsRole(role) {
			t.Errorf("ordinary role %q was reserved", role)
		}
		if token, err := NewToken("legion", "LEGION-1", role); err != nil {
			t.Errorf("ordinary role %q has no claim: %v", role, err)
		} else if _, agent, ok := token.Cut(); !ok || agent != Agent(role) {
			t.Errorf("ordinary role %q token %q does not recover its agent", role, token)
		}
	}
}

