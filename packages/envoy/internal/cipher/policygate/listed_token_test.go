package policygate

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

// TestAListedTokenConvertsWithNoDifference: the conversion of a profile whose token goes to the session,
// held by GitHub to two repositories, answers every case as the tags do, for its owner, for somebody
// else and for a name withheld from either. The control adds one policy that reads a repository, and
// the comparison then reports the owner, who loses the grant for that one repository.
func TestAListedTokenConvertsWithNoDifference(t *testing.T) {
	t.Parallel()
	const listed = `{"name":"` + decisionRead + `","source":"` + decisionApp + `","github":{"value":"token","accounts":["acme"],` +
		`"repositories":["acme/gadgets","acme/widgets"],"permissions":{"metadata":"read"}}}`
	for _, tier := range []string{policy.TierAgent, policy.TierHuman} {
		in := decisionFixture(t, decisionOwner, tier, nil, policytest.ProfilesFile(listed))
		principals := []policy.Requester{
			{Person: true, Operator: decisionOwner, Holder: "person:" + decisionOwner}, {Holder: "outside"},
		}
		rows := decisionRows(t, in)
		var report Report
		if err := compareDecisions(t.Context(), in, decisionSnapshot(t, rows), principals, &report); err != nil || len(report.Differences) != 0 {
			t.Fatalf("at tier %s the conversion differs from the tags in %+v (%v)", tier, report.Differences, err)
		}
		if report.Sources["by-name cases"] == 0 {
			t.Fatalf("at tier %s the comparison read no case of a use", tier)
		}
		rows.Policies = append(rows.Policies, policyrev.PolicyRow{ID: "team/gadgets", Effect: "forbid",
			Text: `forbid (principal, action == Action::"use", resource == Profile::"` + decisionRead +
				`") when { context.target has repository && context.target.repository == GitHubRepository::"acme/gadgets" };`})
		var limited Report
		if err := compareDecisions(t.Context(), in, decisionSnapshot(t, rows), principals, &limited); err != nil || len(limited.Differences) == 0 {
			t.Fatalf("at tier %s a policy on one of the two repositories makes no difference (%v), so the comparison above could not have shown one", tier, err)
		}
	}
}
