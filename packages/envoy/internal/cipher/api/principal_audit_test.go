package api_test

import (
	"context"
	"crypto/ecdsa"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/requests"
)

// The person's pod TestARestartWithANewMappingIsFollowedByTheSessionsNextRequest enrols: its
// account, the person its login carried, the person the restarted broker's setting maps the
// account to, and the session it recorded.
const (
	mappingPodAccount = "system:serviceaccount:people:dana"
	mappingPodPerson  = "dana@example.com"
	mappingPodOther   = "erin@example.com"
	mappingPodSession = "ses_mapping_pod"
)

// provedSession is the session principal the API's session routes build for a proof of
// enrollmentID that key signs, as sessionCaller builds it: the broker's own verifier checks the
// proof, its one read of the enrollment (enroll.Service.Lookup) carries the enrollment's row
// (proof.Subject.Enrollment), and the request Machine normalizes that row under the settings the
// broker booted with (requests.Machine.ProvedSession). The proof is one of its own, since the
// broker spends each proof once.
func (ts *testServer) provedSession(t *testing.T, key *ecdsa.PrivateKey, enrollmentID string) requests.SessionPrincipal {
	t.Helper()
	target := ts.URL + "/v1/enrollments/self"
	signed, err := proof.Sign(key, enrollmentID, http.MethodGet, target, time.Now())
	if err != nil {
		t.Fatalf("proof.Sign: %v", err)
	}
	subject, err := ts.deps.Proof.Verify(context.Background(), signed, http.MethodGet, target, time.Now())
	if err != nil {
		t.Fatalf("verify a proof of enrollment %s: %v", enrollmentID, err)
	}
	return ts.deps.Machine.ProvedSession(subject)
}

// newPersonPodEnrollment inserts a live enrollment of a person's pod straight into the broker's
// database, as newSessionEnrollment inserts a session's: a launcher credential of a person's pod
// login, carrying person as its operator and account as its subject, and the pod it enrolled, of
// that account, recording session as its Envoy session. It answers the enrollment's id and the
// key its proofs are signed with.
func (ts *testServer) newPersonPodEnrollment(t *testing.T, account, person, session string) (string, *ecdsa.PrivateKey) {
	t.Helper()
	ctx := context.Background()
	key := newSigningKey(t)
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatalf("thumbprint: %v", err)
	}
	podUID, credentialID := uuid.NewString(), uuid.New()
	if _, err := ts.Store.Pool.Exec(ctx, `insert into launcher_credentials (id, operator, service, host, subject, pod_uid, key_thumbprint, public_jwk, expires_at)
		values ($1,$2,'person-pod','people/pod',$3,$4,$5,'{}'::jsonb, now() + interval '1 hour')`, credentialID, person, account, podUID, uuid.NewString()); err != nil {
		t.Fatalf("insert the launcher credential of %s's pod: %v", person, err)
	}
	id := uuid.NewString()
	if _, err := ts.Store.Pool.Exec(ctx, `insert into enrollments (id, kind, runtime_id, operator, thumbprint, subject, launcher_credential_id, session_id, lease_expires_at)
		values ($1,'pod',$2,$3,$4,$5,$6,$7, now() + interval '1 hour')`, id, podUID, person, thumbprint, account, credentialID, session); err != nil {
		t.Fatalf("insert the enrollment of %s's pod: %v", person, err)
	}
	return id, key
}

