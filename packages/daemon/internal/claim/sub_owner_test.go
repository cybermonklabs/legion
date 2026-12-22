package claim

import "testing"

// The old role-only name rule cannot round-trip the first sub-owner; a valid
// numbered name distinguishes that fault from a broken claim-token fixture.
func TestSubOwnerClaimsRoundTripOnlyAsNamedAgents(t *testing.T) {
	t.Parallel()
	const project, issue = "legion", "LEGION-203"
	for _, name := range []Agent{"implementer-2", "sub-owner", "sub-owner-2"} {
		role := RoleSubOwner
		if name == "implementer-2" {
			role = RoleImplementer
		}
		token, err := AgentToken(project, issue, name)
		if want := Token("legion-legion-legion-203-" + string(name)); err != nil || token != want {
			t.Errorf("AgentToken(%q) = %q, %v; want %q", name, token, err, want)
			continue
		}
		if prefix, got, ok := token.Cut(); !ok || prefix != "legion-legion-legion-203" || got != name {
			t.Errorf("%q.Cut() = %q, %q, %t", token, prefix, got, ok)
		}
		named, err := token.NamedForRole(project, issue, role)
		if err != nil || named != token {
			t.Errorf("NamedForRole(%q, %q) = %q, %v; want %q", token, role, named, err, token)
		}
		if resolved, slot, err := ResolveSlot(project, issue, role, named); err != nil || resolved != token || slot != name {
			t.Errorf("ResolveSlot(%q, %q) = %q, %q, %v; want %q, %q", role, named, resolved, slot, err, token, name)
		}
	}
	if _, err := AgentToken(project, issue, "sub-owner-1"); err == nil {
		t.Error("AgentToken accepted sub-owner-1")
	}
	if _, err := AgentToken(project, issue, "sub-owner-reviewer"); err != nil {
		t.Errorf("a role with a nonnumeric suffix is not a reserved sub-owner slot: %v", err)
	}
	if _, _, err := ResolveSlot(project, issue, RoleSubOwner, "legion-legion-legion-204-sub-owner"); err == nil {
		t.Error("ResolveSlot accepted another issue's sub-owner")
	}
	if role, ok := NumberedAgentRole("sub-owner-2", []Role{RoleSubOwner}); !ok || role != RoleSubOwner {
		t.Errorf("NumberedAgentRole(sub-owner-2) = %q, %t; want sub-owner", role, ok)
	}
	if _, _, err := ResolveSlot(project, issue, RoleSubOwner, ""); err == nil {
		t.Error("ResolveSlot accepted a sub-owner without its named claim")
	}
}
