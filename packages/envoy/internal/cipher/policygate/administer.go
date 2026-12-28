package policygate

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

// administerBreadthSource is the count of permits the breadth check read. A run that read none
// says so, rather than reporting no wide permit because it looked at nothing.
const administerBreadthSource = "administer breadth cases"

// administerBreadth reports every permit of the converted set that would let a person administer
// more than the credentials and profiles it names: one that names no resource, one that names a
// resource type rather than a resource — Broker and TrustRules among them — and one no parser
// reads, since a permit nobody can read might administer anything. It reads the parsed policy
// and never its text.
//
// It is read from the policy and not from the schema on purpose. The schema refuses Broker and
// TrustRules for administer, and a gate that trusted the schema for this would prove nothing about
// a build whose schema changed: the refusal has to stand on the converted policies themselves (no
// person administers Cipher as a whole).
func administerBreadth(rows policyrev.Rows) []Difference {
	wide := make([]Difference, 0)
	for _, row := range rows.Policies {
		if row.Effect != "permit" {
			continue
		}
		parsed, err := cedarpolicy.ParsePolicyUnchecked(row.ID, row.Text)
		if err != nil {
			// A permit nobody can read might administer anything, so the gate reports it rather
			// than reading its words: there is no parsed form to be sure from.
			wide = append(wide, administerDifference(row.ID, "it is a permit no parser reads: "+err.Error()))
			continue
		}
		action := parsed.ActionScope()
		if action != "administer" && action != "" {
			continue
		}
		switch entityType, id := parsed.ResourceScope(); entityType {
		case "Credential", "Profile":
			// A permit that names its resource and no principal lets every person administer it,
			// which is as wide as naming no resource.
			if !parsed.NamesPrincipals() {
				wide = append(wide, administerDifference(row.ID, administerEveryPrincipal+" "+entityType+"::"+id))
			}
		case "":
			wide = append(wide, administerDifference(row.ID, administerNoResource))
		default:
			wide = append(wide, administerDifference(row.ID, "it names the resource "+entityType+"::"+id))
		}
	}
	return wide
}

func administerDifference(id, why string) Difference {
	return Difference{Gate: "decisions", Case: Case{Operation: "administer", Variant: "breadth", Profile: id},
		Before: "no person administers the broker", After: why}
}

// The reasons the breadth refusal gives, named so that a control requires the one it injects and
// is not caught by another.
const (
	administerNoResource     = "it names no resource, so it administers every credential and profile"
	administerEveryPrincipal = "it names no principal, so every person administers"
)

// administerOwnerUnknown says why the owner of a converted credential cannot be compared: an owner
// the table leaves empty names nobody to administer it, and a group whose read is not fresh leaves
// the comparison unable to say whether its members administer it. Either is UNKNOWN, never a pass:
// the per-credential comparison below would otherwise find the legacy and the converted side both
// refusing and call that equivalence.
func administerOwnerUnknown(groups record.Groups, name, owner string) string {
	switch {
	case strings.TrimSpace(owner) == "":
		return "administer owner of " + name + " is empty, so no person administers it"
	case policy.ValidGroupOwner(owner):
		if _, _, fresh, ok := record.GroupStanding(groups, owner, ""); !ok || !fresh {
			return "administer owner of " + name + " is the group " + owner + ", whose membership this run could not read"
		}
	}
	return ""
}