// TestPolicyAndAuditReceiveTheSameNormalizedPrincipal: a session's request is authenticated by its
// real proof, decided by the real policy and audited by the request.created row, and all three name
// one normalized principal (requests.Machine.ProvedSession of the row the proof's verification
// read, as sessionCaller builds it): the audit row's actor is the principal's stored actor,
// session:<enrollment id>, built from its enrollment and never from its session; and the person
// and service the row names, the ones the policy decided under, are the principal's. The
// principal's session is the session the enrollment recorded, never its enrollment's id. A second
// session of another person shows the identity is each session's own, read live, and no copy of
// the first.
//
// Control: normalize the principal's session as its enrollment's id, build the audit actor from
// the session, or drop the enrollment's row from the verified subject; the rows below fail.
func TestPolicyAndAuditReceiveTheSameNormalizedPrincipal(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	ctx := context.Background()
	for _, c := range []struct{ name, operator, session string }{
		{"the approver's own session", testApprover, "ses_principal_approver"},
		{"another person's session", "bob@example.com", "ses_principal_other"},
	} {
		t.Run(c.name, func(t *testing.T) {
			enrollmentID, key := ts.newSessionEnrollment(t, "session-"+c.session, c.operator)
			if _, err := ts.Store.Pool.Exec(ctx, `update enrollments set session_id = $2 where id = $1`, enrollmentID, c.session); err != nil {
				t.Fatalf("record the enrollment's session: %v", err)
			}
			principal := ts.provedSession(t, key, enrollmentID)
			if principal.Enrollment != enrollmentID || principal.Session != c.session || principal.Person != c.operator {
				t.Fatalf("the session's principal = %+v, want enrollment %s, session %s and person %s", principal, enrollmentID, c.session, c.operator)
			}
			compact := signAgentSecretRequest(t, key, ts.URL, "principal correlation", "DEEL_API_KEY")
			status, body := ts.session(t, key, enrollmentID, http.MethodPost, "/v1/requests", map[string]any{"request": compact})
			if status != http.StatusOK {
				t.Fatalf("POST /v1/requests = %d, want 200: %s", status, body)
			}
			created := decode[wireCreateRequestResponse](t, body)
			var actor, person, service string
			if err := ts.Store.Pool.QueryRow(ctx, `select actor, coalesce(detail->>'person', ''), coalesce(detail->>'service', '')
				from audit where kind = 'request.created' and request_id = $1`, created.RequestID).Scan(&actor, &person, &service); err != nil {
				t.Fatalf("read the request.created audit row: %v", err)
			}
			if actor != principal.Actor() || actor != "session:"+enrollmentID || actor == "session:"+principal.Session {
				t.Errorf("the audit row's actor = %q, want the principal's stored actor %q, built from its enrollment", actor, principal.Actor())
			}
			if person != principal.Person || service != principal.Service {
				t.Errorf("the audit row names person %q and service %q, want the principal's %q and %q, the requester the policy decided under",
					person, service, principal.Person, principal.Service)
			}
		})
	}
}

// restart starts a second broker over ts's database, as cipherd starts again over the database it
// served: a request Machine of its own, made from its settings before it serves anything, whose
// BROKER_POD_OPERATORS is podOperators and whose every other setting is ts's, at an address of its
// own, which is its public URL. Its enrollment, proof and login services are ts's, which hold no
// setting this restart changes, and it builds no approval page, which no caller of it reaches, so
// nothing it serves reads ts's Machine. It answers the restarted broker as a testServer: its
// address, its store, its Machine and its deps, which session and provedSession read.
func (ts *testServer) restart(t *testing.T, podOperators map[string]string) *testServer {
	t.Helper()
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	booted := ts.deps.Machine
	restarted := &requests.Machine{
		Store: booted.Store, Policy: booted.Policy, Secrets: booted.Secrets, PendingTTL: booted.PendingTTL,
		Audience: srv.URL, Skew: booted.Skew, Replay: booted.Replay, Subjects: booted.Subjects, PodOperators: podOperators,
	}
	restarted.Chain = requests.NewChainVerifier(booted.Store, srv.URL, booted.Skew, booted.Policy)
	deps := ts.deps
	deps.PublicURL, deps.Machine, deps.Approval = srv.URL, restarted, nil
	api.Register(mux, deps)
	return &testServer{URL: srv.URL, Store: ts.Store, Secrets: ts.Secrets, machine: restarted, deps: deps}
}

