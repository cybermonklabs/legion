package api_test

import (
	"context"
	"crypto/ecdsa"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/logtest"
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
			if actor != principal.Actor() || actor != "session:"+enrollmentID {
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
		Audience: srv.URL, Skew: booted.Skew, Replay: booted.Replay, Subjects: booted.Subjects,
		Persons: &enroll.Service{PodOperators: podOperators},
	}
	restarted.Chain = requests.NewChainVerifier(booted.Store, srv.URL, booted.Skew, booted.Policy)
	deps := ts.deps
	deps.PublicURL, deps.Machine, deps.Approval = srv.URL, restarted, nil
	api.Register(mux, deps)
	return &testServer{URL: srv.URL, Store: ts.Store, Secrets: ts.Secrets, machine: restarted, deps: deps}
}

// TestARestartWithANewMappingIsFollowedByTheSessionsNextRequest: one session of a person's pod,
// whose enrollment records dana, the person its login carried. BROKER_POD_OPERATORS is read when
// the broker boots (the request Machine's Persons.PodOperators) and applied at each request. The first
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
		d.Machine.Persons = &enroll.Service{PodOperators: map[string]string{mappingPodAccount: mappingPodPerson}}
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

// TestARequestIsDecidedOnItsProvedPrincipalAndARestrictionReadLive: a person's pod authenticates
// with its real proof, and its request is decided and audited on the principal the proof's
// verification normalized from the enrollment row (requests.Machine.ProvedSession): the person
// the pod acts for, the service its account proves and the projects it named. Where nothing
// changes after the proof, the policy grants the person's own secret, the service's and a secret
// of the private project the pod named, and the request.created audit row records the session's
// stored actor and that person and service. The grant-log line names the operator the enrollment
// recorded, as every grant-log line of the enrollment does, and the session the enrollment
// recorded.
//
// Whether Dispatch calls the person a restricted member is read when the request is made, never
// at the proof: where Dispatch makes the person one just after the proof's read of the
// enrollment, every name is denied restricted-member. It is asked about the operator the
// enrollment recorded, so a pod BROKER_POD_OPERATORS no longer maps, which acts for no person,
// is denied all the same, and its grant-log line still names that operator.
//
// Controls: decide the restriction from what the proof read, or skip the request's own read of
// it, and the two restricted rows are not denied; ask about the principal's person in place of
// the recorded operator (requests.Machine.restrictedOperator), and the unmapped pod's row is not
// denied; name the principal's person on the grant-log line, and the unmapped pod's line names
// nobody.
func TestARequestIsDecidedOnItsProvedPrincipalAndARestrictionReadLive(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// mapped is whether BROKER_POD_OPERATORS maps the pod's account to the person its
		// enrollment recorded, and restrict whether Dispatch makes that person a restricted
		// member just after the proof's read of the enrollment.
		mapped, restrict bool
	}{
		{"a mapped pod", true, false},
		{"a mapped pod whose person is restricted after the proof", true, true},
		{"an unmapped pod whose person is restricted after the proof", false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			const service, session, project = "person-pod", "ses_proved", "PRIV"
			dispatch := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{
				project: {Visibility: "private", Owner: mappingPodPerson},
			}, map[string]string{mappingPodPerson: projectaccess.MemberFull})
			logged := &logtest.Recorder{}
			var restrict atomic.Bool
			ts := newTestServerWith(t, func(d *api.Deps) {
				d.Machine.Persons = &enroll.Service{PodOperators: map[string]string{}}
				if row.mapped {
					d.Machine.Persons.PodOperators[mappingPodAccount] = mappingPodPerson
				}
				d.Machine.ServicesByAccount = map[string]string{mappingPodAccount: service}
				d.Machine.Projects = projectaccess.New(dispatch.URL, dispatch.Account, nil)
				d.Machine.Log = slog.New(logged)
				local := d.Machine.Secrets.(*memory.Store)
				local.Put(policytest.Secret("PERSON_KEY", mappingPodPerson, policy.TierAgent, "person-value"))
				local.Put(policytest.Secret("SERVICE_KEY", service, policy.TierAgent, "service-value"))
				tagged := policytest.Secret("PROJECT_KEY", policy.OwnerShared, policy.TierAgent, "project-value")
				tagged.Tags[policy.TagProject] = project
				local.Put(tagged)
				loader := policytest.Loader(local, service)
				loader.Configuration.ProjectChecks = true
				loader.Profiles = policytest.Profiles(t, policytest.NextGeneration(t, d.Machine.Policy, policytest.ProfilesFile()), service)
				loader = policytest.Bind(loader, d.Machine.Store)
				current, err := policy.NewCurrent(t.Context(), loader, time.Hour)
				if err != nil {
					t.Fatal(err)
				}
				d.Policy, d.Machine.Policy = current, current
				lookup := d.Proof.Lookup
				d.Proof.Lookup = func(ctx context.Context, id string) (proof.Enrollment, bool, error) {
					read, live, err := lookup(ctx, id)
					if err == nil && live && restrict.CompareAndSwap(true, false) {
						dispatch.SetMemberKind(mappingPodPerson, projectaccess.MemberRestricted)
					}
					return read, live, err
				}
			})
			enrollmentID, key := ts.newPersonPodEnrollment(t, mappingPodAccount, mappingPodPerson, session)
			if _, err := ts.Store.Pool.Exec(t.Context(), `update enrollments set projects=$2 where id=$1`, enrollmentID, []string{project}); err != nil {
				t.Fatal(err)
			}
			person := ""
			if row.mapped {
				person = mappingPodPerson
			}
			principal := ts.provedSession(t, key, enrollmentID)
			if principal.Enrollment != enrollmentID || principal.Session != session || principal.Person != person ||
				principal.Service != service || !slices.Equal(principal.Projects, []string{project}) {
				t.Fatalf("the pod's principal = %+v, want enrollment %s, session %s, person %q, service %s and projects [%s]",
					principal, enrollmentID, session, person, service, project)
			}

			restrict.Store(row.restrict)
			names := []string{"PERSON_KEY", "SERVICE_KEY", "PROJECT_KEY"}
			status, body := ts.session(t, key, enrollmentID, http.MethodPost, "/v1/requests",
				map[string]any{"request": signAgentSecretRequest(t, key, ts.URL, "decide on the proved identity", names...)})
			if status != http.StatusOK {
				t.Fatalf("the authenticated request = %d %s, want 200", status, body)
			}
			if restrict.Load() {
				t.Fatal("the proof's read of the enrollment never ran, so Dispatch never restricted the person")
			}
			created := decode[wireCreateRequestResponse](t, body)
			if row.restrict {
				if created.State != "denied" || created.GrantID != nil || created.Detail == nil {
					t.Fatalf("the request after Dispatch restricted %s = %+v; want every name denied %s", mappingPodPerson, created, policy.ReasonRestrictedMember)
				}
				for _, name := range names {
					if !strings.Contains(*created.Detail, name+": "+policy.ReasonRestrictedMember) {
						t.Fatalf("the denial's detail = %q; want %s denied %s", *created.Detail, name, policy.ReasonRestrictedMember)
					}
				}
			} else if created.State != "granted" || created.GrantID == nil {
				t.Fatalf("the request = %+v; want a grant under the proved person, service and projects", created)
			}

			var actor, audited, verifiedService string
			if err := ts.Store.Pool.QueryRow(t.Context(), `select actor, coalesce(detail->>'person',''), coalesce(detail->>'service','')
		from audit where kind='request.created' and request_id=$1`, created.RequestID).Scan(&actor, &audited, &verifiedService); err != nil {
				t.Fatal(err)
			}
			if actor != principal.Actor() || actor != "session:"+enrollmentID || audited != person || verifiedService != service {
				t.Errorf("request.created = actor %q, person %q, service %q; want the principal's stored actor %q, person %q and service %q",
					actor, audited, verifiedService, principal.Actor(), person, service)
			}
			lines := grantLogLines(t, logged)
			if len(lines) != 1 {
				t.Fatalf("request.created wrote %d grant-log lines, want 1: %v", len(lines), lines)
			}
			if lines[0]["person"] != mappingPodPerson || lines[0]["service"] != service || lines[0]["session"].(store.GrantLogSession).SessionID != session {
				t.Errorf("the grant-log line names %v; want the person the enrollment recorded, %s, the service %s and the session %s",
					lines[0], mappingPodPerson, service, session)
			}
		})
	}
}

