package policytest

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

// Permits reports whether the policy row permits anything, read from the Cedar text the store
// holds (cedarpolicy.Policy.Effect) and not from the row's effect column, which is a copy of it.
// It is how e2e/request_decision_e2e_test.go reads an effect, and the text is what Cedar
// enforces.
func Permits(t testing.TB, row policyrev.PolicyRow) bool {
	t.Helper()
	parsed, err := cedarpolicy.ParsePolicy(row.ID, row.Text)
	if err != nil {
		t.Fatalf("the policy %s does not parse: %v", row.ID, err)
	}
	return parsed.Effect() == "permit"
}

// WithheldUseHolds requires that the rows a conversion of no GitHub App leaves do the one thing
// they are for, and nothing else. rows is what that revision holds; name and owner are a
// credential no such conversion could have written; and r is the requester the decisions are made
// for, which must name a principal the entity builder accepts — a person is
// policy.Requester{Person: true, Operator: "ada@example.com"}.
//
// What it holds:
//
//   - the protection works: a use of name that a permit allows is refused while the requester
//     withholds that name, and allowed while it does not;
//   - the control is that same decision with the conversion's own rows absent, under which the
//     withheld use is allowed, so the refusal above is theirs and not the permit's;
//   - nothing unrelated was written: the conversion's rows carry no credential, no profile, and
//     no policy whose own text permits anything (Permits).
//
// The credential row and the permit are this function's, because an empty conversion leaves
// nothing that allows anybody anything and there would otherwise be nothing for a refusal to
// refuse. **The permit names no condition on context.withheld**: one that did would refuse on
// both sides of the comparison, and the test would show nothing.
//
// It names no row id and no number of rows. What a conversion writes to hold a withheld name back
// is the converter's to say, and a test that pinned the name or the count would fail for a
// rewording that changes no decision.
func WithheldUseHolds(t testing.TB, rows policyrev.Rows, name, owner string, r policy.Requester) {
	t.Helper()
	if len(rows.Credentials) != 0 || len(rows.Profiles) != 0 {
		t.Fatalf("a conversion that moved no GitHub App wrote %d credential and %d profile rows; it moves nothing, so it writes neither",
			len(rows.Credentials), len(rows.Profiles))
	}
	for _, row := range rows.Policies {
		if Permits(t, row) {
			t.Fatalf("a conversion that moved no GitHub App wrote the policy %s, whose text permits: %q. Such a conversion holds names back and gives none away", row.ID, row.Text)
		}
	}
	add := policyrev.Rows{
		Credentials: []policyrev.CredentialRow{{Name: name, Attributes: policyrev.CredentialAttributes{
			Kind: policy.TypeGitHubApp, Owner: owner, Tier: policy.TierAgent,
		}}},
		Policies: []policyrev.PolicyRow{{
			ID: "policytest/" + name + "/use", Effect: "permit", Credentials: []string{name},
			Text: `permit (principal, action == Action::"use", resource == Credential::"` + name + `") when { context.decision == "automatic" };`,
		}},
	}
	withheld, open := r, r
	withheld.Withheld, open.Withheld = []string{name}, nil
	lifetime := policy.Lifetime{Seconds: 600}

	served := snapshotOf(t, "the converted revision with a permit of "+name, rows, add)
	if d, err := served.Decide(policy.ActionUse, name, open, lifetime, policy.Target{}, false, nil); err != nil || d.Outcome != policy.Automatic {
		t.Fatalf("a use of %s that nothing withholds = %+v, %v; want it allowed, or the refusal below is of the permit and not of the withholding", name, d, err)
	}
	if d, err := served.Decide(policy.ActionUse, name, withheld, lifetime, policy.Target{}, false, nil); err != nil || d.Outcome == policy.Automatic {
		t.Fatalf("a use of %s withheld from this session = %+v, %v; want it refused: what such a conversion writes is there to hold a withheld name back", name, d, err)
	}
	bare := snapshotOf(t, "the control, the same permit with none of the conversion's rows", policyrev.Rows{}, add)
	if d, err := bare.Decide(policy.ActionUse, name, withheld, lifetime, policy.Target{}, false, nil); err != nil || d.Outcome != policy.Automatic {
		t.Fatalf("the control, which holds the permit and none of the conversion's rows, refused the withheld use of %s (%+v, %v); it must allow it, or the refusal above proves nothing about those rows", name, d, err)
	}
}

// snapshotOf compiles rows with add over them, as a revision holding both is compiled.
func snapshotOf(t testing.TB, what string, rows, add policyrev.Rows) *cedarpolicy.Snapshot {
	t.Helper()
	both := policyrev.Rows{
		Credentials: append(append([]policyrev.CredentialRow{}, rows.Credentials...), add.Credentials...),
		Profiles:    append(append([]policyrev.ProfileRow{}, rows.Profiles...), add.Profiles...),
		Policies:    append(append([]policyrev.PolicyRow{}, rows.Policies...), add.Policies...),
	}
	snapshot, err := cedarpolicy.NewSnapshot(1, both)
	if err != nil {
		t.Fatalf("compile %s: %v", what, err)
	}
	return snapshot
}
