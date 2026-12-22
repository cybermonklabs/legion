package contracts

import "testing"

func TestTheOperatorRoleIsClaimableForItsOwnProject(t *testing.T) {
	t.Parallel()
	for _, role := range []string{"legion-alpha-operator", "ALPHA.legion-alpha-operator"} {
		got, err := RoleClaimOf(role)
		if err != nil || got.Project != "ALPHA" || got.Role != "legion-alpha-operator" || got.Key != "legion-alpha-operator" {
			t.Fatalf("claim %s = %+v, %v; want ALPHA's operator role", role, got, err)
		}
	}
}

func TestAnotherProjectsTokenCannotClaimTheOperatorRole(t *testing.T) {
	t.Parallel()
	if _, err := RoleClaimOf("BETA.legion-alpha-operator"); err == nil {
		t.Fatal("BETA could claim ALPHA's operator role")
	}
}
