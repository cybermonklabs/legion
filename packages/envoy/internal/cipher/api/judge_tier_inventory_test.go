// packages/envoy/internal/cipher/api/judge_tier_inventory_test.go
//
// TestJudgeTierConsumerInventory walks one judge-tier key through every broker consumer of the
// effective tier: settings, create, held presentation, the final model decision, the aggregate
// chain, Values, AirlockValues, live-grant reuse and the proxy's cached connection. Each consumer
// first admits the key under judge tier. Then the key is retiered human, and each consumer must
// refuse it or omit it. Restoring judge tier must not revive the ended grant.
package api_test

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
)

func TestJudgeTierConsumerInventory(t *testing.T) {
	t.Parallel()
	const guidance = "grant for payroll export"
	ts := newProxiedTestServer(t, []string{"DEEL_API_KEY"}, func(d *api.Deps) {
		tagJudge(t, d, "DEEL_API_KEY", 600, guidance)
		d.Machine.Judge = func(requests.PendingRequest) {}
	})
	settings := func() (map[string]settingsJudgeKey, string) {
		t.Helper()
		code, body := ts.req(t, http.MethodGet, "/v1/settings", nil, nil)
		if code != http.StatusOK {
			t.Fatalf("GET /v1/settings = %d %s", code, body)
		}
		return decode[struct {
			JudgeKeys map[string]settingsJudgeKey `json:"judge_keys"`
		}](t, body).JudgeKeys, string(body)
	}

	// Settings: the effective tier, cap, origin and guidance, and no value.
	keys, body := settings()
	if entry, ok := keys["DEEL_API_KEY"]; !ok || entry.Tier != policy.TierJudge || entry.MaxGrant != "10m0s" || entry.MaxGrantFrom != "source" || entry.Seconds != 600 || entry.Guidance != guidance {
		t.Fatalf("settings judge_keys[DEEL_API_KEY] = %+v (present %v)", entry, ok)
	}
	if value, _ := ts.Secrets.Get(policytest.ID("DEEL_API_KEY")); strings.Contains(body, value.Value) {
		t.Fatal("settings carried the stored value")
	}

	// Create and held presentation: no approve_url, no pending-list entry, no decision route.
	enr, sessionKey := ts.newSessionEnrollment(t, "session-"+t.Name(), testApprover)
	status, created, raw := ts.createFor(t, sessionKey, enr, "export payroll", 600, "DEEL_API_KEY")
	if status != http.StatusOK || created.State != "pending" || created.RecordID == nil || created.ApproveURL != nil || created.JudgeDeciding == nil || !*created.JudgeDeciding {
		t.Fatalf("create = %d %s; want a judge-held request with no approve_url", status, raw)
	}
	status, raw = ts.session(t, sessionKey, enr, http.MethodGet, "/v1/requests/"+created.RequestID, nil)
	if st := decode[wireRequestStatus](t, raw); status != http.StatusOK || st.ApproveURL != nil || st.JudgeDeciding == nil || !*st.JudgeDeciding {
		t.Fatalf("status while held = %d %s", status, raw)
	}
	if _, pending := ts.ui(t, http.MethodGet, "/v1/pending?approver="+testApprover, nil); strings.Contains(string(pending), *created.RecordID) {
		t.Fatalf("the held request is listed in /v1/pending: %s", pending)
	}
	for _, action := range []string{"approve", "deny"} {
		code, refused := ts.ui(t, http.MethodPost, "/v1/credential-requests/"+*created.RecordID+"/"+action, map[string]any{"approver": testApprover})
		if refusal := decode[wirePageRefusal](t, refused); code != http.StatusForbidden || refusal.Code != "JUDGE_DECIDES" || refusal.ApproveURL != "" {
			t.Fatalf("%s while held = %d %s; want 403 JUDGE_DECIDES", action, code, refused)
		}
	}

	// The final model decision and the aggregate chain, which names the judge as the key's actor.
	_, shown, err := ts.machine.KeyScope(t.Context(), *created.RecordID, "DEEL_API_KEY")
	if err != nil {
		t.Fatalf("KeyScope: %v", err)
	}
	claim, err := ts.machine.ClaimJudgeKey(t.Context(), *created.RecordID, "DEEL_API_KEY", shown)
	if err != nil {
		t.Fatalf("ClaimJudgeKey: %v", err)
	}
	const model = "claude-opus-4-6"
	decided, err := ts.machine.ApplyJudgeKeyResult(t.Context(), claim, requests.JudgeKeyResult{Model: model, Purpose: "ordinary", Verdict: "grant", Reason: "meets the payroll export guidance"})
	if err != nil || decided.State != "granted" || decided.GrantID == "" || decided.AggregateRecordID == "" {
		t.Fatalf("ApplyJudgeKeyResult = %+v, %v; want a granted aggregate", decided, err)
	}
	verified, err := ts.machine.Chain.VerifyAggregate(t.Context(), decided.AggregateRecordID)
	if err != nil || len(verified.Keys) != 1 || verified.Keys[0].Event.Actor != record.JudgeActor(model) {
		t.Fatalf("VerifyAggregate = %+v, %v", verified, err)
	}

	// Values hands the session a placeholder; AirlockValues hands the proxy the real value.
	status, raw = ts.session(t, sessionKey, enr, http.MethodPost, "/v1/grants/"+decided.GrantID+"/values", nil)
	released := decode[wireAirlockValues](t, raw)
	if status != http.StatusOK || len(released.Values) != 0 || released.Airlock == nil || released.Airlock.ProxyPassword == "" || released.Airlock.Names["DEEL_API_KEY"].Value == "" {
		t.Fatalf("Values = %d %s; want the airlock placeholder and proxy password", status, raw)
	}
	placeholder := released.Airlock.Names["DEEL_API_KEY"].Value
	stored, _, err := ts.machine.AirlockValues(t.Context(), decided.GrantID)
	if err != nil || stored["DEEL_API_KEY"].Slots["value"] == "" || stored["DEEL_API_KEY"].Slots["value"] == placeholder {
		t.Fatalf("AirlockValues = %+v, %v; want the stored value", stored, err)
	}

	// The proxy's cached connection and the enrollment's proxy grants.
	if conn, err := ts.machine.AirlockConnection(t.Context(), released.Airlock.ProxyPassword); err != nil || conn.GrantID != decided.GrantID {
		t.Fatalf("AirlockConnection = %+v, %v; want grant %s", conn, err, decided.GrantID)
	}
	if conns, err := ts.machine.ProxyGrantsOfEnrollment(t.Context(), enr, "", []string{"DEEL_API_KEY"}); err != nil || len(conns) != 1 || conns[0].GrantID != decided.GrantID {
		t.Fatalf("ProxyGrantsOfEnrollment = %+v, %v", conns, err)
	}

	// Reuse: the same names and lifetime are answered with the live grant.
	status, reused, raw := ts.createFor(t, sessionKey, enr, "export payroll again", 600, "DEEL_API_KEY")
	if status != http.StatusOK || reused.State != "granted" || reused.GrantID == nil || *reused.GrantID != decided.GrantID {
		t.Fatalf("reuse = %d %s; want the live grant %s", status, raw, decided.GrantID)
	}

	// Retier the key human. Every consumer refuses the judged grant or omits the key.
	ts.Secrets.Put(policytest.Proxied(policytest.Secret("DEEL_API_KEY", testApprover, policy.TierHuman, "deel-v1"), "example"))
	if err := ts.machine.Policy.Refresh(t.Context()); err != nil {
		t.Fatalf("policy refresh after the retier: %v", err)
	}
	if keys, _ := settings(); len(keys) != 0 {
		t.Fatalf("settings judge_keys after the retier = %+v; want none", keys)
	}
	if _, err := ts.machine.Chain.VerifyAggregate(t.Context(), decided.AggregateRecordID); !errors.Is(err, record.ErrChainBroken) {
		t.Fatalf("VerifyAggregate after the retier = %v; want ErrChainBroken", err)
	}
	if status, raw = ts.session(t, sessionKey, enr, http.MethodPost, "/v1/grants/"+decided.GrantID+"/values", nil); status == http.StatusOK {
		t.Fatalf("Values after the retier = %d %s; want a refusal", status, raw)
	}
	if _, _, err := ts.machine.AirlockValues(t.Context(), decided.GrantID); err == nil {
		t.Fatal("AirlockValues after the retier released a value")
	}
	if _, err := ts.machine.AirlockConnection(t.Context(), released.Airlock.ProxyPassword); err == nil {
		t.Fatal("AirlockConnection after the retier admitted the cached connection")
	}

	// Restore judge tier. The ended grant stays ended: the same request is held again.
	ts.Secrets.Put(policytest.Proxied(policytest.Judged(policytest.Secret("DEEL_API_KEY", testApprover, policy.TierJudge, "deel-v1"), 600, guidance), "example"))
	if err := ts.machine.Policy.Refresh(t.Context()); err != nil {
		t.Fatalf("policy refresh after the restore: %v", err)
	}
	status, fresh, raw := ts.createFor(t, sessionKey, enr, "export payroll after the restore", 600, "DEEL_API_KEY")
	if status != http.StatusOK || fresh.State != "pending" || (fresh.GrantID != nil && *fresh.GrantID == decided.GrantID) {
		t.Fatalf("request after the restore = %d %s; want a new held request, not the ended grant %s", status, raw, decided.GrantID)
	}
}
