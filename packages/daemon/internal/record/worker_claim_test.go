package record

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// The claim of a role's worker is the claim its row names while that row runs a step of the
// issue's plan: a keyed agent on its second step works the tester's step in the claim it started
// on its first. Every other row gives the role's own token: a row a new generation cleared, a row
// of the release before with no claim on it, a row naming another project's claim (a row of that
// project's issue on a shared database, whose claim this daemon does not run), and a role with no
// row at all.
func TestWorkerClaimIsTheClaimOfTheRolesStep(t *testing.T) {
	t.Parallel()
	const keyed claim.Token = "legion-legion-infra-12-implementer"
	const own claim.Token = "legion-legion-infra-12-tester"
	for _, tc := range []struct {
		name string
		rows []PhaseRow
		want claim.Token
	}{
		{name: "the row of a step names its agent's claim", want: keyed,
			rows: []PhaseRow{{Role: claim.RoleImplementer, StepTask: "t", StepPlace: 1, Claim: keyed}, {Role: claim.RoleTester, StepTask: "t", StepPlace: 2, Claim: keyed}}},
		{name: "a row a new generation cleared", want: own,
			rows: []PhaseRow{{Role: claim.RoleTester, Claim: keyed}}},
		{name: "a row of the release before, whose entry no completion wrote a claim on", want: own,
			rows: []PhaseRow{{Role: claim.RoleTester, StepTask: "t", StepPlace: 2, Entry: 3}}},
		{name: "a row naming another project's claim", want: own,
			rows: []PhaseRow{{Role: claim.RoleTester, StepTask: "t", StepPlace: 2, Claim: "legion-acme-infra-12-tester"}}},
		{name: "no row of the role", want: own,
			rows: []PhaseRow{{Role: claim.RoleImplementer, StepTask: "t", StepPlace: 1, Claim: keyed}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := WorkerClaim("legion", "INFRA-12", claim.RoleTester, tc.rows)
			if err != nil {
				t.Fatalf("WorkerClaim: %v", err)
			}
			if got != tc.want {
				t.Fatalf("WorkerClaim(tester) = %q, want %q", got, tc.want)
			}
		})
	}
}

// A key that names no role yields no claim, as claim.NewToken refuses it, so a caller that reads
// that refusal as "no claim of this key" keeps reading it. A deployment's role is any name of the
// role grammar, so the name here is outside it.
func TestWorkerClaimRefusesARoleThatIsNoRole(t *testing.T) {
	t.Parallel()
	if got, err := WorkerClaim("legion", "INFRA-12", claim.Role("Operator"), nil); err == nil {
		t.Fatalf("WorkerClaim(Operator) = %q, want the refusal of a role that is no role", got)
	}
}

// WorkerClaimOf reads the same rule over a batched read of many issues' rows (Store.PhaseEntries):
// the claim an entry names while it runs a step, the role's own token for an entry that runs none
// and for an issue or role the read holds no entry of, each issue's entries its own.
func TestWorkerClaimOfReadsTheRuleOverABatchedRead(t *testing.T) {
	t.Parallel()
	const keyed claim.Token = "legion-legion-infra-12-implementer"
	entries := map[PhaseRole]PhaseEntry{
		{Issue: "INFRA-12", Role: claim.RoleTester}:   {Entry: 4, Claim: keyed, StepTask: "t"},
		{Issue: "INFRA-12", Role: claim.RoleReviewer}: {Entry: 5, Claim: keyed},
		{Issue: "INFRA-13", Role: claim.RoleTester}:   {Entry: 2, Claim: "legion-legion-infra-13-tester", StepTask: "t"},
	}
	for _, tc := range []struct {
		issue string
		role  claim.Role
		want  claim.Token
	}{
		{"INFRA-12", claim.RoleTester, keyed},
		{"INFRA-12", claim.RoleReviewer, "legion-legion-infra-12-reviewer"},
		{"INFRA-12", claim.RoleMerger, "legion-legion-infra-12-merger"},
		{"INFRA-13", claim.RoleTester, "legion-legion-infra-13-tester"},
		{"INFRA-14", claim.RoleTester, "legion-legion-infra-14-tester"},
	} {
		got, err := WorkerClaimOf("legion", tc.issue, tc.role, entries)
		if err != nil || got != tc.want {
			t.Errorf("WorkerClaimOf(%s, %s) = %q, %v; want %q", tc.issue, tc.role, got, err, tc.want)
		}
	}
}
