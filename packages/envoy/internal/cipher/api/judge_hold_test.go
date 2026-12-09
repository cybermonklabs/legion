// packages/envoy/internal/cipher/api/judge_hold_test.go
// What the broker's answers say about a request for keys the model judge decides — held for the
// judge, linking no approval page, refused by the decision routes — and what GET /v1/settings
// says about which keys those are and on what guidance.
package api_test

import (
	"crypto/ecdsa"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

// tagJudge writes validated judge-tier metadata on the server d builds and refreshes policy.
func tagJudge(t *testing.T, d *api.Deps, name string, seconds int, guidance string) {
	t.Helper()
	local, isMemory := d.Machine.Secrets.(*memory.Store)
	if !isMemory {
		t.Fatalf("the test server's store is %T, not the memory store its fixture holds", d.Machine.Secrets)
	}
	policytest.JudgeTags(t, local, d.Policy, name, seconds, guidance)
}

// judgeTags gives the owned and shared keys judge tier, guidance and explicit caps.
func judgeTags(t *testing.T, d *api.Deps) {
	t.Helper()
	tagJudge(t, d, "DEEL_API_KEY", 900, "grant for the payroll export job")
	tagJudge(t, d, "SHARED_KEY", 300, "")
}

// withJudge wires a judge to the server's machine, with the tags judgeTags writes.
func withJudge(t *testing.T) func(*api.Deps) {
	return func(d *api.Deps) {
		judgeTags(t, d)
		d.Machine.Judge = func(requests.PendingRequest) {}
	}
}

// withTagsAndNoJudge is withJudge's tags on a broker that runs no judge.
func withTagsAndNoJudge(t *testing.T) func(*api.Deps) {
	return func(d *api.Deps) { judgeTags(t, d) }
}

// createFor signs and sends one request for names from the session, answering its status code and
// its create answer.
func (ts *testServer) createFor(t *testing.T, sessionKey *ecdsa.PrivateKey, enrollmentID, reason string, lifetime int, names ...string) (int, wireCreateRequestResponse, []byte) {
	t.Helper()
	status, body := ts.session(t, sessionKey, enrollmentID, http.MethodPost, "/v1/requests",
		map[string]any{"request": signAgentSecretRequestFor(t, sessionKey, ts.URL, reason, lifetime, names...), "session_id": nil})
	return status, decode[wireCreateRequestResponse](t, body), body
}

// ownCard is a request testApprover decides on ts: one for REVIEW_KEY, a human-tier key
// testApprover owns and no judge decides, from a session of its own. It answers the request's
// record id.
func (ts *testServer) ownCard(t *testing.T) string {
	t.Helper()
	ts.Secrets.Put(policytest.Secret("REVIEW_KEY", testApprover, policy.TierHuman, "review-v1"))
	if err := ts.machine.Policy.Refresh(t.Context()); err != nil {
		t.Fatalf("policy refresh after REVIEW_KEY: %v", err)
	}
	enrollmentID, sessionKey := ts.newSessionEnrollment(t, "own-card-"+t.Name(), testApprover)
	status, card, body := ts.createFor(t, sessionKey, enrollmentID, "review the payroll export", 600, "REVIEW_KEY")
	if status != http.StatusOK || card.State != "pending" || card.RecordID == nil || card.JudgeDeciding != nil {
		t.Fatalf("the person's own request = %d %s; want a pending card its person decides", status, body)
	}
	return *card.RecordID
}

// requireListedWithout reads GET /v1/pending for testApprover, which must answer 200 and list own,
// a record of testApprover's, so the list read is that person's list; held must not be on it.
func (ts *testServer) requireListedWithout(t *testing.T, own, held string) {
	t.Helper()
	var ids []string
	for _, row := range ts.pendingOf(t, "") {
		ids = append(ids, row.RecordID)
	}
	if !slices.Contains(ids, own) {
		t.Fatalf("GET /v1/pending lists %v; want the person's own record %s, so the read is that person's list", ids, own)
	}
	if slices.Contains(ids, held) {
		t.Fatalf("GET /v1/pending lists %v; want the held record %s on nobody's list", ids, held)
	}
}

// TestARequestTheJudgeHoldsLinksNoPage: the create answer and the status answer of a request for a
// key the judge decides say the judge is deciding it and carry no approval page — there is nothing
// for a person to approve — and the person's pending list does not show it. No reason cites
// anything. The same request on a broker that runs no judge is an ordinary card, with its page.
func TestARequestTheJudgeHoldsLinksNoPage(t *testing.T) {
	t.Parallel()
	ts := newTestServerWith(t, withJudge(t))
	enrollmentID, sessionKey := ts.newSessionEnrollment(t, "session-"+t.Name(), testApprover)
	status, held, body := ts.createFor(t, sessionKey, enrollmentID, "export the payroll", 600, "DEEL_API_KEY")
	if status != http.StatusOK || held.State != "pending" || held.ApproveURL != nil || held.JudgeDeciding == nil || !*held.JudgeDeciding {
		t.Fatalf("the create answer = %d %s; want pending, judge_deciding true and no approve_url", status, body)
	}
	code, body := ts.session(t, sessionKey, enrollmentID, http.MethodGet, "/v1/requests/"+held.RequestID, nil)
	got := decode[wireRequestStatus](t, body)
	if code != http.StatusOK || got.ApproveURL != nil || got.JudgeDeciding == nil || !*got.JudgeDeciding {
		t.Fatalf("the status = %d %s; want judge_deciding true and no approve_url", code, body)
	}
	ts.requireListedWithout(t, ts.ownCard(t), *held.RecordID)

	plain := newTestServerWith(t, withTagsAndNoJudge(t))
	enrollmentID, sessionKey = plain.newSessionEnrollment(t, "session-"+t.Name()+"-plain", testApprover)
	status, card, body := plain.createFor(t, sessionKey, enrollmentID, "export the payroll", 600, "DEEL_API_KEY")
	if status != http.StatusOK || card.State != "pending" || card.ApproveURL == nil || card.JudgeDeciding != nil {
		t.Fatalf("the create answer on a broker with no judge = %d %s; want an ordinary card with its approve_url", status, body)
	}
}

// TestAJudgeKeysLongerLifetimeIsRefusedWhenWritten: a judge key grants at most its own judge
// seconds, and a request that asks for longer is refused in its create answer, naming the --ttl
// that would do, as a max-grant tag refuses one. Nothing waits for anybody.
func TestAJudgeKeysLongerLifetimeIsRefusedWhenWritten(t *testing.T) {
	t.Parallel()
	ts := newTestServerWith(t, withJudge(t))
	enrollmentID, sessionKey := ts.newSessionEnrollment(t, "session-"+t.Name(), testApprover)
	status, _, body := ts.createFor(t, sessionKey, enrollmentID, "read the shared key", 600, "SHARED_KEY")
	refusal := decode[wireError](t, body)
	if status != http.StatusBadRequest || refusal.Code != "GRANT_REQUIRES_LIFETIME" || !strings.Contains(refusal.Error, "--ttl 5m") {
		t.Fatalf("a request for 600 seconds of a key whose judge grants 300 = %d %s; want 400 GRANT_REQUIRES_LIFETIME naming --ttl 5m", status, body)
	}
}

// TestTheDecisionRoutesRefuseARecordTheJudgeHolds: POST /v1/credential-requests/{record}/approve
// and /deny, which refuse every secret request, refuse one the model judge holds by saying so —
// 403 JUDGE_DECIDES — and never with the approval page they name for a request a person decides,
// which a card on a broker with no judge still gets. Nothing is written.
func TestTheDecisionRoutesRefuseARecordTheJudgeHolds(t *testing.T) {
	t.Parallel()
	ts := newTestServerWith(t, withJudge(t))
	enrollmentID, sessionKey := ts.newSessionEnrollment(t, "session-"+t.Name(), testApprover)
	status, held, body := ts.createFor(t, sessionKey, enrollmentID, "export the payroll", 600, "DEEL_API_KEY")
	if status != http.StatusOK || held.RecordID == nil {
		t.Fatalf("POST /v1/requests = %d %s; want a pending request", status, body)
	}
	for _, route := range []string{"approve", "deny"} {
		status, body := ts.ui(t, http.MethodPost, "/v1/credential-requests/"+*held.RecordID+"/"+route, map[string]any{"approver": testApprover})
		refusal := decode[wirePageRefusal](t, body)
		if status != http.StatusForbidden || refusal.Code != "JUDGE_DECIDES" || refusal.ApproveURL != "" || strings.Contains(string(body), "/approve/") {
			t.Fatalf("%s of the held request = %d %s; want 403 JUDGE_DECIDES and no page", route, status, body)
		}
	}
	code, body := ts.session(t, sessionKey, enrollmentID, http.MethodGet, "/v1/requests/"+held.RequestID, nil)
	if got := decode[wireRequestStatus](t, body); code != http.StatusOK || got.State != "pending" {
		t.Fatalf("after the refused decisions the request reads %d %s; want pending", code, body)
	}

	plain := newTestServer(t)
	enrollmentID, sessionKey = plain.newSessionEnrollment(t, "session-"+t.Name()+"-plain", testApprover)
	_, card, _ := plain.createFor(t, sessionKey, enrollmentID, "export the payroll", 600, "DEEL_API_KEY")
	status, body = plain.ui(t, http.MethodPost, "/v1/credential-requests/"+*card.RecordID+"/approve", map[string]any{"approver": testApprover})
	if refusal := decode[wirePageRefusal](t, body); status != http.StatusForbidden || refusal.Code != "DECIDE_ON_BROKER_PAGE" || refusal.ApproveURL == "" {
		t.Fatalf("approve of a card = %d %s; want 403 DECIDE_ON_BROKER_PAGE naming its page", status, body)
	}
}

// TestTheDecisionRoutesRefuseARecordOfAnotherAudienceAsBefore: a secret request signed for another
// BROKER_PUBLIC_URL, which no read of this broker verifies, is refused 403 by the decision routes
// as every secret request is, never 500: on a broker with a judge, the hold is read and not the
// record, so a held one is JUDGE_DECIDES and any other DECIDE_ON_BROKER_PAGE. Nothing is written.
func TestTheDecisionRoutesRefuseARecordOfAnotherAudienceAsBefore(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		judged bool
		code   string
	}{
		{"held by the judge", true, "JUDGE_DECIDES"},
		{"a person's card", false, "DECIDE_ON_BROKER_PAGE"},
	} {
		t.Run(c.name, func(t *testing.T) {
			adjust := func(*api.Deps) {}
			if c.judged {
				adjust = withJudge(t)
			}
			ts := newTestServerWith(t, adjust)
			enrollmentID, sessionKey := ts.newSessionEnrollment(t, "session-"+t.Name(), testApprover)
			current := ts.machine.Audience
			ts.machine.Audience = "https://the-old-public-url.example"
			stale, err := ts.machine.Create(t.Context(), enrollmentID, signAgentSecretRequestFor(t, sessionKey, ts.machine.Audience, "export the payroll", 600, "DEEL_API_KEY"), "")
			ts.machine.Audience = current
			if err != nil || stale.RecordID == nil || stale.State != "pending" {
				t.Fatalf("Create under the old audience = %+v, %v; want a pending request", stale, err)
			}
			for _, route := range []string{"approve", "deny"} {
				status, body := ts.ui(t, http.MethodPost, "/v1/credential-requests/"+*stale.RecordID+"/"+route, map[string]any{"approver": testApprover})
				if code := decode[wirePageRefusal](t, body).Code; status != http.StatusForbidden || code != c.code {
					t.Fatalf("%s of a record signed for another audience = %d %s; want 403 %s", route, status, body, c.code)
				}
			}
		})
	}
}

