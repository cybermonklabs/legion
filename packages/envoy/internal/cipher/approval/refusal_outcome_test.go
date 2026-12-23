package approval_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/groups/groupstest"
	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/oidc"
)

// TestARefusedDecisionSaysWhyItIsStillPending is round 6's m-f on cybermonklabs/legion#4135: a
// decision the broker refused, of a record still pending that its reader may decide, names the
// reason its line is still pending. Here TEST_SECRET's owner moves from ada to carol after ada's
// page is printed, so the current policy no longer lets ada approve it. The reason travels to the
// page in a fixed code the broker maps to its own sentence, so a forged code, or one outside the
// set, reads as a line with no reason did before, and the address can write no words of its own.
// If this test fails because it is brittle, delete it.
func TestARefusedDecisionSaysWhyItIsStillPending(t *testing.T) {
	r := newRig(t)
	enrollmentID, key := r.benSession(t, "ben-box")
	p := r.request(t, enrollmentID, key, "deploy the billing service", nil, "", "TEST_SECRET")
	b := r.browser(t)
	b.SignIn(t, p.recordID, person(ada))
	form := decisionForm(t, b.Page(t, p.recordID).Body, p.recordID)
	if form == nil {
		t.Fatalf("the pending request offers %s no decision form", ada)
	}
	r.retag(t, policytest.Secret("TEST_SECRET", carol, policy.TierHuman, "test-v1"))

	res := b.FromPage(t, "/approve", decision(form, "approve"))
	if res.Status != http.StatusSeeOther {
		t.Fatalf("%s's Approve after the owner moved = %d, want 303 to the record with its outcome:\n%s", ada, res.Status, res.Body)
	}
	to := res.Header.Get("Location")
	if want := "&refused=" + p.recordID + ":policy"; !strings.Contains(to, want) {
		t.Fatalf("the decision redirects to %q; want it to carry %q", to, want)
	}
	r.requirePending(t, p.recordID)
	if after := pageText(t, b.Get(t, to).Body); !strings.Contains(after, "TEST_SECRET: still pending; it was not decided: the current policy no longer lets you approve it.") {
		t.Errorf("the page after the refused Approve does not name the policy:\n%s", after)
	}

	for _, forged := range []string{"bogus", "policy<b>x</b>", ""} {
		page := pageText(t, b.Get(t, "/approve/"+p.recordID+"?decided="+p.recordID+"&refused="+p.recordID+":"+forged).Body)
		if !strings.Contains(page, "TEST_SECRET: still pending; it was not decided.") || strings.Contains(page, "bogus") || strings.Contains(page, "<b>") {
			t.Errorf("the page with the forged code %q does not read as a line with no reason:\n%s", forged, page)
		}
	}
}

// TestARefusalForAnUnreadGroupSaysToApproveOnceItIsRead: ada's approval of a request for her
// secret whose requesters name a Google group the broker has not read in the last two hours is
// refused and leaves the request pending, and the page says why in its own words, not as a policy
// that no longer lets her approve it: the same approval works once the group is read.
// If this test fails because it is brittle, delete it.
func TestARefusalForAnUnreadGroupSaysToApproveOnceItIsRead(t *testing.T) {
	const group = "operators@example.com"
	directory := groupstest.New()
	directory.Set(group, ben)
	listed := policytest.ListedSecret("LISTED_SECRET", ada, policy.TierHuman, record.GroupPrefix+group, "listed-v1")
	r := newRig(t, func(s *rigSetup) {
		s.secrets = append(s.secrets, listed)
		s.groups = directory
	})
	enrollmentID, key := r.benSession(t, "ben-box")
	p := r.request(t, enrollmentID, key, "deploy the billing service", nil, "", "LISTED_SECRET")
	b := r.browser(t)
	b.SignIn(t, p.recordID, person(ada))
	form := decisionForm(t, b.Page(t, p.recordID).Body, p.recordID)
	if form == nil {
		t.Fatalf("the pending request offers %s no decision form", ada)
	}
	directory.MarkStale(group)

	res := b.FromPage(t, "/approve", decision(form, "approve"))
	to := res.Header.Get("Location")
	if want := "&refused=" + p.recordID + ":group-unread"; res.Status != http.StatusSeeOther || !strings.Contains(to, want) {
		t.Fatalf("ada's Approve while the group is unread = %d to %q; want 303 carrying %q", res.Status, to, want)
	}
	r.requirePending(t, p.recordID)
	after := pageText(t, b.Get(t, to).Body)
	if !strings.Contains(after, "LISTED_SECRET: still pending; it was not decided: who may ask for it names a Google group the broker has not read in the last two hours. Approve it again once the group is read.") ||
		strings.Contains(after, "no longer lets you approve it") {
		t.Errorf("the page after the refused Approve does not say the group is unread:\n%s", after)
	}
}

