package e2e

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
)

// oneAppFile is one App behind three profiles: P, P2 and P3 are all profiles of A, beside B's Q, in a file
// that declares no kinds. Each profile has a proxy block of its own, and P3's block alone holds an allow,
// which admits one GraphQL query. The allow is the block's and not the profile's: a profile's own allow
// needs a source of its own (TestNarrowedProfileOnItsOwnSource holds both refused shapes).
func oneAppFile(t *testing.T) string {
	t.Helper()
	var file struct {
		Profiles []map[string]json.RawMessage `json:"profiles"`
	}
	if err := json.Unmarshal([]byte(inlineProfilesFile(t, profilePEntry, profileP2Entry, profileP3OfA, profileQEntry)), &file); err != nil {
		t.Fatalf("read the fixture's profiles file: %v", err)
	}
	var moved []string
	for _, profile := range file.Profiles {
		allow, held := profile["allow"]
		if !held {
			continue
		}
		var name string
		if err := json.Unmarshal(profile["name"], &name); err != nil {
			t.Fatalf("a fixture profile's name is no JSON string: %v", err)
		}
		delete(profile, "allow")
		profile["proxy"] = json.RawMessage(strings.TrimSuffix(policyBlock, "}") + `, "allow": ` + string(allow) + `}`)
		moved = append(moved, name)
	}
	if len(moved) != 1 || moved[0] != profileP3 {
		t.Fatalf("the fixture profiles that hold an allow are %v; want %s alone", moved, profileP3)
	}
	encoded, err := json.Marshal(file)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

// TestOneAppsProfilesDifferInTheirGraphQLRule: P, P2 and P3 are profiles of one App, and P3 alone restricts
// GraphQL. One document of two operations, with an operationName, is forwarded under P and P2 and refused
// under P3 by the proxy's own check of GraphQL operations, before any decision. A single query is served
// under P3, so the refusal is of the document and not of the profile. P3's allow reaches the proxy only
// through its row's own kind, which the converter writes as ProfileRow.PrivateKind.
//
// Its control is the same broker without that one check, which forwards the refused document under P3.
func TestOneAppsProfilesDifferInTheirGraphQLRule(t *testing.T) {
	t.Parallel()
	// under is a broker on oneAppFile, with one grant of all four profiles. A is read from each broker's
	// own store, since the file's shape rests on A carrying neither proxy tag.
	under := func(o policyRigOptions) (r *policyRig, s session, grantID, password string, slots map[string]map[string]string) {
		t.Helper()
		o.inline, o.profilesFile = true, oneAppFile(t)
		r = newPolicyRig(t, o)
		stored, held := r.Secrets.Get(policytest.ID(appA))
		if !held {
			t.Fatalf("the broker's store holds no %s", policytest.ID(appA))
		}
		for _, tag := range []string{policy.TagProxy, policy.TagProxyNarrowed} {
			if value, tagged := stored.Tags[tag]; tagged {
				t.Fatalf("%s carries the tag %s=%s; this test is of an App with neither", appA, tag, value)
			}
		}
		set := r.Policy.Get()
		for profile, source := range map[string]string{profileP: appA, profileP2: appA, profileP3: appA, profileQ: appB} {
			if served, held := set.Secrets[profile]; !held || served.Profile == nil || served.Profile.Source != source {
				t.Fatalf("%s is served %t as %+v, refused %+v; want it served from %s", profile, held, served, set.Refused["profile:"+profile], source)
			}
		}
		s = r.enrol(t, policyOwner)
		grantID, password, _, slots = r.under(t, s, profileP, profileP2, profileP3, profileQ)
		return r, s, grantID, password, slots
	}
	document := func(body string) proxyCall {
		return proxyCall{method: http.MethodPost, path: graphQLPath, body: body, headers: map[string]string{"Cipher-Repository": widgets}}
	}
	// forwarded requires call under profile to reach GitHub once, with a minted token and one decision.
	forwarded := func(r *policyRig, what, password string, slots map[string]map[string]string, profile string, call proxyCall) {
		t.Helper()
		sent, recorded := len(r.Stand.Calls()), r.decisions(t)
		status, body := r.through(t, password, placeholder(t, slots, profile), call)
		reached := r.requestsSince(t, sent)
		if status != http.StatusOK || len(reached) != 1 || !reached[0].Minted {
			t.Fatalf("%s under %s = %d with %d calls at GitHub; want 200 from one, with a minted token: %s", what, profile, status, len(reached), body)
		}
		if row := r.newDecision(t, what+" under "+profile, recorded); row.Profile != profile || !row.Allowed {
			t.Fatalf("%s under %s is recorded as %+v; want it allowed for that profile", what, profile, row)
		}
	}

	r, s, grantID, password, slots := under(policyRigOptions{})
	const named = "the document of two operations with an operationName"
	forwarded(r, named, password, slots, profileP, document(namedOperationDocument))
	forwarded(r, named, password, slots, profileP2, document(namedOperationDocument))

	sent, recorded := len(r.Stand.Calls()), len(r.decisions(t))
	status, body := r.through(t, password, placeholder(t, slots, profileP3), document(namedOperationDocument))
	if status != http.StatusForbidden || !proxyRefusal(body) || !strings.Contains(string(body), "its document holds 2 operations") {
		t.Fatalf("%s under %s = %d: %s; want the proxy's own 403 for a document of 2 operations", named, profileP3, status, body)
	}
	if reached := r.requestsSince(t, sent); len(reached) != 0 {
		t.Fatalf("the document refused under %s reached GitHub: %+v", profileP3, reached)
	}
	if now := len(r.decisions(t)); now != recorded {
		t.Fatalf("the document refused under %s made %d decision records; the proxy answers before any decision", profileP3, now-recorded)
	}
	forwarded(r, "the document of one query", password, slots, profileP3, document(singleQueryDocument))
	for _, profile := range []string{profileP, profileP2, profileP3, profileQ} {
		r.requireGrantReleases(t, s, grantID, profile)
	}

	c, _, _, controlPassword, controlSlots := under(policyRigOptions{skipOperationCheck: true})
	forwarded(c, named+", with the check of GraphQL operations off,", controlPassword, controlSlots, profileP3, document(namedOperationDocument))
}
