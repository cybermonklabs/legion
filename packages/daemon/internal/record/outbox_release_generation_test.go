package record

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// A release-stopped generation binds a release restart to the process the release stopped, and only the bare restart
// of the issue's root architect binds one. Each other row is taken with no generation and refused with one.
func TestOnlyABareRestartOfTheRootArchitectCarriesAReleaseGeneration(t *testing.T) {
	t.Parallel()
	named, err := claim.NewToken("legion", "LEGION-208", claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	bare := ReleaseStoppedStart("LEGION-208", claim.RoleArchitect, "", 3)
	for _, tc := range []struct {
		name  string
		issue string
		row   func(SuperviseRequest) SuperviseRequest
		bare  bool
	}{
		{name: "the bare restart of the root architect", issue: "LEGION-208", row: func(r SuperviseRequest) SuperviseRequest { return r }, bare: true},
		{name: "a restart that names the architect's claim", issue: "LEGION-208",
			row: func(r SuperviseRequest) SuperviseRequest { r.Claim = named; return r }},
		{name: "a restart that carries a task", issue: "LEGION-208",
			row: func(r SuperviseRequest) SuperviseRequest { r.Task = "Plan LEGION-208."; return r }},
		{name: "a restart of the root's tester", issue: "LEGION-208",
			row: func(r SuperviseRequest) SuperviseRequest { r.Role = claim.RoleTester; return r }},
		{name: "a restart of the architect of a member issue", issue: "LEGION-209",
			row: func(r SuperviseRequest) SuperviseRequest { return r }},
		{name: "a start of the root architect that no rule resumes", issue: "LEGION-208",
			row: func(r SuperviseRequest) SuperviseRequest { r.RuleResume = false; return r }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			row := tc.row(bare)
			if err := validateOutboxPayload(tc.issue, row); err != nil {
				t.Fatalf("fixture: the row with no release generation is refused: %v", err)
			}
			row.ReleaseGeneration = 7
			err := validateOutboxPayload(tc.issue, row)
			if tc.bare {
				if err != nil {
					t.Fatalf("the bare restart of the root architect with release generation 7 is refused: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "a release-stopped generation belongs to a bare restart of its root architect") {
				t.Fatalf("validateOutboxPayload of %s with release generation 7 = %v, want it refused as no bare restart of the root architect", tc.name, err)
			}
		})
	}
}