func TestApprovalOfPersonPodWithStaleRosterIsUnavailable(t *testing.T) {
	const (
		roster    = "engineering@example.com"
		account   = "system:serviceaccount:engineering:agent-session"
		issuerURL = "https://central.issuer.example"
	)
	directory := groupstest.New()
	directory.Set(roster, ben)
	r := newRig(t)
	issuers := []oidc.NamedIssuer{{Name: "central", URL: issuerURL}}
	r.enrollments.Issuers = issuers
	r.enrollments.Persons = &podperson.Persons{
		Issuer: "central", Rosters: map[string]string{"engineering": roster},
		Domain: "example.com", Groups: directory,
	}
	r.machine.Issuers = issuers
	r.machine.Persons = r.enrollments

	key := newKey(t)
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatalf("pod enrollment thumbprint: %v", err)
	}
	var credentialID, enrollmentID string
	err = r.st.Pool.QueryRow(t.Context(), `insert into launcher_credentials
		(id, operator, service, host, subject, issuer, pod_uid, key_thumbprint, public_jwk, expires_at)
		values (gen_random_uuid(), $1, $2, 'engineering/agent-session', $3, $4, 'pod-test',
			'pod-credential-test', '{}'::jsonb, now() + interval '1 hour') returning id`,
		ben, podperson.LoginService, account, issuerURL).Scan(&credentialID)
	if err != nil {
		t.Fatalf("insert the pod's launcher credential: %v", err)
	}
	err = r.st.Pool.QueryRow(t.Context(), `insert into enrollments
		(id, kind, runtime_id, operator, thumbprint, subject, issuer, owner, launcher_credential_id, lease_expires_at)
		values (gen_random_uuid(), 'pod', 'pod-test', $1, $2, $3, $4, $5, $6, now() + interval '1 hour')
		returning id`, ben, thumbprint, account, issuerURL, "person:"+ben, credentialID).Scan(&enrollmentID)
	if err != nil {
		t.Fatalf("insert the pod's enrollment: %v", err)
	}
	p := r.request(t, enrollmentID, key, "deploy the billing service", nil, "", "TEST_SECRET")
	b := r.browser(t)
	b.SignIn(t, p.recordID, person(ada))
	form := decisionForm(t, b.Page(t, p.recordID).Body, p.recordID)
	if form == nil {
		t.Fatal("the pending pod request offers no decision")
	}
	directory.MarkStale(roster)
	var capture logtest.Recorder
	logtest.SetDefault(t, &capture)

	res := b.FromPage(t, "/approve", decision(form, "approve"))
	wantLocation := "/approve/" + p.recordID + "?decided=" + p.recordID
	if res.Status != http.StatusSeeOther || res.Header.Get("Location") != wantLocation {
		t.Errorf("approval with a stale roster = %d to %q; want 303 to %q", res.Status, res.Header.Get("Location"), wantLocation)
	}
	r.requirePending(t, p.recordID)
	if events := r.terminalEvents(t, p.recordID); events != 0 {
		t.Errorf("approval with a stale roster wrote %d terminal events; want none", events)
	}
	lines := capture.Records()
	requireNoErrorLine(t, "approval with a stale roster", lines)
	var outcomes []string
	for _, line := range lines {
		if fields := logFields(line); line.Message == "approval page decision" && fields["record"] == p.recordID {
			outcome, _ := fields["outcome"].(string)
			outcomes = append(outcomes, outcome)
		}
	}
	if len(outcomes) != 1 || !strings.HasPrefix(outcomes[0], "unavailable: ") ||
		!strings.Contains(outcomes[0], podperson.ErrRosterUnavailable.Error()) {
		t.Errorf("approval with a stale roster logged outcomes %q; want one unavailable roster outcome", outcomes)
	}

	directory.Set(roster, ben)
	form = decisionForm(t, b.Page(t, p.recordID).Body, p.recordID)
	if form == nil {
		t.Fatal("the pending pod request offers no decision after the roster recovers")
	}
	logged := len(capture.Records())
	res = b.FromPage(t, "/approve", decision(form, "approve"))
	if res.Status != http.StatusSeeOther || res.Header.Get("Location") != wantLocation {
		t.Errorf("approval with a fresh roster = %d to %q; want 303 to %q", res.Status, res.Header.Get("Location"), wantLocation)
	}
	if state, grants := r.state(t, p.recordID), r.grants(t, p.recordID); state != "approved" || grants != 1 {
		t.Errorf("approval with a fresh roster left the record %s with %d grants; want approved with one", state, grants)
	}
	if events := r.terminalEvents(t, p.recordID); events != 1 {
		t.Errorf("approval with a fresh roster wrote %d terminal events; want one", events)
	}
	freshLines := capture.Records()[logged:]
	requireNoErrorLine(t, "approval with a fresh roster", freshLines)
	outcomes = nil
	for _, line := range freshLines {
		if fields := logFields(line); line.Message == "approval page decision" && fields["record"] == p.recordID {
			outcome, _ := fields["outcome"].(string)
			outcomes = append(outcomes, outcome)
		}
	}
	if len(outcomes) != 1 || outcomes[0] != "granted" {
		t.Errorf("approval with a fresh roster logged outcomes %q; want one granted outcome", outcomes)
	}
}
