package record

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
)

func TestARowOfAnIssueWhoseKeyNamesNoClaimNamesNone(t *testing.T) {
	t.Parallel()
	const project = "legion"
	own, err := claim.NewToken(project, "LEGION-208", claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	other, err := claim.NewToken(project, "LEGION-208", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, issue  string
		token, named claim.Token
	}{
		{"a key claim.IsIssueKey refuses", "LEGION-LINGER", "", ""},
		{"an issue key, the role's own claim", "LEGION-208", own, ""},
		{"an issue key, another claim on the role's step", "LEGION-208", other, other},
	} {
		t.Run(tc.name, func(t *testing.T) {
			named, err := SuperviseClaimNamed(project, tc.issue, claim.RoleTester, tc.token)
			if err != nil || named != tc.named {
				t.Fatalf("the claim a row of %s names for %q = %q, %v; want %q, nil", tc.issue, tc.token, named, err, tc.named)
			}
		})
	}
	if token, err := ClaimOrOwn(project, "LEGION-LINGER", claim.RoleTester, ""); err == nil {
		t.Fatalf("the claim a row of LEGION-LINGER that names none stands for = %q, want the refusal of a key that has no claim token", token)
	}
}