// administerControls are the two faults the gate injects into the converted set itself, so they
// run on a deployment's own conversion and not only on a fixture: a permit that administers
// everything, which the breadth refusal must name, and a credential handed to the wrong owner,
// which the per-credential comparison must name. A deployment whose conversion holds no credential
// gives either fault no case to land on, so the controls fall back to the witness the other
// controls use and say Fixture, as those do.
func administerControls(ctx context.Context, in Inputs, rows policyrev.Rows, principals []policy.Requester, wrongOwner string,
	witness func() (Inputs, policyrev.Rows, []policy.Requester, error)) ([]ControlResult, error) {
	fixture := false
	if administerControlCredential(rows) == "" {
		witnessIn, witnessRows, witnessPrincipals, err := witness()
		if err != nil {
			return nil, fmt.Errorf("control administer-everything witness: %w", err)
		}
		in, rows, principals, fixture = witnessIn, witnessRows, witnessPrincipals, true
	}
	const everythingID = "policy-gate-control/administer-everything"
	everything := ControlResult{Name: "administer-everything", Fixture: fixture}
	widened := rows
	widened.Policies = append(append([]policyrev.PolicyRow{}, rows.Policies...), policyrev.PolicyRow{
		ID: everythingID, Effect: "permit", Text: `permit (principal, action == Action::"administer", resource);`,
	})
	everything.Differences = administerBreadth(widened)
	for _, d := range everything.Differences {
		// The reason matters: a parse failure or another rule would catch this permit too, and
		// then the control would pass while the rule it was written for was gone.
		if d.Case.Profile == everythingID && d.After == administerNoResource {
			everything.Caught = true
		}
	}
	handed := ControlResult{Name: "administer-wrong-owner", Fixture: fixture}
	if name := administerControlCredential(rows); name != "" {
		mutated := rows
		mutated.Credentials = append([]policyrev.CredentialRow{}, rows.Credentials...)
		for i := range mutated.Credentials {
			if mutated.Credentials[i].Name == name {
				mutated.Credentials[i].Attributes.Owner = wrongOwner
				break
			}
		}
		mutated.Policies = handOver(rows.Policies, name, wrongOwner)
		snapshot, err := cedarpolicy.NewSnapshot(in.Revision, mutated)
		if err != nil {
			return nil, fmt.Errorf("control administer-wrong-owner: %w", err)
		}
		scratch := Report{Sources: map[string]Count{}}
		credentials := make(map[string]policyrev.CredentialAttributes, len(mutated.Credentials))
		for _, row := range mutated.Credentials {
			credentials[row.Name] = row.Attributes
		}
		// The two people the fault moves the credential between must be among the principals, or no
		// decision can move and the control would report a fault nobody could have seen. A group's
		// members may not be, and then it is the new owner's decision that moves.
		principals = withOwnerPrincipal(withOwnerPrincipal(principals, rows, name), mutated, name)
		if err := compareAuthorityDecisions(ctx, in, snapshot, principals, credentials, &scratch); err != nil {
			return nil, fmt.Errorf("control administer-wrong-owner: %w", err)
		}
		handed.Differences = scratch.Differences
		owner, decided := false, false
		for _, d := range scratch.Differences {
			if d.Case.Credential != name {
				continue
			}
			if d.Case.Variant == "owner" {
				owner = true
			}
			if d.Case.Operation == "administer" {
				decided = true
			}
		}
		// Both: the owner row alone is a string comparison of the table against the row, which
		// would be reported even if no decision had moved.
		handed.Caught = owner && decided
	}
	return []ControlResult{everything, handed}, nil
}

// handOver is policies with the permit to administer credential given to owner, as a conversion that
// took owner for the credential's owner writes it. The decision reads that permit and never the
// owner in the credential's row, so a fault in the row alone moves no decision.
func handOver(policies []policyrev.PolicyRow, credential, owner string) []policyrev.PolicyRow {
	handed := slices.Clone(policies)
	for i, row := range handed {
		parsed, err := cedarpolicy.ParsePolicyUnchecked(row.ID, row.Text)
		if err != nil || row.Effect != "permit" || parsed.ActionScope() != "administer" {
			continue
		}
		if entityType, id := parsed.ResourceScope(); entityType == "Credential" && id == credential {
			handed[i].Text = `permit (principal in Person::` + strconv.Quote(owner) + `, action == Action::"administer", resource == Credential::` +
				strconv.Quote(credential) + `) when { ` + automaticCondition + ` };`
		}
	}
	return handed
}

// withOwnerPrincipal adds the person who owns credential to principals where no principal of that
// person is there already.
func withOwnerPrincipal(principals []policy.Requester, rows policyrev.Rows, credential string) []policy.Requester {
	owner := ""
	for _, row := range rows.Credentials {
		if row.Name == credential {
			owner = record.CanonicalLogin(strings.TrimSpace(row.Attributes.Owner))
		}
	}
	if owner == "" || !policy.ValidPersonOwner(owner) {
		return principals
	}
	for _, r := range principals {
		if r.Person && record.CanonicalLogin(r.Operator) == owner {
			return principals
		}
	}
	return append(slices.Clone(principals), policy.Requester{Operator: owner, Holder: "person:" + owner, Person: true})
}

// administerControlCredential is the credential the wrong-owner control hands over: the first the
// owner table names a person or a group for, since one the table leaves unowned is UNKNOWN before
// any fault is injected.
func administerControlCredential(rows policyrev.Rows) string {
	for _, row := range rows.Credentials {
		owner := row.Attributes.Owner
		if owner != controlPerson && (policy.ValidPersonOwner(owner) || policy.ValidGroupOwner(owner)) {
			return row.Name
		}
	}
	return ""
}
