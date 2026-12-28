package policywrite

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyfile"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

// TestARewriteThatMeansTheSameKeepsItsGrants sends a converted profile back in a policy file that
// leaves out the default value, writes the logins in another case and orders its keys otherwise. On
// its own that file is no change. Beside a real change it leaves the profile the fingerprint its live
// grants were decided under, so it ends none of them.
//
// Each half has its control: the same scope put with no file reader to normalize it is a change, and
// a file that names another repository moves the fingerprint.
func TestARewriteThatMeansTheSameKeepsItsGrants(t *testing.T) {
	t.Parallel()
	const (
		stored    = `{"accounts":["acme"],"repositories":["acme/widgets"],"permissions":{"contents":"read","metadata":"read"},"value":"installations"}`
		retyped   = `{"permissions":{"metadata":"read","contents":"read"},"repositories":["ACME/widgets"],"accounts":["Acme"]}`
		noDefault = `{"accounts":["acme"],"repositories":["acme/widgets"],"permissions":{"contents":"read","metadata":"read"}}`
		// servedBefore is the fingerprint the profiles file served the profile with.
		servedBefore = "the-fingerprint-of-the-file"
	)
	kinds := profileKinds(t)
	rows := profileFixture()
	converted := policyrev.ProfileRow{Name: appProfile, Credential: app, GitHub: json.RawMessage(stored), ProxyKind: "github"}
	content, err := policy.ProfileContent(converted, rowIndex(rows).credentials[app].Attributes, kinds, 0)
	if err != nil {
		t.Fatal(err)
	}
	converted.ConvertedDigest, converted.ConvertedContent = servedBefore, content
	rows.Profiles = []policyrev.ProfileRow{converted}
	r := rigWithKinds(t, rows)
	r.signIn(ada)
	file := func(github string) policyfile.File {
		t.Helper()
		sub, err := policyfile.DecodeSubmission(strings.NewReader(`{"format":"` + policyfile.Format + `","via":"api","profiles":[{"name":"` +
			appProfile + `","credential":"` + app + `","proxy_kind":"github","github":` + github + `}]}`))
		if err != nil {
			t.Fatalf("read a policy file holding %s: %v", github, err)
		}
		return sub.File
	}
	fingerprint := func(revision int64) string {
		t.Helper()
		at := rowIndex(r.rowsAt(revision))
		got, err := policy.ProfileFingerprint(at.profiles[appProfile], at.credentials[app].Attributes, kinds, 0)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	for _, same := range []string{stored, noDefault, retyped} {
		_, err := r.service.Propose(t.Context(), ada, "api", file(same))
		if refusal := refusalOf(t, "a rewrite that means the same", err); refusal.Code != "POLICY_NO_CHANGE" {
			t.Errorf("the profile sent back as %s was refused %s %q; want POLICY_NO_CHANGE", same, refusal.Code, refusal.Detail)
		}
	}
	// The control: a rewrite that really moves what the profile reaches must not be refused as no
	// change. A row that no file reader normalized is no control any longer, since reading two
	// files by their meaning makes that one no change as well; this one fails if the comparison
	// called everything the same.
	moved := file(strings.Replace(stored, "acme/widgets", "acme/gadgets", 1))
	if _, err := r.service.Propose(t.Context(), ada, "api", moved); err != nil {
		t.Fatalf("a rewrite that moves the profile to another repository answers %v; want it read as a change", err)
	}
	r.wroteNothing("proposals that were not confirmed")

	beside := file(retyped)
	beside.Policies = []policyfile.Policy{{ID: "team/withheld",
		Text: `forbid (principal, action == Action::"use", resource in Credential::"` + app + `") when { context.withheld };`}}
	head := r.confirm(r.propose(ada, "api", beside))
	if got := fingerprint(head.Revision); got != servedBefore {
		t.Errorf("the rewritten profile's fingerprint is %q; want %q, which its live grants hold", got, servedBefore)
	}
	head = r.confirm(r.propose(ada, "api", file(strings.Replace(stored, "acme/widgets", "acme/gadgets", 1))))
	if got := fingerprint(head.Revision); got == servedBefore {
		t.Error("a profile moved to another repository keeps its fingerprint, so the comparison above could not fail")
	}
}

// TestTheWriteServiceRefusesAWrongName gives the service a profile no file reader has read, with one
// wrong name in its scope or its allow. The service reads the row as a load would, so it refuses each
// by its path and records nothing: no pending change, no revision and no audit row. The control is
// the same profile spelled right, which is recorded as one pending change.
func TestTheWriteServiceRefusesAWrongName(t *testing.T) {
	t.Parallel()
	const scope = `{"accounts":["acme"],"repositories":["acme/widgets"],"permissions":{"contents":"read","metadata":"read"},"value":"installations"}`
	const allow = `[{"method":"GET","pathPrefix":"/repos/acme/widgets"}]`
	rows := profileFixture()
	for i := range rows.Credentials {
		if rows.Credentials[i].Name == app {
			// A profile may narrow its credential with an allow of its own only under this tag.
			rows.Credentials[i].Attributes.Legacy[policy.TagProxyNarrowed] = policy.ProxyNarrowedTrue
		}
	}
	r := rigWithKinds(t, rows)
	r.signIn(ada)
	changes := func() (held int) {
		t.Helper()
		if err := r.st.Pool.QueryRow(t.Context(), `select count(*) from policy_changes`).Scan(&held); err != nil {
			t.Fatal(err)
		}
		return held
	}
	propose := func(github, allow string) error {
		_, err := r.service.Propose(t.Context(), ada, "api", profilePut(policyrev.ProfileRow{
			Name: appProfile, Credential: app, ProxyKind: "github", GitHub: json.RawMessage(github), Allow: json.RawMessage(allow)}))
		return err
	}
	before := changes()
	for _, name := range []struct{ right, wrong, want string }{
		{`"repositories"`, `"repository"`, `unknown field "repository" in github`},
		{`"repositories"`, `"Repositories"`, `unknown field "Repositories" in github`},
		{`"repositories"`, `"repositories":[],"repositories"`, `field "repositories" is written twice in github`},
		{`"pathPrefix"`, `"pathprefix"`, `unknown field "pathprefix" in allow.0`},
		{`"pathPrefix"`, `"pathPrefix":"/","pathPrefix"`, `field "pathPrefix" is written twice in allow.0`},
	} {
		err := propose(strings.Replace(scope, name.right, name.wrong, 1), strings.Replace(allow, name.right, name.wrong, 1))
		refusal := refusalOf(t, "a profile with "+name.wrong, err)
		if len(refusal.Problems) != 1 || !strings.Contains(refusal.Problems[0].Detail, name.want) {
			t.Errorf("a profile with %s was refused %+v; want one problem saying %s", name.wrong, refusal, name.want)
		}
		if now := changes(); now != before {
			t.Fatalf("a profile with %s left %d recorded changes; want the %d of before", name.wrong, now, before)
		}
	}
	r.wroteNothing("profiles with a wrong name")
	if err := propose(scope, allow); err != nil {
		t.Fatalf("the profile spelled right is refused: %v", err)
	}
	if now := changes(); now != before+1 {
		t.Fatalf("the profile spelled right left %d recorded changes; want %d", now, before+1)
	}
}
