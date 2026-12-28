package e2e

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyfile"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	// withheldOld is a superseded App, and also the name of a profile of repairApp, which took its place.
	withheldOld = "WITHHELD_OLD_APP"
	// withheldRead is withheldOld's own profile.
	withheldRead = "WITHHELD_OLD_READ"
	// dottedFirst and dottedSecond are two dotted Apps. dottedFirst is also the name of an entry of the
	// profiles file, which reads dottedSecond and which the load refuses by its name.
	dottedFirst, dottedSecond = "github.first", "github.second"
)

// newSupersededRig is a broker with withheldOld and withheldRead. The conversion moves repairApp alone,
// with its profile named withheldOld. The App of that name is stored afterwards, and its owner writes its
// row and its profile, so no comparison of a conversion ever saw the two together. Ada owns both Apps, and
// a session of hers gets either name at once.
func newSupersededRig(t *testing.T) *policyRig {
	t.Helper()
	entry := func(name string) string {
		return `{"name": "` + name + `", "source": "` + repairApp + `", "github": {"value": "token", "accounts": ["` + standAccount + `"], ` +
			`"permissions": {"contents": "read", "metadata": "read"}}}`
	}
	r := newPolicyRig(t, repairOptions(policytest.KindsFileOf("["+repairKeptKind+"]", entry(repairBare), entry(withheldOld))))

	key := policytest.TypeSecret(withheldOld, policyOwner, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp))
	key.Tags[policy.TagGitHubOwners], key.Tags[policy.TagSupersededBy] = standAccount, repairApp
	r.Secrets.Put(key)
	profile := r.repairRow(t, repairBare)
	profile.Name, profile.Credential = withheldRead, withheldOld
	use := func(id, condition string) policyfile.Policy {
		return policyfile.Policy{ID: "withheld/" + id, Text: `permit (principal in Person::"` + policyOwner + `", action == Action::"use", resource == Profile::"` +
			withheldRead + `") when { ` + condition + ` };`}
	}
	// The App before its profile: a person administers an App from the revision that holds its row.
	r.proposeAndConfirm(t, "the superseded App", policyOwner, policyfile.File{Format: policyfile.Format, Credentials: []policyrev.CredentialRow{{
		Name: withheldOld, Attributes: policyrev.CredentialAttributes{Owner: policyOwner, Tier: policy.TierAgent, Accounts: []string{standAccount}},
	}}})
	r.proposeAndConfirm(t, "the superseded App's own profile", policyOwner, policyfile.File{
		Format: policyfile.Format, Profiles: []policyrev.ProfileRow{profile},
		Policies: []policyfile.Policy{use("automatic", `context.decision == "automatic" && !context.withheld`), use("person", `context.decision == "person"`)},
	})
	for _, name := range []string{withheldRead, withheldOld} {
		r.requireHandsOut(t, "with nothing withheld", r.enrol(t, policyOwner), name)
	}
	return r
}

// TestAWithheldProfileOfASupersededAppIsNotGrantedAtOnce: Ada revokes a session's grant of one of the two
// names, which withholds that name from the session. Its next request for the name waits for a person, and
// one for the other name, of the other App, is still granted at once.
//
// Its control is the mutant e2e-superseded-app-ignores-the-withhold.
func TestAWithheldProfileOfASupersededAppIsNotGrantedAtOnce(t *testing.T) {
	t.Parallel()
	r := newSupersededRig(t)
	for withheld, other := range map[string]string{withheldRead: withheldOld, withheldOld: withheldRead} {
		t.Run("withholding "+withheld, func(t *testing.T) {
			s := r.enrol(t, policyOwner)
			status, body := r.send(t, http.MethodPost, "/v1/grants/"+r.grant(t, s, withheld)+"/revoke-by-approver",
				map[string]string{"Authorization": "Bearer " + r.uiToken}, map[string]any{"approver": policyOwner})
			if status != http.StatusOK {
				t.Fatalf("the revoke of the session's grant of %s answered %d %s", withheld, status, body)
			}
			if answer := r.ask(t, s, withheld); answer.State != "pending" || answer.decisionOf(withheld) != policy.Approval {
				t.Errorf("the withheld %s is answered %+v; want it to wait for a person", withheld, answer)
			}
			r.requireHandsOut(t, "beside the withheld "+withheld, s, other)
		})
	}
}

