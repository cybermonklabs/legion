package access

import (
	"strings"
	"testing"
)

func TestM10TheRoleRuleReadsARolesNameThroughOneTerm(t *testing.T) {
	for _, role := range []string{"r.id", "$2", "substr(n.address, 6)", "null::text"} {
		term := RoleProjectClause(roleProjectSQL(role), "$1")
		if clause := RoleClause(role, "$1"); !strings.Contains(clause, term) {
			t.Errorf("RoleClause(%q) does not splice RoleProjectClause(roleProjectSQL(%q)) as it is spelled:\nRoleClause: %s\nterm: %s", role, role, clause, term)
		}
	}
	if term := RoleProjectClause("p.key", "$1"); !strings.HasPrefix(term, Marker+"RoleProjectClause */") {
		t.Errorf("RoleProjectClause = %q, want it to start with %q", term[:min(len(term), 60)], Marker+"RoleProjectClause */")
	}
}
