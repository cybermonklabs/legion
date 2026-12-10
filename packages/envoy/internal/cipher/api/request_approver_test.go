// request_approver_test.go pins the approver POST /v1/requests and GET /v1/requests/{id} answer:
// whom the request's credential-request record names to decide it, a person's login or anyone
// signed in to the broker's approval page, so the asking session can tell whom it waits on. A
// request no person decides answers null.
package api_test

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"net/http"
	"net/url"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

// approverService is the one service newApproverTestServer registers, and SERVICE_KEY's owner.
const approverService = "example-service"

// newApproverTestServer is newTestServer plus SERVICE_KEY, an agent-tier secret approverService
// owns, with approverService registered to pods running as workerAccount, as BROKER_SERVICES
// registers a service.
func newApproverTestServer(t *testing.T) *testServer {
	t.Helper()
	return newTestServerWith(t, func(d *api.Deps) {
		local := d.Machine.Secrets.(*memory.Store)
		local.Put(policytest.Secret("SERVICE_KEY", approverService, policy.TierAgent, "service-v1"))
		cur := policytest.Roll(t, d.Machine.Policy, local, d.Machine.Store, policytest.ProfilesFile(), approverService)
		d.Policy, d.Machine.Policy, d.MachineLogin.Policy = cur, cur, cur
		d.Machine.ServicesByAccount = map[string]string{workerAccount: approverService}
	})
}

// newServicePod inserts a live pod enrollment under a launcher credential naming approverService,
// running as workerAccount: the pod a service's launcher enrolls, whose service owns its secrets.
func (ts *testServer) newServicePod(t *testing.T) (id string, key *ecdsa.PrivateKey) {
	t.Helper()
	ctx := context.Background()
	key = newSigningKey(t)
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatalf("thumbprint: %v", err)
	}
	credentialID := uuid.New()
	if _, err := ts.Store.Pool.Exec(ctx, `insert into launcher_credentials (id, service, host, key_thumbprint, public_jwk, expires_at)
		values ($1,$2,'cluster.example',$3,'{}'::jsonb, now() + interval '30 days')`, credentialID, approverService, uuid.NewString()); err != nil {
		t.Fatalf("insert launcher_credentials: %v", err)
	}
	id = uuid.NewString()
	if _, err := ts.Store.Pool.Exec(ctx, `insert into enrollments (id, kind, runtime_id, thumbprint, subject, launcher_credential_id, lease_expires_at)
		values ($1,'pod',$2,$3,$4,$5, now() + interval '1 hour')`, id, uuid.NewString(), thumbprint, workerAccount, credentialID); err != nil {
		t.Fatalf("insert enrollments: %v", err)
	}
	return id, key
}

// approverAnswer is the fields of a request answer this file reads. Approver is the field's raw
// JSON: nil when the body has no approver, `null` when it is null, and the quoted login otherwise.
type approverAnswer struct {
	RequestID string          `json:"request_id"`
	State     string          `json:"state"`
	RecordID  *string         `json:"record_id"`
	Coalesced bool            `json:"coalesced"`
	Approver  json.RawMessage `json:"approver"`
}

// approverJSON is login as the approver field carries it: a JSON string, or null for "".
func approverJSON(login string) string {
	if login == "" {
		return "null"
	}
	quoted, _ := json.Marshal(login)
	return string(quoted)
}

// ask posts a request for names as the session, failing t on anything but 200.
func (ts *testServer) ask(t *testing.T, key *ecdsa.PrivateKey, enrollmentID string, names ...string) approverAnswer {
	t.Helper()
	status, body := ts.session(t, key, enrollmentID, http.MethodPost, "/v1/requests",
		map[string]any{"request": signAgentSecretRequest(t, key, ts.URL, "need it", names...), "session_id": nil})
	if status != http.StatusOK {
		t.Fatalf("POST /v1/requests %v = %d: %s", names, status, body)
	}
	return decode[approverAnswer](t, body)
}

// statusOf reads GET /v1/requests/{id} as the session, failing t on anything but 200.
func (ts *testServer) statusOf(t *testing.T, key *ecdsa.PrivateKey, enrollmentID, requestID string) (approverAnswer, []byte) {
	t.Helper()
	status, body := ts.session(t, key, enrollmentID, http.MethodGet, "/v1/requests/"+requestID, nil)
	if status != http.StatusOK {
		t.Fatalf("GET /v1/requests/%s = %d: %s", requestID, status, body)
	}
	return decode[approverAnswer](t, body), body
}

