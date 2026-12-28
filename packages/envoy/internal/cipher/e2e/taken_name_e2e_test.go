package e2e

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	// Ben's names, none of which the conversion moves: a Google login, a plain secret, and an entry of
	// the profiles file that reads a second plain secret behind repairKept. Behind no kind the file's own
	// rule would refuse that entry, whatever its name.
	takenLogin = "BEN_GOOGLE_LOGIN"
	takenKey   = "BEN_KEY"
	takenRead  = "BEN_READ"
	takenOther = "BEN_OTHER_KEY"

	takenKeyValue, takenOtherValue = "ben-key-v1", "ben-other-v1"

	// takenFree is nobody's name.
	takenFree = "WIDGETS_READ"

	takenUse               = "taken/use"
	reasonProfileNameTaken = "profile-name-taken"
)

// requireStillBens requires that each of Ben's names answers for his own secret: a release under his grant
// of the plain one hands him its value, under his grant of the file's entry the proxy puts the value of the
// entry's source into his call, and the policy serves his login under its name.
func (r *policyRig) requireStillBens(t *testing.T, when string, ben session) {
	t.Helper()
	status, body := r.releaseOf(t, ben, r.grant(t, ben, takenKey))
	var answer struct {
		Values map[string]string `json:"values"`
	}
	if err := json.Unmarshal(body, &answer); err != nil || status != http.StatusOK || answer.Values[takenKey] != takenKeyValue {
		t.Fatalf("%s, the release of %s answered %d (%v) and not Ben's own value; it holds a token of the stand: %t", when, takenKey, status, err, holdsStandToken(body))
	}
	password, slots := r.release(t, ben, r.grant(t, ben, takenRead))
	r.requireStoredTokenReached(t, when, takenRead+", which reads Ben's second secret", password, placeholder(t, slots, takenRead), takenOtherValue)
	if secret, served := r.Policy.Get().Secrets[takenLogin]; !served || secret.Type() != policy.TypeGoogleLogin || secret.Owner != policyMember {
		t.Fatalf("%s, %s is served: %t, as a %q of %q; want Ben's Google login", when, takenLogin, served, secret.Type(), secret.Owner)
	}
}

// TestAPersonCannotTakeAnotherPersonsName: Ada owns the App alone, so nobody but her has to agree to a
// profile of it. Through the live route she proposes one under each of Ben's names. The API refuses each
// and writes nothing, and after the next load Ben's names still answer for Ben's secrets. Where the
// broker takes the change instead, the test goes on to the confirmation on the page and the load, so a
// build without the rule shows what Ben loses.
//
// Ada's profile of a name that nobody has is accepted and hands out her App's token, with Ben's names
// untouched beside it.
//
// Its control is the mutant e2e-profile-takes-another-persons-name.
func TestAPersonCannotTakeAnotherPersonsName(t *testing.T) {
	t.Parallel()
	options := repairOptions(policytest.KindsFileOf("["+repairKeptKind+"]",
		`{"name": "`+repairBare+`", "source": "`+repairApp+`", "github": {"value": "token", "accounts": ["`+standAccount+`"], `+
			`"permissions": {"contents": "read", "metadata": "read"}}}`,
		`{"name": "`+takenRead+`", "source": "`+takenOther+`", "tier": "agent", "proxy": "`+repairKept+`"}`))
	options.personalTokens = map[string][]string{takenOtherValue: {widgets}}
	options.secrets = append(options.secrets,
		policytest.TypeSecret(takenLogin, policyMember, policy.TierHuman, policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)),
		policytest.Secret(takenKey, policyMember, policy.TierAgent, takenKeyValue),
		policytest.Secret(takenOther, policyMember, policy.TierAgent, takenOtherValue))
	r := newPolicyRig(t, options)
	ada, ben := r.enrol(t, policyOwner), r.enrol(t, policyMember)
	r.requireStillBens(t, "before any change", ben)

	for _, name := range []string{takenLogin, takenKey, takenRead} {
		proposed := r.profileLikeBare(t, name, takenUse)
		revision, items := r.state(t)
		changes, audit := r.recordedChanges(t)
		answer := r.proposeOverAPI(t, policyOwner, proposed)
		if answer.status == http.StatusCreated {
			t.Errorf("Ada's profile named %s was taken as the change %s; want it refused 400 %s", name, answer.change.ID, reasonProfileNameTaken)
			if status := r.confirmOnThePage(t, policyOwner, answer.change); status != http.StatusSeeOther {
				t.Fatalf("the author's confirmation of a profile named %s answered %d", name, status)
			}
		} else {
			r.requireRefusedAs(t, "Ada's profile named "+name, answer, reasonProfileNameTaken, "profile "+name)
			r.requireNothingWrittenSince(t, "the refused profile named "+name, revision, items, changes, audit)
		}
		if err := r.Policy.Refresh(testwait.Context(t)); err != nil {
			t.Fatalf("load the policy after a profile named %s was proposed: %v", name, err)
		}
		r.requireStillBens(t, "after a profile named "+name+" was proposed", ben)
	}

	r.proposeAndConfirm(t, "a profile of a name that nobody has", policyOwner, r.profileLikeBare(t, takenFree, takenUse))
	r.requireHandsOut(t, "a name that nobody has", ada, takenFree)
	r.requireStillBens(t, "beside Ada's new profile", ben)
}
