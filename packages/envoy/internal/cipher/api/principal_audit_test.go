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
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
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

const (
	mappingPodAccount = "system:serviceaccount:people:dana"
	mappingPodPerson  = "dana@example.com"
	mappingPodOther   = "erin@example.com"
	mappingPodSession = "ses_mapping_pod"
)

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

func TestARestartWithANewMappingIsFollowedByTheSessionsNextRequest(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	// BROKER_POD_OPERATORS as the first broker boots with it, set before it serves anything.
	first := newTestServerWith(t, func(d *api.Deps) {
		d.Machine.Persons = &enroll.Service{PodOperators: map[string]string{mappingPodAccount: mappingPodPerson}}
	})
	enrollmentID, key := first.newPersonPodEnrollment(t, mappingPodAccount, mappingPodPerson, mappingPodSession)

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

func TestARequestIsDecidedOnItsProvedPrincipalAndARestrictionReadLive(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name             string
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
					set, err := kubernetesPolicy([]kubernetes.AccountEntry{{Account: mappingPodAccount, Project: project, Person: mappingPodPerson}})
					if err != nil {
						t.Fatal(err)
					}
					d.Machine.Exchange = set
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
