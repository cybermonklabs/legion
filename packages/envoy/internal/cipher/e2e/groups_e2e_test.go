package e2e

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/groups"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
)

const (
	approversGroup    = "approvers@example.com"
	approversForm     = record.GroupPrefix + approversGroup
	groupMember       = "member@example.com"
	groupOutsider     = "outsider@example.com"
	federationAccount = "anthropic-admin@example-project.iam.gserviceaccount.com"
	identityBearer    = "identity-" + "minted"
	federatedToken    = "sk-ant-oat01-" + "e2e-federated"
)

func groupSecrets() []memory.Secret {
	listed := policytest.Secret("LISTED_TOKEN", policy.OwnerShared, policy.TierAgent, "listed-v1")
	listed.Tags[policy.TagRequesters] = approversForm
	value, _ := json.Marshal(map[string]string{
		"organization_id": "00000000-0000-4000-8000-000000000000", "federation_rule_id": "fdrl_01examplerule",
		"service_account_id": "svac_01exampletarget", "service_account": federationAccount,
	})
	return []memory.Secret{
		policytest.Secret("TEAM_TOKEN", approversForm, policy.TierAgent, "team-token-v1"),
		policytest.Secret("TEAM_KEY", approversForm, policy.TierHuman, "team-key-v1"),
		listed,
		policytest.TypeSecret("FED_ADMIN", approversForm, policy.TierHuman, policy.TypeAnthropicFederation, string(value)),
	}
}

type e2eClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *e2eClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *e2eClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

type groupStands struct {
	iam, anthropic *httptest.Server

	mu        sync.Mutex
	iamAsked  []map[string]any
	iamPaths  []string
	exchanges []map[string]any
}

func newGroupStands(t *testing.T) *groupStands {
	t.Helper()
	s := &groupStands{}
	s.iam = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		s.mu.Lock()
		s.iamPaths, s.iamAsked = append(s.iamPaths, r.URL.Path), append(s.iamAsked, body)
		s.mu.Unlock()
		if r.URL.Path != "/v1/projects/-/serviceAccounts/"+federationAccount+":generateIdToken" {
			http.Error(w, `{"error":{"code":403,"status":"PERMISSION_DENIED"}}`, http.StatusForbidden)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"token": identityBearer})
	}))
	t.Cleanup(s.iam.Close)
	s.anthropic = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		s.mu.Lock()
		s.exchanges = append(s.exchanges, body)
		s.mu.Unlock()
		if r.URL.Path != "/v1/oauth/token" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": federatedToken, "token_type": "Bearer", "expires_in": 3600})
	}))
	t.Cleanup(s.anthropic.Close)
	return s
}

// tell sends told, every group's members as a sync read them at asOf, to PUT /v1/groups with
// bearer, and answers the status and the body.
func (s *e2eServer) tell(t *testing.T, bearer string, asOf time.Time, told map[string][]string) (int, []byte) {
	t.Helper()
	headers := map[string]string{}
	if bearer != "" {
		headers["Authorization"] = "Bearer " + bearer
	}
	return s.req(t, http.MethodPut, "/v1/groups", headers, map[string]any{"as_of": asOf.UTC().Format(time.RFC3339Nano), "groups": told})
}

type groupAsk struct {
	RequestID string  `json:"request_id"`
	State     string  `json:"state"`
	GrantID   *string `json:"grant_id"`
	RecordID  *string `json:"record_id"`
	Approver  *string `json:"approver"`
	Detail    *string `json:"detail"`
}

func (s *e2eServer) ask(t *testing.T, key *ecdsa.PrivateKey, enrollmentID, reason string, lifetime *int, name string) groupAsk {
	t.Helper()
	compact, err := record.Sign(key, s.URL, []record.AuthorizationDetail{{Type: "agent_secret", Identifier: name, Actions: []string{"inject"}}}, reason, "", lifetime, time.Now())
	if err != nil {
		t.Fatalf("record.Sign: %v", err)
	}
	status, body := s.session(t, key, enrollmentID, http.MethodPost, "/v1/requests", map[string]any{"request": compact, "session_id": nil})
	if status != http.StatusOK {
		t.Fatalf("POST /v1/requests (%s) = %d: %s", name, status, body)
	}
	return decode[groupAsk](t, body)
}

