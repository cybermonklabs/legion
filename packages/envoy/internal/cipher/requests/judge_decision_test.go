// packages/envoy/internal/cipher/requests/judge_decision_test.go
// The model judge's own decisions against the real database: what an approval of its leaves on
// the record, the request and the grant, what a verdict that decides nothing leaves, what its
// keys' judge tags refuse it, and what happens when a person and the judge both answer one request.
package requests

import (
	"crypto/ecdsa"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

// judgeModel is the model deciding in these tests; every judge actor they expect is
// record.JudgeActor of it.
const judgeModel = "claude-opus-4-6"

// adminSecret is a valid human-only administrator fixture. Judge-tier admin
// metadata is refused by the loader, not used to bypass its runtime defense.
const adminSecretName = "ADMIN_CONSOLE_KEY"

func adminSecret() memory.Secret {
	s := policytest.ListedSecret(adminSecretName, fixtureOperator, policy.TierHuman, fixtureOperator, "admin-v1")
	s.Tags[policy.TagAdmin] = policy.AdminTrue
	return s
}

// federationSecretName is a human-tier federation credential.
const federationSecretName = "FEDERATION_ADMIN_KEY"

func federationSecret() memory.Secret {
	return policytest.TypeSecret(federationSecretName, fixtureOperator, policy.TierHuman, policy.TypeAnthropicFederation, policytest.TypeValue(policy.TypeAnthropicFederation))
}

// newJudgeFixture supplies valid judge-tier metadata. New Create calls write v2;
// pendingJudgeable explicitly models a legacy whole-record writer.
func newJudgeFixture(t *testing.T) (*Machine, string, *ecdsa.PrivateKey) {
	t.Helper()
	m, enrollmentID, key, _ := newFixture(t)
	policytest.JudgeTags(t, fixtureStore(m), m.Policy, "DEEL_API_KEY", 900, "")
	policytest.JudgeTags(t, fixtureStore(m), m.Policy, "SHARED_KEY", 900, "")
	m.Judge = func(PendingRequest) {}
	return m, enrollmentID, key
}

// signJudgeable signs an agent_secret request object over names with the reason and the lifetime
// the judge reads: a reason naming a Dispatch issue and a lifetime inside the key's judge tag are
// two of the three things record.MayJudge asks for, and the tests below move each of them.
func signJudgeable(t *testing.T, m *Machine, key *ecdsa.PrivateKey, reason string, lifetime int, names ...string) string {
	t.Helper()
	details := make([]record.AuthorizationDetail, len(names))
	for i, n := range names {
		details[i] = record.AuthorizationDetail{Type: record.KindAgentSecret, Identifier: n, Actions: []string{"inject"}}
	}
	compact, err := record.Sign(key, m.Audience, details, reason, "", &lifetime, time.Now())
	if err != nil {
		t.Fatalf("record.Sign: %v", err)
	}
	return compact
}

// pendingJudgeable is the legacy-writer fixture for whole-record regressions.
// It writes a real signed v1 request through the ordinary writer, then records
// the original judge hold as an old judge-enabled writer did. No production
// flag opts out of per-key mode, and every original whole-record assertion stays.
func pendingJudgeable(t *testing.T, m *Machine, enrollmentID string, key *ecdsa.PrivateKey, reason string, lifetime int, names ...string) Request {
	t.Helper()
	hook := m.Judge
	m.Judge = nil
	req, err := m.Create(t.Context(), enrollmentID, signJudgeable(t, m, key, reason, lifetime, names...), "")
	m.Judge = hook
	if err != nil || req.RecordID == nil || req.State != "pending" {
		t.Fatalf("Create(%v) = %+v, %v; want a pending request", names, req, err)
	}
	if hook != nil && m.judgeDecides(m.Policy.Get(), req.Secrets) {
		if _, err := m.Store.Pool.Exec(t.Context(), `update requests set judge_until=created_at+interval '2 minutes' where id=$1 and decision_mode='legacy'`, req.ID); err != nil {
			t.Fatal(err)
		}
		req.JudgeDeciding = true
		hook(PendingRequest{RecordID: *req.RecordID, RequestID: req.ID, EnrollmentID: enrollmentID, Secrets: names, Decided: decidedNames(req.Secrets), LifetimeSeconds: req.LifetimeSeconds, Reason: reason, Approver: deref(req.Approver)})
	}
	return req
}

// keyedPendingJudgeable uses the live writer and preserves a caller's evidence reason.
func keyedPendingJudgeable(t *testing.T, m *Machine, enrollmentID string, key *ecdsa.PrivateKey, reason string, lifetime int, names ...string) Request {
	t.Helper()
	req, err := m.Create(t.Context(), enrollmentID, signJudgeable(t, m, key, reason, lifetime, names...), "")
	if err != nil || req.RecordID == nil || req.State != "pending" || !req.JudgeDeciding {
		t.Fatalf("live judge Create = %+v, %v", req, err)
	}
	return req
}

// decided is everything one record's decision wrote that a judge's approval must get right: its
// terminal decision events, the login and actor of the one it has (login nil for the judge), the
// request's own state and decided_by, and the approver of every grant the request produced.
type decided struct {
	events    int
	login     *string
	actor     string
	state     string
	decidedBy string
	approvers []string
}

func readDecided(t *testing.T, m *Machine, recordID string) decided {
	t.Helper()
	var d decided
	if err := m.Store.Pool.QueryRow(t.Context(),
		`select count(*), min(login), coalesce(min(actor),'') from credential_request_events where record_id=$1`, recordID).
		Scan(&d.events, &d.login, &d.actor); err != nil {
		t.Fatalf("read decision events: %v", err)
	}
	if err := m.Store.Pool.QueryRow(t.Context(),
		`select state, coalesce(decided_by,'') from requests where record_id=$1`, recordID).
		Scan(&d.state, &d.decidedBy); err != nil {
		t.Fatalf("read request row: %v", err)
	}
	rows, err := m.Store.Pool.Query(t.Context(),
		`select g.approver from grants g join requests r on r.id=g.request_id where r.record_id=$1 order by g.id`, recordID)
	if err != nil {
		t.Fatalf("read grants: %v", err)
	}
	if d.approvers, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		t.Fatalf("read grants: %v", err)
	}
	return d
}