// TestARequestNamesWhomItWaitsOn pins approver on both answers: a request for a person's
// human-tier secret names that person, the same login its record names; one for a shared
// human-tier secret names record.AnyoneApprover; and a request the policy decided at once - an
// agent-tier secret its session gets without asking, a service's secret granted to that service's
// pod, or a service's secret denied to a person's session - answers approver null, present.
func TestARequestNamesWhomItWaitsOn(t *testing.T) {
	t.Parallel()
	ts := newApproverTestServer(t)
	person, personKey := ts.newSessionEnrollment(t, "session-"+t.Name(), "carol@example.com")
	pod, podKey := ts.newServicePod(t)
	for _, c := range []struct {
		name       string
		enrollment string
		key        *ecdsa.PrivateKey
		secret     string
		state      string
		approver   string // "" for null
	}{
		{"a person's human-tier secret", person, personKey, "DEEL_API_KEY", "pending", testApprover},
		{"a shared human-tier secret", person, personKey, "SHARED_KEY", "pending", record.AnyoneApprover},
		{"a shared agent-tier secret", person, personKey, "WORKER_TOKEN", "granted", ""},
		{"a service's secret, to its pod", pod, podKey, "SERVICE_KEY", "granted", ""},
		{"a service's secret, to a person", person, personKey, "SERVICE_KEY", "denied", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			want := approverJSON(c.approver)
			created := ts.ask(t, c.key, c.enrollment, c.secret)
			if created.State != c.state || string(created.Approver) != want {
				t.Fatalf("POST /v1/requests %s = state %q approver %q; want state %q approver %s",
					c.secret, created.State, created.Approver, c.state, want)
			}
			read, body := ts.statusOf(t, c.key, c.enrollment, created.RequestID)
			if read.State != c.state || string(read.Approver) != want {
				t.Fatalf("GET /v1/requests/{id} for %s = %s; want state %q approver %s", c.secret, body, c.state, want)
			}
			if c.approver == "" {
				return
			}
			if got := ts.record(t, *created.RecordID).Approver; got != c.approver {
				t.Fatalf("record %s names approver %q; the request answered %q", *created.RecordID, got, c.approver)
			}
		})
	}
}

// TestARequestKeepsTheApproverItsRecordNamesAfterTheOwnerChanges pins that approver is read from
// the request's record, which the Inbox lists, never from the current policy: a request made while
// its secret was one person's still answers that person once the secret's owner tag names another,
// on its own status and on the same session's identical request, which joins it; the record stays
// on the first owner's pending list and off the new owner's; that first owner may still deny it,
// and the denied request still names them; and a new session's request, which the current policy
// decides, names the new owner.
func TestARequestKeepsTheApproverItsRecordNamesAfterTheOwnerChanges(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	const newOwner = "bob@example.com"
	session, sessionKey := ts.newSessionEnrollment(t, "session-"+t.Name(), "carol@example.com")
	first := ts.ask(t, sessionKey, session, "DEEL_API_KEY")
	owner, wantOwner := testApprover, approverJSON(testApprover)
	if first.State != "pending" || string(first.Approver) != wantOwner {
		t.Fatalf("POST /v1/requests DEEL_API_KEY = state %q approver %q; want pending on %s", first.State, first.Approver, owner)
	}

	ts.Secrets.Put(policytest.Secret("DEEL_API_KEY", newOwner, policy.TierHuman, "deel-v1"))
	if status, body := ts.sessionReread(t, "DEEL_API_KEY"); status != http.StatusOK || !decode[wireReread](t, body).Served {
		t.Fatalf("reread DEEL_API_KEY after the owner change = %d %s", status, body)
	}

	if read, body := ts.statusOf(t, sessionKey, session, first.RequestID); read.State != "pending" || string(read.Approver) != wantOwner {
		t.Fatalf("GET /v1/requests/{id} after the owner change = %s; want pending on %s, whom its record names", body, owner)
	}
	again := ts.ask(t, sessionKey, session, "DEEL_API_KEY")
	if !again.Coalesced || again.RequestID != first.RequestID || string(again.Approver) != wantOwner {
		t.Fatalf("the same session asking again = %+v; want it joined to %s, on %s", again, first.RequestID, owner)
	}
	if !pendingFor(t, ts, owner, *first.RecordID) || pendingFor(t, ts, newOwner, *first.RecordID) {
		t.Fatalf("record %s: want it on %s's pending list and off %s's", *first.RecordID, owner, newOwner)
	}
	ts.decide(t, owner, *first.RecordID, false)
	if read, body := ts.statusOf(t, sessionKey, session, first.RequestID); read.State != "denied" || string(read.Approver) != wantOwner {
		t.Fatalf("GET /v1/requests/{id} once denied = %s; want denied, still naming %s", body, owner)
	}

	other, otherKey := ts.newSessionEnrollment(t, "session-other-"+t.Name(), "carol@example.com")
	fresh := ts.ask(t, otherKey, other, "DEEL_API_KEY")
	if fresh.State != "pending" || string(fresh.Approver) != approverJSON(newOwner) {
		t.Fatalf("a new session's request after the owner change = state %q approver %q; want pending on %s", fresh.State, fresh.Approver, newOwner)
	}
}