func (s *e2eServer) refused(t *testing.T, key *ecdsa.PrivateKey, enrollmentID, grantID, code string) {
	t.Helper()
	status, body := s.session(t, key, enrollmentID, http.MethodPost, "/v1/grants/"+grantID+"/values", nil)
	if status != http.StatusForbidden || decode[wireError](t, body).Code != code {
		t.Fatalf("values of grant %s = %d %s, want 403 %s", grantID, status, body, code)
	}
}

// If this test fails because it is brittle, delete it.
func TestGroupOwnersEndToEnd(t *testing.T) {
	ciphertokentest.NewMetadataStand(t)
	stands := newGroupStands(t)
	clock := &e2eClock{now: time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC)}
	ts := newE2EServerWith(t, e2eOptions{
		secrets:         groupSecrets(),
		iamURL:          stands.iam.URL,
		anthropicURL:    stands.anthropic.URL + "/v1/oauth/token",
		serviceAccounts: map[string]string{"FED_ADMIN": federationAccount},
		now:             clock.Now,
	})
	told := map[string][]string{approversGroup: {groupMember}}
	for _, refused := range []struct {
		who, bearer string
		status      int
		code        string
	}{
		{"no caller", "", http.StatusUnauthorized, ""},
		{"dispatch, which does not hold the power", ts.uiToken, http.StatusForbidden, ""},
	} {
		if status, body := ts.tell(t, refused.bearer, clock.Now(), told); status != refused.status {
			t.Fatalf("PUT /v1/groups as %s = %d %s, want %d", refused.who, status, body, refused.status)
		}
	}
	if _, fresh := ts.Groups.Membership(approversGroup, groupMember); fresh {
		t.Fatal("a refused write told the broker the group")
	}
	status, body := ts.tell(t, ts.syncToken, clock.Now(), told)
	if answer := decode[map[string]any](t, body); status != http.StatusOK || answer["revision"] != float64(1) || answer["changed"] != true {
		t.Fatalf("PUT /v1/groups as group-sync = %d %s, want 200 at revision 1, changed", status, body)
	}
	if log := ts.Log.String(); !strings.Contains(log, groups.ReplaceMessage+" by=group-sync revision=1 changed=true groups=1 members=1") {
		t.Fatalf("the broker logged no write of the set by group-sync:\n%s", log)
	}
	if status, body := ts.tell(t, ts.syncToken, clock.Now(), map[string][]string{approversGroup: {groupOutsider}}); status != http.StatusConflict || decode[wireError](t, body).Code != "GROUPS_OUTDATED" {
		t.Fatalf("PUT /v1/groups of a set read no later than the held one = %d %s, want 409 GROUPS_OUTDATED", status, body)
	}
	if listed, _ := ts.Groups.Membership(approversGroup, groupOutsider); listed {
		t.Fatal("a refused older set changed the members the broker holds")
	}

	member, memberKey := ts.loginAndEnroll(t, groupMember, "e2e-member")
	outsider, outsiderKey := ts.loginAndEnroll(t, groupOutsider, "e2e-outsider")

	automatic := ts.ask(t, memberKey, member, "the team's agent", nil, "TEAM_TOKEN")
	if automatic.State != "granted" || automatic.GrantID == nil || automatic.RecordID != nil {
		t.Fatalf("the member's TEAM_TOKEN = %+v; want granted at once, with no record", automatic)
	}
	ts.awaitValue(t, memberKey, member, *automatic.GrantID, "TEAM_TOKEN", "team-token-v1")
	waiting := ts.ask(t, outsiderKey, outsider, "the outsider's agent", nil, "TEAM_TOKEN")
	if waiting.State != "pending" || waiting.Approver == nil || *waiting.Approver != approversForm {
		t.Fatalf("the outsider's TEAM_TOKEN = %+v; want pending on %s", waiting, approversForm)
	}

	asked := ts.ask(t, outsiderKey, outsider, "the outsider needs the team key", nil, "TEAM_KEY")
	if asked.State != "pending" || asked.RecordID == nil {
		t.Fatalf("the outsider's TEAM_KEY = %+v; want pending with a record", asked)
	}
	recordID := *asked.RecordID
	ts.awaitPendingFor(t, groupMember, recordID)
	ts.refutePendingFor(t, groupOutsider, recordID)
	if form := ciphertest.DecisionForm(t, ts.signedIn(t, groupOutsider, recordID).Page(t, recordID).Body, recordID); form != nil {
		t.Fatalf("%s, outside the group, is offered a decision on the group's request", groupOutsider)
	}
	ts.signedIn(t, groupMember, recordID).Decide(t, recordID, true)
	approved := ts.grantOf(t, outsiderKey, outsider, asked.RequestID)
	ts.awaitValue(t, outsiderKey, outsider, approved, "TEAM_KEY", "team-key-v1")
	var recordApprover, decisionLogin, decidedBy string
	if err := ts.Store.Pool.QueryRow(context.Background(), `select cr.approver, ev.login, r.decided_by from credential_requests cr
		join credential_request_events ev on ev.record_id = cr.id and ev.event = 'approved'
		join requests r on r.record_id = cr.id where cr.id = $1`, recordID).Scan(&recordApprover, &decisionLogin, &decidedBy); err != nil {
		t.Fatalf("read the record of %s: %v", recordID, err)
	}
	if recordApprover != approversForm || decisionLogin != groupMember || decidedBy != groupMember {
		t.Fatalf("the record names approver %q, its approval's login %q and decided_by %q; want %s, %s and %s",
			recordApprover, decisionLogin, decidedBy, approversForm, groupMember, groupMember)
	}

	if listed := ts.ask(t, memberKey, member, "listed for the group", nil, "LISTED_TOKEN"); listed.State != "granted" {
		t.Fatalf("the member's LISTED_TOKEN = %+v; want granted at once", listed)
	}
	if denied := ts.ask(t, outsiderKey, outsider, "not on the list", nil, "LISTED_TOKEN"); denied.State != "denied" || denied.Detail == nil || !strings.Contains(*denied.Detail, policy.ReasonRequesterNotListed) {
		t.Fatalf("the outsider's LISTED_TOKEN = %+v; want denied %s", denied, policy.ReasonRequesterNotListed)
	}

	hour := 3600
	federation := ts.ask(t, memberKey, member, "the team's admin task", &hour, "FED_ADMIN")
	if federation.State != "pending" || federation.RecordID == nil {
		t.Fatalf("the member's FED_ADMIN = %+v; want pending on the group", federation)
	}
	ts.signedIn(t, groupMember, *federation.RecordID).Decide(t, *federation.RecordID, true)
	ts.awaitValue(t, memberKey, member, ts.grantOf(t, memberKey, member, federation.RequestID), "FED_ADMIN", federatedToken)
	stands.mu.Lock()
	minted := false
	for i, path := range stands.iamPaths {
		if path == "/v1/projects/-/serviceAccounts/"+federationAccount+":generateIdToken" {
			minted = stands.iamAsked[i]["audience"] == "https://api.anthropic.com" && stands.iamAsked[i]["includeEmail"] == true
		}
	}
	exchanged := len(stands.exchanges) == 1 && stands.exchanges[0]["assertion"] == identityBearer && stands.exchanges[0]["federation_rule_id"] == "fdrl_01examplerule"
	stands.mu.Unlock()
	if !minted || !exchanged {
		t.Fatalf("IAM minted the bound account's identity token for Anthropic: %v; Anthropic got one exchange of it: %v", minted, exchanged)
	}

	clock.advance(groups.SetStaleAfter + time.Minute)
	if _, fresh := ts.Groups.Membership(approversGroup, ""); fresh {
		t.Fatalf("the group is fresh %s after the sync last told the broker", groups.SetStaleAfter+time.Minute)
	}
	ts.refused(t, outsiderKey, outsider, approved, "GRANT_NOT_LIVE")
	ts.refused(t, memberKey, member, *automatic.GrantID, "GRANT_NOT_LIVE")
	log := ts.Log.String()
	if !strings.Contains(log, requests.GrantApproverLapsedMessage+" grant="+approved) || !strings.Contains(log, "decider="+groupMember) {
		t.Fatalf("the broker logged no %q line for grant %s:\n%s", requests.GrantApproverLapsedMessage, approved, log)
	}
	if strings.Contains(log, requests.GrantChainInvalidMessage) {
		t.Fatalf("a lapsed group approval was logged as a broken chain:\n%s", log)
	}

	clock.advance(time.Minute)
	if status, body := ts.tell(t, ts.syncToken, clock.Now(), told); status != http.StatusOK {
		t.Fatalf("PUT /v1/groups of the same set read later = %d %s, want 200", status, body)
	} else if answer := decode[map[string]any](t, body); answer["revision"] != float64(1) || answer["changed"] != false {
		t.Fatalf("PUT /v1/groups of the same set read later = %s, want revision 1, unchanged", body)
	}
	ts.awaitValue(t, memberKey, member, *automatic.GrantID, "TEAM_TOKEN", "team-token-v1")
}