// judgedRows is every request.judged audit row of a record's request, as actor, the grant it
// names (empty for none), the verdict its detail carries and what that detail says the
// transaction applied ("true", "false", or "" for a row with no such key).
type judgedRow struct {
	actor   string
	grantID string
	verdict string
	applied string
}

func readJudged(t *testing.T, m *Machine, recordID string) []judgedRow {
	t.Helper()
	rows, err := m.Store.Pool.Query(t.Context(),
		`select a.actor, coalesce(a.grant_id::text,''), coalesce(a.detail->>'verdict',''), coalesce(a.detail->>'applied','') from audit a
			join requests r on r.id=a.request_id where r.record_id=$1 and a.kind='request.judged' order by a.id`, recordID)
	if err != nil {
		t.Fatalf("read request.judged rows: %v", err)
	}
	judged, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (judgedRow, error) {
		var j judgedRow
		return j, row.Scan(&j.actor, &j.grantID, &j.verdict, &j.applied)
	})
	if err != nil {
		t.Fatalf("read request.judged rows: %v", err)
	}
	return judged
}

// auditKinds is the audit kinds one record's request carries, in the order they were written.
func auditKinds(t *testing.T, m *Machine, recordID string) []string {
	t.Helper()
	rows, err := m.Store.Pool.Query(t.Context(),
		`select a.kind from audit a join requests r on r.id=a.request_id where r.record_id=$1 order by a.id`, recordID)
	if err != nil {
		t.Fatalf("read audit kinds: %v", err)
	}
	kinds, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read audit kinds: %v", err)
	}
	return kinds
}