// A refusal after authentication records the proved caller, and an invalid credential records
// no caller identity. Both public routes are served behind the real answer recorder.
func TestSelfAuthenticatingHandlersRecordOnlyProvedCallers(t *testing.T) {
	// Not parallel: the answer recorder writes to the process's default logger.
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	broker := newHoldBroker(t)
	id, key := broker.newSessionEnrollment(t, "principal-rereader", heldAda)
	broker.hold()
	const tokenPath, rereadPath = "/v1/launcher-credentials/token", "/v1/secrets/WORKER_TOKEN/reread"
	token := broker.accountToken(t, daemonAccount, "", 20*time.Minute)
	for _, row := range []struct {
		name, path, class, caller, code string
		status                          int
		request                         func(t *testing.T) *http.Request
	}{
		{"tokenLogin proved", tokenPath, answer.CallerService, "legion-daemon@legion-system/legion-daemon-test", "REQUEST_INVALID", http.StatusBadRequest,
			func(t *testing.T) *http.Request {
				return request(t, http.MethodPost, broker.URL+tokenPath, jsonBody(t, map[string]any{"token": token, "request": "not-a-jws"}), nil)
			}},
		{"tokenLogin invalid", tokenPath, answer.CallerUnauthenticated, "", "TOKEN_INVALID", http.StatusUnauthorized,
			func(t *testing.T) *http.Request {
				return request(t, http.MethodPost, broker.URL+tokenPath, jsonBody(t, map[string]any{"token": "not-a-token", "request": "not-a-jws"}), nil)
			}},
		{"rereadSecret proved", rereadPath, answer.CallerSession, id, "MEMBERSHIP_HELD", http.StatusForbidden,
			func(t *testing.T) *http.Request {
				return broker.sessionCall(t, key, id, http.MethodPost, rereadPath, nil, nil)
			}},
		{"rereadSecret invalid", rereadPath, answer.CallerUnauthenticated, "", "PROOF_INVALID", http.StatusUnauthorized,
			func(t *testing.T) *http.Request {
				return broker.sessionCall(t, newSigningKey(t), id, http.MethodPost, rereadPath, nil, nil)
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			got := send(t, http.DefaultClient, row.request(t))
			if got.status != row.status || decode[wireError](t, got.body).Code != row.code {
				t.Fatalf("%s = %d %s, want %d %s", row.path, got.status, got.body, row.status, row.code)
			}
			records := refusalRecords(capture, got.id())
			if len(records) != 1 {
				t.Fatalf("answer %s wrote %d refusal records, want 1", got.id(), len(records))
			}
			for field, want := range map[string]any{"caller_class": row.class, "caller": row.caller, "code": row.code} {
				if records[0][field] != want {
					t.Errorf("%s record %s = %v, want %v", row.name, field, records[0][field], want)
				}
			}
			if row.path == rereadPath && !slices.Equal(records[0]["secrets"].([]string), []string{"WORKER_TOKEN"}) {
				t.Errorf("reread record secrets = %v, want WORKER_TOKEN", records[0]["secrets"])
			}
		})
	}
}