// TestARestartWithANewMappingIsFollowedByTheSessionsNextRequest: one session of a person's pod,
// whose enrollment records dana, the person its login carried. BROKER_POD_OPERATORS is read when
// the broker boots (the request Machine's PodOperators) and applied at each request. The first
// broker boots mapping the pod's account to dana: the session's principal acts for dana, and its
// request is decided for dana and audited as hers. A broker then starts again over the same
// database with the account mapped to erin, and the same session, with the same enrollment and
// key, asks again: the pod acts for nobody (not erin, for whom it was never enrolled), and the
// session's principal, the requester its request is decided under and that request's
// request.created row all say so, while its enrollment row still records dana and its session and
// stored actor stay its own. So the mapping the serving broker booted with decides each request,
// never a copy that the session's proof, its enrollment or its earlier request made.
//
// Control: read the session's person off the enrollment's recorded operator rather than through
// the mapping (operatorOf, in requests.Machine.principalOf); the step after the restart fails,
// naming dana.
func TestARestartWithANewMappingIsFollowedByTheSessionsNextRequest(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	// BROKER_POD_OPERATORS as the first broker boots with it, set before it serves anything.
	first := newTestServerWith(t, func(d *api.Deps) {
		d.Machine.PodOperators = map[string]string{mappingPodAccount: mappingPodPerson}
	})
	enrollmentID, key := first.newPersonPodEnrollment(t, mappingPodAccount, mappingPodPerson, mappingPodSession)

	// ask has the session ask broker for secret and fails t unless the broker's principal for the
	// session acts for person and the request's request.created row names person under the
	// enrollment's stored actor. It answers the request's id.
	ask := func(t *testing.T, broker *testServer, secret, person string) string {
		t.Helper()
		principal := broker.provedSession(t, key, enrollmentID)
		if principal.Enrollment != enrollmentID || principal.Session != mappingPodSession || principal.Person != person {
			t.Fatalf("the session's principal = %+v, want enrollment %s, session %s and person %q", principal, enrollmentID, mappingPodSession, person)
		}
		compact := signAgentSecretRequest(t, key, broker.URL, "mapping restart", secret)
		status, body := broker.session(t, key, enrollmentID, http.MethodPost, "/v1/requests", map[string]any{"request": compact})
		if status != http.StatusOK {
			t.Fatalf("POST /v1/requests for %s = %d, want 200: %s", secret, status, body)
		}
		created := decode[wireCreateRequestResponse](t, body)
		var actor, audited string
		if err := broker.Store.Pool.QueryRow(ctx, `select actor, coalesce(detail->>'person', '') from audit
			where kind = 'request.created' and request_id = $1`, created.RequestID).Scan(&actor, &audited); err != nil {
			t.Fatalf("read request %s's request.created audit row: %v", created.RequestID, err)
		}
		if audited != person || actor != principal.Actor() || actor != "session:"+enrollmentID {
			t.Errorf("request %s's request.created row names person %q under actor %q, want the requester the policy decided under, %q, under the session's stored actor %q",
				created.RequestID, audited, actor, person, principal.Actor())
		}
		return created.RequestID
	}

	// Two names, so that the second request is neither answered by the first's grant nor coalesced
	// onto its pending request: each writes a request.created row of its own.
	var before, after string
	t.Run("on the broker that booted mapping the account to dana", func(t *testing.T) {
		before = ask(t, first, "DEEL_API_KEY", mappingPodPerson)
	})
	restarted := first.restart(t, map[string]string{mappingPodAccount: mappingPodOther})
	t.Run("after a restart that maps the account to erin", func(t *testing.T) {
		after = ask(t, restarted, "SHARED_KEY", "")
	})
	if before == "" || after == "" || before == after {
		t.Fatalf("the requests before and after the restart are %q and %q, want two requests of their own", before, after)
	}
	var operator string
	if err := first.Store.Pool.QueryRow(ctx, `select operator from enrollments where id = $1`, enrollmentID).Scan(&operator); err != nil || operator != mappingPodPerson {
		t.Fatalf("the enrollment records operator %q, %v; want %s still: the setting alone changed", operator, err, mappingPodPerson)
	}
}