// GET /v1/settings reports effective judge policy only while a judge runner is configured, and
// says whether one is (judge).
func TestTheSettingsNameEachJudgeKeyAndItsGuidance(t *testing.T) {
	t.Parallel()
	for _, runner := range []bool{true, false} {
		t.Run(map[bool]string{true: "runner", false: "no-runner"}[runner], func(t *testing.T) {
			adjust := withTagsAndNoJudge(t)
			if runner {
				adjust = withJudge(t)
			}
			ts := newTestServerWith(t, adjust)
			code, body := ts.req(t, http.MethodGet, "/v1/settings", nil, nil)
			answer := decode[struct {
				JudgeKeys map[string]settingsJudgeKey `json:"judge_keys"`
				Judge     *bool                       `json:"judge"`
			}](t, body)
			got := answer.JudgeKeys
			if code != http.StatusOK {
				t.Fatalf("settings = %d %s", code, body)
			}
			if answer.Judge == nil || *answer.Judge != runner {
				t.Fatalf("settings judge = %v; want %v: %s", answer.Judge, runner, body)
			}
			if !runner {
				if len(got) != 0 || strings.Contains(string(body), "judge_keys") {
					t.Fatalf("a broker with no runner lists judge keys: %s", body)
				}
				return
			}
			want := map[string]settingsJudgeKey{
				"DEEL_API_KEY": {Tier: policy.TierJudge, MaxGrant: "15m0s", MaxGrantSource: "DEEL_API_KEY", MaxGrantFrom: "source", Seconds: 900, Guidance: "grant for the payroll export job"},
				"SHARED_KEY":   {Tier: policy.TierJudge, MaxGrant: "5m0s", MaxGrantSource: "SHARED_KEY", MaxGrantFrom: "source", Seconds: 300, Guidance: "grant the work described in the reason"},
			}
			if !maps.Equal(got, want) {
				t.Fatalf("judge_keys = %+v; want %+v", got, want)
			}
		})
	}
	unjudged := newTestServer(t)
	code, body := unjudged.req(t, http.MethodGet, "/v1/settings", nil, nil)
	if code != http.StatusOK || strings.Contains(string(body), "judge_keys") {
		t.Fatalf("settings with no judge-tier key = %d %s; want 200 with no judge_keys", code, body)
	}
}

