package e2e

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyfile"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	// capabilityOwn is a name this deployment's own profiles file reserves with a dpop block, beside the
	// one Cipher reserves in every deployment.
	capabilityOwn = "REPAIR_CAPABILITY"
	// capabilityNext is the next name to that one, and no capability's.
	capabilityNext = oauthwire.AirlockResultsName + "S"

	capabilityUse           = "capability/use"
	reasonProfileNameMinted = "profile-name-minted"
)

// capabilityFile is a profiles file of two capabilities and of repairBare, whose grant hands the session
// a token of repairApp.
func capabilityFile() string {
	capability := func(name string) string {
		return `{"name": "` + name + `", "proxy": {"kind": "dpop", "hosts": ["dispatch.example.test"], "headers": ["Authorization"], ` +
			`"allow": [{"method": "POST", "pathPrefix": "/api/v1/"}]}}`
	}
	return policytest.KindsFileOf("["+repairKeptKind+"]",
		`{"name": "`+repairBare+`", "source": "`+repairApp+`", "github": {"value": "token", "accounts": ["`+standAccount+`"], `+
			`"permissions": {"contents": "read", "metadata": "read"}}}`,
		capability(oauthwire.AirlockResultsName), capability(capabilityOwn))
}

// profileLikeBare is the change that hands repairApp's token out under name: a profile like repairBare,
// and the permit id for its owner to use it.
func (r *policyRig) profileLikeBare(t *testing.T, name, id string) policyfile.File {
	t.Helper()
	row, use := r.repairRow(t, repairBare), r.useLike(t, repairApp, repairBare, name)
	row.Name, use.ID = name, id
	return policyfile.File{Format: policyfile.Format, Profiles: []policyrev.ProfileRow{row}, Policies: []policyfile.Policy{use}}
}

// requireCapabilities requires that the proxy binds each capability of file as file has it: to the one
// host it is for, for a token the broker mints itself.
func (r *policyRig) requireCapabilities(t *testing.T, when, file string) {
	t.Helper()
	want := policytest.Profiles(t, file).FileRules()
	for _, name := range []string{oauthwire.AirlockResultsName, capabilityOwn} {
		if got := r.Machine.AirlockRules().Lookup(name); got == nil || !reflect.DeepEqual(got, want.Lookup(name)) {
			t.Fatalf("%s, the proxy binds %s to %+v; want the file's own binding %+v", when, name, got, want.Lookup(name))
		}
	}
}

// requireHandsOut requires that a new grant of name hands its session a token of the stand.
func (r *policyRig) requireHandsOut(t *testing.T, what string, s session, name string) {
	t.Helper()
	if r.tokenOf(t, s, r.grant(t, s, name), name) == "" {
		t.Fatalf("%s: a grant of %s hands out no token of the stand", what, name)
	}
}

// TestAPersonCannotTakeACapabilitysName: the owner of an App proposes a profile of it under the name of a
// capability the broker mints itself. The API refuses it and writes nothing, and the proxy still binds
// the capability after the next load. Where the broker takes the change instead, the test goes on to the
// confirmation on the page and the load, so a build without the rule shows whether the capability is
// lost with it.
//
// The next name is accepted, and works. A row of a capability's name, stored past that check, is then
// there at a cold start: it is refused with no token, the capability keeps its binding beside it, its
// owner's change of another profile is served, and its owner can remove it.
//
// Its control is the mutant e2e-capability-name-taken.
func TestAPersonCannotTakeACapabilitysName(t *testing.T) {
	t.Parallel()
	file := capabilityFile()
	first := newPolicyRig(t, repairOptions(file))
	s := first.enrol(t, policyOwner)
	first.requireTokenSearchSees(t, "the first process", s)
	first.requireCapabilities(t, "before any change", file)

	for _, name := range []string{oauthwire.AirlockResultsName, "dispatch_results_token", capabilityOwn} {
		proposed := first.profileLikeBare(t, name, capabilityUse)
		revision, items := first.state(t)
		changes, audit := first.recordedChanges(t)
		answer := first.proposeOverAPI(t, policyOwner, proposed)
		if answer.status == http.StatusCreated {
			t.Errorf("a profile named %s was taken as the change %s; want it refused 400 %s", name, answer.change.ID, reasonProfileNameMinted)
			if status := first.confirmOnThePage(t, policyOwner, answer.change); status != http.StatusSeeOther {
				t.Fatalf("the author's confirmation of a profile named %s answered %d", name, status)
			}
		} else {
			first.requireRefusedAs(t, "a profile named "+name, answer, reasonProfileNameMinted, "profile "+name)
			first.requireNothingWrittenSince(t, "the refused profile named "+name, revision, items, changes, audit)
		}
		if err := first.Policy.Refresh(testwait.Context(t)); err != nil {
			t.Fatalf("load the policy after a profile named %s was proposed: %v", name, err)
		}
		first.requireCapabilities(t, "after a profile named "+name+" was proposed", file)
	}

	first.proposeAndConfirm(t, "a profile of the next name", policyOwner, first.profileLikeBare(t, capabilityNext, capabilityUse))
	first.requireHandsOut(t, "the next name", s, capabilityNext)
	first.requireCapabilities(t, "beside a profile of the next name", file)

	// No route of this build writes the row, so the one just written is given the capability's name.
	for _, statement := range []string{
		`update cedar_profiles set name = $1::text where name = $2::text and removed_revision is null`,
		`update cedar_policies set text = replace(text, 'Profile::"' || $2::text || '"', 'Profile::"' || $1::text || '"')
			where id = '` + capabilityUse + `' and removed_revision is null`,
	} {
		tag, err := first.Store.Pool.Exec(testwait.Context(t), statement, oauthwire.AirlockResultsName, capabilityNext)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("store a row of the capability's name: %v (%d rows)", err, tag.RowsAffected())
		}
	}
	options := repairOptions(policytest.NextGeneration(t, first.Policy, file))
	options.store = first.Store
	next := newPolicyRig(t, options)
	next.requireCapabilities(t, "beside a stored row of its name", file)
	next.requireTokenSearchSees(t, "the new process", s)
	next.requireRequestRefused(t, "a stored row of a capability's name", s, oauthwire.AirlockResultsName)

	next.proposeAndConfirm(t, "a profile of another name beside the row", policyOwner, next.profileLikeBare(t, capabilityNext, "capability/use-next"))
	next.requireHandsOut(t, "beside the row", s, capabilityNext)
	next.requireCapabilities(t, "after a change of another profile", file)

	next.proposeAndConfirm(t, "the removal of the stored row", policyOwner, policyfile.File{Format: policyfile.Format,
		Remove: policyfile.Remove{Profiles: []string{oauthwire.AirlockResultsName}, Policies: []string{capabilityUse}}})
	if status, body := next.requestFor(t, s, oauthwire.AirlockResultsName); status != http.StatusBadRequest || cipherCode(body) != "UNKNOWN_SECRET" || holdsStandToken(body) {
		t.Fatalf("once the row is removed, a request for %s answered %d %s and holds a token of the stand: %t; want 400 UNKNOWN_SECRET and no token",
			oauthwire.AirlockResultsName, status, cipherCode(body), holdsStandToken(body))
	}
	next.requireCapabilities(t, "after the removal of the row", file)
}
