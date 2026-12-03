package record

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// A row of an issue whose key claim.IsIssueKey refuses names no claim (SuperviseClaimNamed): the
// issue has no claim token at all, since claim.NewToken refuses its key, so no claim of it is
// another claim of its role. A writer that named the worker of such an issue would fail the whole
// fact it writes in, as a start of the admit tests' lingering root did. A reader still finds no
// token to reach for it (ClaimOrOwn), as before rows named claims. The twin is an issue key: its
// row names none for the role's own token and names every other claim.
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
