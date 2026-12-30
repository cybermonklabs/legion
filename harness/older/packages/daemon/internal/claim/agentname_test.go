package claim

import (
	"slices"
	"strings"
	"testing"
)

func TestANumberedAgentsNameReadsBackToItsRole(t *testing.T) {
	long := Role(strings.Repeat("r", 32))
	roles := append(slices.Clone(Roles), long, RoleController)
	for _, role := range []Role{RoleImplementer, RoleTester, long} {
		for _, n := range []int{FirstAgentNumber, 10, 123} {
			name := NumberedAgentName(role, n)
			if !roleName.MatchString(string(name)) {
				t.Errorf("NumberedAgentName(%s, %d) = %q, which is no name of the role grammar", role, n, name)
			}
			if got, ok := NumberedAgentRole(string(name), roles); !ok || got != role {
				t.Errorf("NumberedAgentRole(%q) = %q, %t; want %s", name, got, ok, role)
			}
		}
	}
	if got, want := NumberedAgentName(long, 2), Agent(strings.Repeat("r", 30)+"-2"); got != want {
		t.Errorf("NumberedAgentName of a role of 32 bytes = %q, want %q", got, want)
	}
	if got, want := RoleAgentName(long), Agent(long); got != want {
		t.Errorf("RoleAgentName of a role of 32 bytes = %q, want the role itself %q: IsRoleName bounds a role to 32 bytes, so it is not cut", got, want)
	}
	for _, name := range []string{
		"implementer", "implementer-1", "implementer-0", "implementer-02", "implementer-+2", "implementer-",
		"cache-2", "controller-2", strings.Repeat("r", 31) + "-2", "-2", "",
	} {
		if role, ok := NumberedAgentRole(name, roles); ok {
			t.Errorf("NumberedAgentRole(%q) = %s, want none: no agent of a plan takes that name", name, role)
		}
	}
}

func TestARoleIsNoNumberedAgentOfItself(t *testing.T) {
	self := Role(strings.Repeat("r", 30) + "-2")
	other := Role(strings.Repeat("r", 30))
	if NumberedAgentName(self, FirstAgentNumber) != Agent(self) || NumberedAgentName(other, FirstAgentNumber) != Agent(self) {
		t.Fatalf("the second agents of %s and %s are named %q and %q, want both %q: the case's premise", self, other,
			NumberedAgentName(self, FirstAgentNumber), NumberedAgentName(other, FirstAgentNumber), self)
	}
	if role, ok := NumberedAgentRole(string(self), []Role{self}); ok {
		t.Errorf("NumberedAgentRole(%q) among itself = %s, want none: a role is no numbered agent of itself", self, role)
	}
	if role, ok := NumberedAgentRole(string(self), []Role{self, other}); !ok || role != other {
		t.Errorf("NumberedAgentRole(%q) among itself and %s = %q, %t; want %s", self, other, role, ok, other)
	}
}