// TestAPerKeyRequestNamesNoApprover pins approver null on both answers of a per-key request
// (decision_mode per-key), while the judge holds it and once its key is its person's to decide: its
// record names record.AggregateApprover, which is no person, and each key names its own approver in
// keys. An agent-secrets of an earlier release reads no decision_mode and would print the
// placeholder as whom the request waits on; with null it says the broker does not say whose. A
// request decided whole on the same broker still names its person.
func TestAPerKeyRequestNamesNoApprover(t *testing.T) {
	t.Parallel()
	ts := newTestServerWith(t, withJudge(t))
	session, key := ts.newSessionEnrollment(t, "session-"+t.Name(), "carol@example.com")
	type perKeyAnswer struct {
		RequestID     string          `json:"request_id"`
		State         string          `json:"state"`
		RecordID      *string         `json:"record_id"`
		Approver      json.RawMessage `json:"approver"`
		ApproveURL    *string         `json:"approve_url"`
		JudgeDeciding bool            `json:"judge_deciding"`
		DecisionMode  string          `json:"decision_mode"`
		Keys          []struct {
			Name     string `json:"name"`
			Approver string `json:"approver"`
		} `json:"keys"`
	}
	status, body := ts.session(t, key, session, http.MethodPost, "/v1/requests",
		map[string]any{"request": signAgentSecretRequestFor(t, key, ts.URL, "export the payroll", 600, "DEEL_API_KEY"), "session_id": nil})
	created := decode[perKeyAnswer](t, body)
	if status != http.StatusOK || created.State != "pending" || !created.JudgeDeciding || created.DecisionMode != "per-key" || created.RecordID == nil ||
		string(created.Approver) != "null" || len(created.Keys) != 1 || created.Keys[0].Name != "DEEL_API_KEY" || created.Keys[0].Approver != testApprover {
		t.Fatalf("POST /v1/requests for a judge key = %d %s; want pending, held, per-key, approver null and its one key's approver %s", status, body, testApprover)
	}
	read := func(what string, held bool) {
		t.Helper()
		got, body := ts.statusOf(t, key, session, created.RequestID)
		answer := decode[perKeyAnswer](t, body)
		if string(got.Approver) != "null" || answer.DecisionMode != "per-key" || answer.JudgeDeciding != held || (answer.ApproveURL != nil) == held ||
			len(answer.Keys) != 1 || answer.Keys[0].Approver != testApprover {
			t.Fatalf("GET /v1/requests/{id} %s = %s; want approver null, per-key, judge_deciding %t, and its one key's approver %s", what, body, held, testApprover)
		}
	}
	read("while the judge holds it", true)
	if _, err := ts.machine.HandOverJudgeKeys(t.Context(), *created.RecordID, nil, "the judge could not decide it", false); err != nil {
		t.Fatalf("hand the key to its person: %v", err)
	}
	read("once its key is its person's", false)

	ts.Secrets.Put(policytest.Secret("REVIEW_KEY", testApprover, policy.TierHuman, "review-v1"))
	if err := ts.machine.Policy.Refresh(t.Context()); err != nil {
		t.Fatalf("policy refresh after REVIEW_KEY: %v", err)
	}
	whole := ts.ask(t, key, session, "REVIEW_KEY")
	if whole.State != "pending" || string(whole.Approver) != approverJSON(testApprover) {
		t.Fatalf("POST /v1/requests REVIEW_KEY = state %q approver %q; want pending on %s", whole.State, whole.Approver, testApprover)
	}
	if got, body := ts.statusOf(t, key, session, whole.RequestID); string(got.Approver) != approverJSON(testApprover) || decode[perKeyAnswer](t, body).DecisionMode != "" {
		t.Fatalf("GET /v1/requests/{id} for REVIEW_KEY = %s; want it on %s, decided whole", body, testApprover)
	}
}

// pendingFor reports whether GET /v1/pending lists recordID for approver.
func pendingFor(t *testing.T, ts *testServer, approver, recordID string) bool {
	t.Helper()
	status, body := ts.ui(t, http.MethodGet, "/v1/pending?approver="+url.QueryEscape(approver), nil)
	if status != http.StatusOK {
		t.Fatalf("GET /v1/pending?approver=%s = %d: %s", approver, status, body)
	}
	for _, p := range decode[struct {
		Pending []wirePendingEntry `json:"pending"`
	}](t, body).Pending {
		if p.RecordID == recordID {
			return true
		}
	}
	return false
}
