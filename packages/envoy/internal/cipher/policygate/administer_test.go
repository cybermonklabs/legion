package policygate

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

// TestAdministerBreadthNamesEachWidePermit requires the breadth refusal to name every permit that
// administers more than its own credential, each with the reason that applies to it, and to leave
// alone the per-credential administer permit the conversion writes. The last case is the control:
// a refusal that named every administer permit would pass the wide cases and fail here.
func TestAdministerBreadthNamesEachWidePermit(t *testing.T) {
	t.Parallel()
	row := func(id, text string) policyrev.PolicyRow {
		return policyrev.PolicyRow{ID: id, Effect: "permit", Text: text}
	}
	for _, tc := range []struct {
		name, text, want string
	}{
		{"no resource", `permit (principal == Person::"ada@example.com", action == Action::"administer", resource);`, administerNoResource},
		{"every principal on one credential", `permit (principal, action == Action::"administer", resource == Credential::"GITHUB_APP");`, administerEveryPrincipal},
		{"the broker", `permit (principal == Person::"ada@example.com", action == Action::"administer", resource == Broker::"cipher");`, "it names the resource Broker::cipher"},
		{"a permit no parser reads", `permit (principal, action == Action::"administer", resource`, "it is a permit no parser reads"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			found := administerBreadth(policyrev.Rows{Policies: []policyrev.PolicyRow{row("wide", tc.text)}})
			if len(found) != 1 || found[0].Case.Profile != "wide" || !strings.HasPrefix(found[0].After, tc.want) {
				t.Fatalf("the breadth refusal answered %+v; want one difference naming wide with %q", found, tc.want)
			}
		})
	}
	t.Run("the owner's own administer permit", func(t *testing.T) {
		t.Parallel()
		owned := `permit (principal == Person::"ada@example.com", action == Action::"administer", resource in Credential::"GITHUB_APP");`
		if found := administerBreadth(policyrev.Rows{Policies: []policyrev.PolicyRow{row("owned", owned)}}); len(found) != 0 {
			t.Fatalf("the breadth refusal named the owner's own permit: %+v", found)
		}
	})
}

// sharedNameProfile is a profile of the App under the App's own name.
const sharedNameProfile = `{"name":"` + decisionApp + `","github":{"accounts":["acme"],"permissions":{"metadata":"read","pull_requests":"read"}}}`

const wrongAdministrator = "outsider@example.invalid"

// administerDecision is the difference of one person whose administer decision on the fixture's App
// is not what the owner table gives them.
func administerDecision(person string, before, after bool) Difference {
	return Difference{Gate: "decisions", Case: Case{Principal: "person:" + person, Credential: decisionApp, Operation: "administer"},
		Before: automaticWord(before), After: automaticWord(after)}
}

// TestTheGateSeesEachHalfOfAWrongOwner: the owner of an App stands in its row and in its administer
// permit. The gate names each that is wrong by itself, on an App whose profile has the App's own name
// as on any other: a wrong row by the table, and a wrong permit by who may then administer the App and
// who no longer may. A wrong row moves no decision, which is why the control hands over both. The
// conversion as it stands is reported for neither.
func TestTheGateSeesEachHalfOfAWrongOwner(t *testing.T) {
	t.Parallel()
	row := Difference{Gate: "decisions", Case: Case{Credential: decisionApp, Variant: "owner"}, Before: decisionOwner, After: wrongAdministrator}
	permit := []Difference{administerDecision(decisionOwner, true, false), administerDecision(wrongAdministrator, false, true)}
	for name, profile := range map[string]string{"a profile of its own name": decisionProfile, "a profile of the App's name": sharedNameProfile} {
		for _, fault := range []struct {
			name        string
			row, permit bool
			want        []Difference
		}{
			{"none", false, false, nil},
			{"the row", true, false, []Difference{row}},
			{"the permit", false, true, permit},
		} {
			t.Run(name+", wrong in "+fault.name, func(t *testing.T) {
				t.Parallel()
				in := decisionFixture(t, decisionOwner, policy.TierAgent, nil, policytest.ProfilesFile(profile))
				rows := decisionRows(t, in)
				if fault.row {
					rows.Credentials[0].Attributes.Owner = wrongAdministrator
				}
				if fault.permit {
					rows.Policies = handOver(rows.Policies, decisionApp, wrongAdministrator)
				}
				var principals []policy.Requester
				for _, person := range []string{decisionOwner, wrongAdministrator} {
					principals = append(principals, policy.Requester{Operator: person, Holder: "person:" + person, Person: true})
				}
				report := Report{Sources: map[string]Count{}}
				credentials := map[string]policyrev.CredentialAttributes{decisionApp: rows.Credentials[0].Attributes}
				if err := compareAuthorityDecisions(t.Context(), in, decisionSnapshot(t, rows), principals, credentials, &report); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(report.Differences, fault.want) {
					t.Fatalf("the gate reports %+v; want %+v", report.Differences, fault.want)
				}
			})
		}
	}
}

// TestTheWrongOwnerControlMovesADecision: the control that hands an App to an outsider is caught on
// the deployment's own conversion, whatever the App's profile is called and whether a person or a group
// owns it, with no principal read from anywhere else. It is caught by the outsider who may now
// administer the App, and not by the two owners' names alone.
func TestTheWrongOwnerControlMovesADecision(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, owner, profile string }{
		{"a profile of its own name", decisionOwner, decisionProfile},
		{"a profile of the App's name", decisionOwner, sharedNameProfile},
		{"a profile of the App's name, owned by a group", "group:" + decisionGroup, sharedNameProfile},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			in := decisionFixture(t, row.owner, policy.TierAgent, nil, policytest.ProfilesFile(row.profile))
			controls, err := administerControls(t.Context(), in, decisionRows(t, in), nil, wrongAdministrator, nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, control := range controls {
				if !control.Caught || control.Fixture {
					t.Errorf("control %s was not caught on the deployment's own conversion: %+v", control.Name, control)
				}
			}
			handed := controls[len(controls)-1]
			if gained := administerDecision(wrongAdministrator, false, true); !slices.ContainsFunc(handed.Differences, func(d Difference) bool { return reflect.DeepEqual(d, gained) }) {
				t.Errorf("control %s reports %+v; want the outsider who may administer the App: %+v", handed.Name, handed.Differences, gained)
			}
		})
	}
}