type settingsJudgeKey struct {
	Tier           string `json:"tier"`
	MaxGrant       string `json:"max_grant"`
	MaxGrantSource string `json:"max_grant_source"`
	MaxGrantFrom   string `json:"max_grant_from"`
	Guidance       string `json:"guidance"`
	Source         string `json:"source"`
	Seconds        int64  `json:"seconds"`
}

func TestTheSettingsNameTheSourceOfAJudgedProfile(t *testing.T) {
	t.Parallel()
	ts := newProfiledTestServer(t, policytest.KindsFile(
		`{"name": "DEEL_READ", "source": "DEEL_API_KEY", "proxy": "example"}`,
	), func(d *api.Deps) {
		local := d.Machine.Secrets.(*memory.Store)
		judged := policytest.Judged(policytest.Secret("DEEL_API_KEY", testApprover, policy.TierJudge, "deel-v1"), 900, "grant for the payroll export job")
		judged.Tags[policy.TagProxy] = "example"
		local.Put(judged)
		local.Put(policytest.Judged(policytest.Secret("SHARED_KEY", policy.OwnerShared, policy.TierJudge, "shared-v1"), 300, "shared guidance"))
		if err := d.Policy.Refresh(t.Context()); err != nil {
			t.Fatalf("policy refresh: %v", err)
		}
		d.Machine.Judge = func(requests.PendingRequest) {}
	})
	code, body := ts.req(t, http.MethodGet, "/v1/settings", nil, nil)
	got := decode[struct {
		JudgeKeys map[string]settingsJudgeKey `json:"judge_keys"`
	}](t, body).JudgeKeys
	want := map[string]settingsJudgeKey{
		"DEEL_READ":  {Tier: policy.TierJudge, MaxGrant: "15m0s", MaxGrantSource: "DEEL_API_KEY", MaxGrantFrom: "source", Seconds: 900, Guidance: "grant for the payroll export job", Source: "DEEL_API_KEY"},
		"SHARED_KEY": {Tier: policy.TierJudge, MaxGrant: "5m0s", MaxGrantSource: "SHARED_KEY", MaxGrantFrom: "source", Seconds: 300, Guidance: "shared guidance"},
	}
	if code != http.StatusOK || !maps.Equal(got, want) {
		t.Fatalf("settings = %d %s; want %+v", code, body, want)
	}
}