// TestAWithheldProfileOfASupersededAppIsNotReleased: three sessions each hold a grant of withheldRead that
// no person approved, and the policy then changes, so each release decides again. The one that the profile
// is withheld from gets no token, and none is asked of GitHub. The one with nothing withheld gets its
// token, and so does the one that repairApp's profile is withheld from.
//
// The withheld names are written directly: a revoke that withholds a name also ends the session's grant.
//
// Its control is the mutant e2e-superseded-app-ignores-the-withhold.
func TestAWithheldProfileOfASupersededAppIsNotReleased(t *testing.T) {
	t.Parallel()
	r := newSupersededRig(t)
	grants := []struct {
		withheld string
		released bool
		session  session
		id       string
	}{{withheld: "", released: true}, {withheld: withheldRead}, {withheld: withheldOld, released: true}}
	for i := range grants {
		g := &grants[i]
		g.session = r.enrol(t, policyOwner)
		g.id = r.grant(t, g.session, withheldRead)
		if g.withheld == "" {
			continue
		}
		if _, err := r.Store.Pool.Exec(testwait.Context(t), `insert into withheld_secrets (enrollment_id, name) values ($1,$2)`, g.session.enrollmentID, g.withheld); err != nil {
			t.Fatalf("withhold %s: %v", g.withheld, err)
		}
	}
	r.proposeAndConfirm(t, "a policy of another profile", policyOwner, policyFile("withheld/another",
		`permit (principal in Person::"`+policyMember+`", action == Action::"use", resource == Profile::"`+repairBare+`") when { context.decision == "automatic" };`))
	for _, g := range grants {
		from := r.mark()
		status, body := r.releaseOf(t, g.session, g.id)
		if g.released {
			if status != http.StatusOK || !holdsStandToken(body) {
				t.Errorf("with %q withheld, the release of %s answered %d %s and holds a token: %t; want one", g.withheld, withheldRead, status, cipherCode(body), holdsStandToken(body))
			}
			continue
		}
		if status != http.StatusForbidden || cipherCode(body) != "GRANT_NOT_LIVE" || holdsStandToken(body) {
			t.Errorf("the release of the withheld %s answered %d %s and holds a token: %t; want 403 GRANT_NOT_LIVE and none", withheldRead, status, cipherCode(body), holdsStandToken(body))
		}
		r.requireNoTokenRequestSince(t, "the release of the withheld "+withheldRead, from)
	}
}

// TestAWithheldDottedAppIsNotTheEntryOfItsName: Ada owns two dotted Apps, and an entry of the profiles file
// has the name of the first and reads the second. The load refuses that entry, so the name goes on meaning
// the App. With either App withheld from a session, its access word waits for a person, a grant of it from
// before is not released once the policy has changed, and no token is asked of GitHub. The other App's
// access word is still granted and released at once, in the same session.
//
// The comparison that a conversion must pass asks this too. The rig's passes everything (passGate), so a
// row that should not be there is met by the release and not by the comparison. The withheld names are
// written directly, as in the test above.
//
// Its control is the mutant e2e-refused-entry-gets-a-row.
func TestAWithheldDottedAppIsNotTheEntryOfItsName(t *testing.T) {
	t.Parallel()
	app := func(name string) memory.Secret {
		secret := policytest.TypeSecret(name, policyOwner, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp))
		secret.Tags[policy.TagGitHubOwners] = standAccount
		return secret
	}
	r := newPolicyRig(t, policyRigOptions{
		noApps: true, passGate: true, secrets: []memory.Secret{app(dottedFirst), app(dottedSecond)},
		owners: map[string]string{dottedFirst: policyOwner, dottedSecond: policyOwner},
		profilesFile: policytest.Declaring(policytest.ProfilesFile(`{"name": "`+dottedFirst+`", "source": "`+dottedSecond+`", "github": {"accounts": ["`+
			standAccount+`"], "permissions": {"metadata": "read"}}}`), "first", "second"),
	})
	withhold := func(s session, name string) {
		t.Helper()
		if _, err := r.Store.Pool.Exec(testwait.Context(t), `insert into withheld_secrets (enrollment_id, name) values ($1,$2)`, s.enrollmentID, name); err != nil {
			t.Fatalf("withhold %s: %v", name, err)
		}
	}

	rows := []struct {
		withheld, other string
		session         session
		held, beside    string // the grants, from before the withholding, of the two Apps' words
	}{{withheld: dottedFirst, other: dottedSecond}, {withheld: dottedSecond, other: dottedFirst}}
	for i := range rows {
		row := &rows[i]
		row.session = r.enrol(t, policyOwner)
		row.held, row.beside = r.grant(t, row.session, row.withheld+".read"), r.grant(t, row.session, row.other+".read")
		withhold(row.session, row.withheld)
	}

	r.proposeAndConfirm(t, "a policy of another profile", policyOwner, policyFile("withheld/another",
		`permit (principal in Person::"`+policyMember+`", action == Action::"use", resource == Profile::"`+dottedFirst+`.push") when { context.decision == "automatic" };`))
	for _, row := range rows {
		from := r.mark()
		status, body := r.releaseOf(t, row.session, row.held)
		if status != http.StatusForbidden || cipherCode(body) != "GRANT_NOT_LIVE" || holdsStandToken(body) {
			t.Errorf("with %s withheld, the release of its access word answered %d %s and holds a token: %t; want 403 GRANT_NOT_LIVE and none", row.withheld, status, cipherCode(body), holdsStandToken(body))
		}
		r.requireNoTokenRequestSince(t, "the release of the withheld "+row.withheld, from)
		if status, body = r.releaseOf(t, row.session, row.beside); status != http.StatusOK || !holdsStandToken(body) {
			t.Errorf("with %s withheld, the release of the access word of %s answered %d %s and holds a token: %t; want one", row.withheld, row.other, status, cipherCode(body), holdsStandToken(body))
		}
	}
	// Asked last, so that a row that should not be there is met by the releases above first.
	for _, row := range rows {
		asking := r.enrol(t, policyOwner)
		withhold(asking, row.withheld)
		if answer := r.ask(t, asking, row.withheld+".read"); answer.State != "pending" || answer.decisionOf(row.withheld+".read") != policy.Approval {
			t.Errorf("with %s withheld, its access word is answered %+v; want it to wait for a person", row.withheld, answer)
		}
		r.requireHandsOut(t, "beside the withheld "+row.withheld, asking, row.other+".read")
	}
}
