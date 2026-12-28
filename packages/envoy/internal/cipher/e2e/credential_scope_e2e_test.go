package e2e

import (
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policyfile"
)

// idScope is the one policy TestACredentialPolicyCoversItsSiblingProfiles adds, whose scope alone it
// changes.
const idScope = "widgets/one-scope"

// newDecision is the one decision recorded since before was read. This rig's clock stands still, so the
// records share their time and their order says nothing: the new one is the one that was not there.
func (r *policyRig) newDecision(t *testing.T, what string, before []decisionRow) decisionRow {
	t.Helper()
	var added []decisionRow
	for _, row := range r.decisions(t) {
		if !slices.ContainsFunc(before, func(held decisionRow) bool { return reflect.DeepEqual(held, row) }) {
			added = append(added, row)
		}
	}
	if len(added) != 1 {
		t.Fatalf("%s added the decision records %+v; want one", what, added)
	}
	return added[0]
}

// TestACredentialPolicyCoversItsSiblingProfiles: a policy on a credential decides the requests of each
// profile of that credential, through the profile's Cedar parent, and those of no other profile.
//
// P and P2 are siblings: both name the source A, no allow row narrows either, and one repository read is
// sent under each. So the scope of the one policy added is all that can tell their answers apart. A forbid
// on P refuses P and leaves P2, and the same forbid on Credential A refuses both. Q is of another App.
//
// P3 is no sibling of theirs. Its source is a credential of its own, which shares only A's App identity, so
// it is the control for a separate source: one GraphQL query, which its allow rows admit, is refused under P
// and P2 by the forbid on A and is served under P3.
//
// Its control is the mutant e2e-profile-without-its-parent.
func TestACredentialPolicyCoversItsSiblingProfiles(t *testing.T) {
	t.Parallel()
	r := newPolicyRig(t, policyRigOptions{})
	set := r.Policy.Get()
	for profile, source := range map[string]string{profileP: appA, profileP2: appA, profileP3: appNarrow, profileQ: appB} {
		if served := set.Secrets[profile]; served.Profile == nil || served.Profile.Source != source {
			t.Fatalf("%s is served as %+v; this test rests on its source being %s", profile, served.Profile, source)
		}
	}

	s := r.enrol(t, policyOwner)
	profiles := []string{profileP, profileP2, profileP3, profileQ}
	grantID, password, _, slots := r.under(t, s, profiles...)

	read := proxyCall{method: http.MethodGet, path: readWidgets}
	query := proxyCall{method: http.MethodPost, path: graphQLPath, body: singleQueryDocument,
		headers: map[string]string{"Cipher-Repository": widgets}}
	// send makes call under profile and requires it served, or refused by the added policy and nothing else.
	send := func(when, profile string, call proxyCall, refused bool) {
		t.Helper()
		what := call.method + " " + call.path + " under " + profile + ", " + when
		sent, recorded := len(r.Stand.Calls()), r.decisions(t)
		status, body := r.through(t, password, placeholder(t, slots, profile), call)
		row, reached := r.newDecision(t, what, recorded), r.requestsSince(t, sent)
		if row.Profile != profile || row.Allowed == refused || !slices.Equal(row.Repositories, []string{widgets}) {
			t.Fatalf("%s is recorded as %+v; want allowed=%t for %s alone", what, row, !refused, widgets)
		}
		if refused {
			if answer := requireRefused(t, what, status, body, "forbid"); !slices.Equal(answer.Policies, []string{idScope}) {
				t.Fatalf("%s is refused by %v; want %s alone", what, answer.Policies, idScope)
			}
			if len(reached) != 0 {
				t.Fatalf("%s was refused and reached GitHub: %+v", what, reached)
			}
			return
		}
		if status != http.StatusOK || len(reached) != 1 || !reached[0].Minted {
			t.Fatalf("%s = %d with %d calls at GitHub; want 200 from one, with a minted token: %s", what, status, len(reached), body)
		}
	}
	forbid := func(resource string) {
		t.Helper()
		r.addPolicies(t, policyfile.Policy{ID: idScope, Text: `forbid (principal, action == Action::"use", ` + resource + `) ` +
			`when { context.target has repository && context.target.repository == GitHubRepository::"` + widgets + `" };`})
	}

	const before = "before the policy"
	for _, profile := range []string{profileP, profileP2, profileQ} {
		send(before, profile, read, false)
	}
	for _, profile := range []string{profileP, profileP2, profileP3} {
		send(before, profile, query, false)
	}

	const onProfile = "with the forbid on P"
	forbid(`resource == Profile::"` + profileP + `"`)
	send(onProfile, profileP, read, true)
	send(onProfile, profileP2, read, false)

	const onCredential = "with the same forbid on the credential of P and P2"
	forbid(`resource in Credential::"` + appA + `"`)
	send(onCredential, profileP, read, true)
	send(onCredential, profileP2, read, true)
	send(onCredential, profileQ, read, false)
	send(onCredential, profileP, query, true)
	send(onCredential, profileP2, query, true)
	send(onCredential, profileP3, query, false)

	for _, profile := range profiles {
		r.requireGrantReleases(t, s, grantID, profile)
	}
}