func TestSettingsJudgeKeysComeFromTier(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, tier, cap, profile string
		runner                   bool
		want                     map[string]settingsJudgeKey
	}{
		{name: "source", tier: policy.TierJudge, cap: "1.5s", runner: true,
			want: map[string]settingsJudgeKey{"SOURCE_KEY": {Tier: policy.TierJudge, MaxGrant: "1.5s", MaxGrantSource: "SOURCE_KEY", MaxGrantFrom: "source", Guidance: "source guidance", Seconds: 1}}},
		{name: "inherited-profile", tier: policy.TierJudge, cap: "15m", runner: true,
			profile: `{"name":"JUDGED_PROFILE","source":"SOURCE_KEY","proxy":"example"}`,
			want:    map[string]settingsJudgeKey{"JUDGED_PROFILE": {Tier: policy.TierJudge, MaxGrant: "15m0s", MaxGrantSource: "SOURCE_KEY", MaxGrantFrom: "source", Guidance: "source guidance", Source: "SOURCE_KEY", Seconds: 900}}},
		{name: "explicit-profile", tier: policy.TierJudge, cap: "15m", runner: true,
			profile: `{"name":"JUDGED_PROFILE","source":"SOURCE_KEY","proxy":"example","maxGrant":"10m"}`,
			want:    map[string]settingsJudgeKey{"JUDGED_PROFILE": {Tier: policy.TierJudge, MaxGrant: "10m0s", MaxGrantSource: "JUDGED_PROFILE", MaxGrantFrom: "profile", Guidance: "source guidance", Source: "SOURCE_KEY", Seconds: 600}}},
		{name: "agent-source", tier: policy.TierAgent, cap: "15m", runner: true,
			profile: `{"name":"JUDGED_PROFILE","source":"SOURCE_KEY","proxy":"example","tier":"judge","maxGrant":"10m"}`,
			want:    map[string]settingsJudgeKey{"JUDGED_PROFILE": {Tier: policy.TierJudge, MaxGrant: "10m0s", MaxGrantSource: "JUDGED_PROFILE", MaxGrantFrom: "profile", Guidance: "source guidance", Source: "SOURCE_KEY", Seconds: 600}}},
		{name: "own-name-profile", tier: policy.TierJudge, cap: "15m", runner: true,
			profile: `{"name":"SOURCE_KEY","source":"SOURCE_KEY","proxy":"example","maxGrant":"1.5s"}`,
			want:    map[string]settingsJudgeKey{"SOURCE_KEY": {Tier: policy.TierJudge, MaxGrant: "1.5s", MaxGrantSource: "SOURCE_KEY", MaxGrantFrom: "profile", Guidance: "source guidance", Seconds: 1}}},
		{name: "stale-tag", tier: policy.TierHuman, cap: "15m", runner: true},
		{name: "no-runner", tier: policy.TierJudge, cap: "15m"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var file string
			if c.profile != "" {
				file = policytest.KindsFile(c.profile)
			}
			ts := newProfiledTestServer(t, file, func(d *api.Deps) {
				local := d.Machine.Secrets.(*memory.Store)
				source := policytest.Secret("SOURCE_KEY", testApprover, c.tier, "never-in-settings")
				source.Tags[policy.TagMaxGrant], source.Tags[policy.TagGuidance] = c.cap, "source guidance"
				// A stale numeric tag, including malformed data, selects nothing.
				source.Tags["judge"] = "not-a-number"
				if file != "" {
					source.Tags[policy.TagProxy] = "example"
				}
				local.Put(source)
				if err := d.Policy.Refresh(t.Context()); err != nil {
					t.Fatal(err)
				}
				served := "SOURCE_KEY"
				if c.profile != "" && c.name != "own-name-profile" {
					served = "JUDGED_PROFILE"
				}
				if _, ok := d.Policy.Get().Secrets[served]; !ok {
					t.Fatalf("fixture %s is not served: %+v", served, d.Policy.Get().Refused)
				}
				if c.runner {
					d.Machine.Judge = func(requests.PendingRequest) {}
				}
			})
			code, body := ts.req(t, http.MethodGet, "/v1/settings", nil, nil)
			answer := decode[struct {
				JudgeKeys map[string]settingsJudgeKey `json:"judge_keys"`
				Judge     *bool                       `json:"judge"`
			}](t, body)
			if code != http.StatusOK || !maps.Equal(answer.JudgeKeys, c.want) || strings.Contains(string(body), "never-in-settings") {
				t.Fatalf("settings = %d %s; want %+v", code, body, c.want)
			}
			if answer.Judge == nil || *answer.Judge != c.runner {
				t.Fatalf("settings judge = %v; want %v: %s", answer.Judge, c.runner, body)
			}
		})
	}
}
