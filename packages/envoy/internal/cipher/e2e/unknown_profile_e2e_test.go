package e2e

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyfile"
	"github.com/sjawhar/envoy/internal/testwait"
)

// unknownProfile is a GitHub profile name of the shape the rig's own take, on the App they are of,
// that neither the policy store's rows nor the profiles file hold.
const unknownProfile = "WIDGETS_NOWHERE"

// askedNothing is what a refused request must leave as it was: the session's request rows, the
// decision records, and every call the stand-in services received.
type askedNothing struct {
	requests  int
	decisions int
	stand     standMark
}

func (r *policyRig) askedNothing(t *testing.T, s session) askedNothing {
	t.Helper()
	var requests int
	if err := r.Store.Pool.QueryRow(testwait.Context(t), `select count(*) from requests where enrollment_id = $1`, s.enrollmentID).Scan(&requests); err != nil {
		t.Fatalf("count the session's requests: %v", err)
	}
	return askedNothing{requests: requests, decisions: len(r.decisions(t)), stand: r.mark()}
}

// requireAskedNothing requires that nothing of before moved: no request row, no decision record, no
// token asked of GitHub and no call at the stand.
func (r *policyRig) requireAskedNothing(t *testing.T, what string, s session, before askedNothing) {
	t.Helper()
	if now := r.askedNothing(t, s); now != before {
		t.Fatalf("%s left %d request rows, %d decision records and the stand at %+v (were %d, %d and %+v); a refused name asks for nothing",
			what, now.requests, now.decisions, now.stand, before.requests, before.decisions, before.stand)
	}
}

// requireRefusedName requires that a request for names answers status with code, that the refusal
// holds no token of the stand, and that it asks for nothing (requireAskedNothing). The unknown
// name's refusal is policy.ErrUnknownSecret's own text, which names no name, so a request of two
// names is told apart by its code alone.
func (r *policyRig) requireRefusedName(t *testing.T, what string, s session, status int, code string, names ...string) []byte {
	t.Helper()
	before := r.askedNothing(t, s)
	compact := signAgentSecretRequest(t, s.key, r.URL, "a profile nobody serves", names...)
	got, body := r.call(t, s, http.MethodPost, "/v1/requests", map[string]any{"request": compact, "session_id": nil})
	if got != status || cipherCode(body) != code || holdsStandToken(body) {
		t.Fatalf("%s = %d %s, holding a token: %t; want %d %s and no token", what, got, cipherCode(body), holdsStandToken(body), status, code)
	}
	r.requireAskedNothing(t, what, s, before)
	return body
}

// TestAProfileNobodyServesIsRefusedWhole: on the converted rig, a request for a GitHub profile name
// that neither the rows nor the profiles file hold is 400 UNKNOWN_SECRET, writes no request row and
// no decision record, asks GitHub for no token and reaches the stand not at all. The same request
// beside a name that is served is refused whole, with nothing granted of the served name, which is
// granted on its own. A profile removed through the write path answers that way too once the
// profiles file no longer holds its entry; while the file still holds the entry that the conversion
// superseded, the broker says why instead (403 PROFILE_REFUSED, profile-not-in-policy-store), as
// policy.Set.Evaluate's documentation gives it, and asks for nothing either.
//
// Its control is the source mutant e2e-unknown-profile-skipped.patch, a build whose evaluation
// skips a name the set does not serve and decides the rest.
func TestAProfileNobodyServesIsRefusedWhole(t *testing.T) {
	t.Parallel()
	r := newPolicyRig(t, policyRigOptions{})
	s := r.enrol(t, policyOwner)

	r.requireRefusedName(t, "a request for "+unknownProfile, s, http.StatusBadRequest, "UNKNOWN_SECRET", unknownProfile)
	r.requireRefusedName(t, "a request for "+profileP+" beside "+unknownProfile, s, http.StatusBadRequest, "UNKNOWN_SECRET",
		profileP, unknownProfile)
	// The other side: the served name on its own is granted, so the refusal above is of the unknown
	// name and not of this session's request of profileP.
	r.grant(t, s, profileP)

	// A removed profile: its row and the policies that name it, taken away through the write path.
	rows, err := r.Writes.Export(testwait.Context(t), r.head(t).Revision)
	if err != nil {
		t.Fatalf("export the head: %v", err)
	}
	var naming []string
	for _, held := range rows.Policies {
		if strings.Contains(held.Text, `Profile::"`+profileP2+`"`) {
			naming = append(naming, held.ID)
		}
	}
	if len(naming) == 0 {
		t.Fatalf("no policy of the head names %s; want its converted permits", profileP2)
	}
	r.putPolicy(t, policyOwner, policyfile.File{Format: policyfile.Format,
		Remove: policyfile.Remove{Profiles: []string{profileP2}, Policies: naming}})
	if err := r.Policy.Refresh(testwait.Context(t)); err != nil {
		t.Fatalf("load the policy after the removal: %v", err)
	}
	body := r.requireRefusedName(t, "a request for the removed "+profileP2+" while the file still holds its entry", s,
		http.StatusForbidden, "PROFILE_REFUSED", profileP2)
	if !strings.Contains(string(body), policy.ReasonProfileNotInPolicyStore) {
		t.Fatalf("the refusal of the removed %s does not say %s", profileP2, policy.ReasonProfileNotInPolicyStore)
	}

	// The same database once the profiles file no longer holds the entry, at its next generation, as
	// a deployment deletes a converted entry.
	options := policyRigOptions{store: r.Store, profiles: []string{profilePEntry, profileP3Entry, profileQEntry}}
	options.profilesFile = policytest.NextGeneration(t, r.Policy, policytest.KindsFileOf(policyKinds, options.profiles...))
	next := newPolicyRig(t, options)
	ns := next.enrol(t, policyOwner)
	next.requireRefusedName(t, "a request for the removed "+profileP2+" once the file holds no entry of it", ns,
		http.StatusBadRequest, "UNKNOWN_SECRET", profileP2)
	next.requireRefusedName(t, "a request for "+profileP+" beside the removed "+profileP2, ns, http.StatusBadRequest, "UNKNOWN_SECRET",
		profileP, profileP2)
	next.grant(t, ns, profileP)
}
