// principal_record_test.go drives the REAL compiled broker, over HTTP alone on a real Postgres,
// through each kind of credential it authenticates, and reads who it says each request came from:
// the caller its answer recorder names on a refusal's record (answer.RefusalMessage), and the
// actor of the audit row the same caller's own write leaves. Both come from the one principal the
// route's authentication normalized the caller into (internal/cipher/api's Principal).
package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/podclient"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// principalRecordSession is the Envoy session the pod of
// TestTheBinaryRecordsTheNormalizedPrincipalForEachCredentialClass enrols under, which the broker
// records apart from the enrollment's id.
const principalRecordSession = "ses_principal_record"

// TestTheBinaryRecordsTheNormalizedPrincipalForEachCredentialClass: one broker of the approval
// page's fixture, which also lists an edge listener, is driven through each credential class it
// authenticates, by the flows a deployment's callers use. For each class a refusal raised after
// the credential proved its caller writes a record naming that class and the identity the class
// has always been recorded by, and where the class's own write leaves an audit row, the row's actor
// names the same identity:
//
//   - public: a reread of a malformed name, recorded as public with no caller;
//   - unauthenticated: a session route with no proof, recorded with no caller;
//   - service: the launcher service's token login writes launcher_credential.token_login naming
//     its service and account, and a second login whose request object does not verify is recorded
//     as <service>@<namespace>/<name> of that account;
//   - launcher: the login's credential enrols a pod, which writes enrollment.created under
//     launcher:<credential id>, and an enrollment of no kind is recorded under that credential;
//   - session: the pod, enrolled under an Envoy session, asks for ada's secret; the
//     request.created row's actor is session:<enrollment id> and it names the service the policy
//     decided under, the grant-log line of the same row names the same actor and service and
//     records the session apart from the enrollment's id, and a read of a request that does not
//     exist is recorded under the enrollment;
//   - account: Dispatch's listed account, whose decision the broker sends to its page, is recorded
//     by the name BROKER_API_ACCOUNTS gives it;
//   - edge listener: a project its entry does not list is recorded under its account;
//   - sign-in: ada, signed in to the page, posts a form that is no decision, recorded under her
//     login, and her Approve writes request.granted under human:<her login>.
//
// The writer hold's operator is not driven here: it needs the NATS hold's settings and signing
// keys, which this fixture does not run; TestEachAdapterNormalizesItsPrincipal holds its
// normalization. Dispatch's account is recorded by dispatchCaller, the name the fixture's
// BROKER_API_ACCOUNTS gives it.
func TestTheBinaryRecordsTheNormalizedPrincipalForEachCredentialClass(t *testing.T) {
	t.Parallel()
	f := newApprovalFixture(t)
	databaseURL := storetest.URL(t)
	public := newFront(t)
	broker := f.start(t, databaseURL, public.URL, append(f.signInEnv(),
		"BROKER_NATS_SERVICES=edge-listener/edge-a/PRIV="+edgeListenerAccount)...)
	public.route(t, broker)
	base := public.URL
	live := newPlainBroker(strings.TrimPrefix(base, "http://"))
	pods := f.pods(t, base)
	ctx := testwait.Context(t)
	db, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatalf("connect to the broker's database: %v", err)
	}
	t.Cleanup(func() { _ = db.Close(context.Background()) })

	t.Run("public", func(t *testing.T) {
		status, header, body := post(t, base+"/v1/secrets/bad%20name/reread")
		if status != http.StatusBadRequest || body["code"] != "SECRET_NAME_INVALID" {
			t.Fatalf("POST /v1/secrets/bad%%20name/reread = %d %v, want 400 SECRET_NAME_INVALID", status, body)
		}
		broker.requireRecordedCaller(t, header.Get(answer.Header), answer.CallerPublic, "")
	})

	t.Run("unauthenticated", func(t *testing.T) {
		status, code, id := refusedAs(t, live, brokerCall{method: http.MethodGet, path: "/v1/enrollments/self"})
		if status != http.StatusUnauthorized {
			t.Fatalf("GET /v1/enrollments/self with no proof = %d %s, want 401", status, code)
		}
		broker.requireRecordedCaller(t, id, answer.CallerUnauthenticated, "")
	})

	var launch podclient.Launcher
	t.Run("service", func(t *testing.T) {
		launch = pods.LogIn(approvalLauncherService, approvalLauncherAccount)
		var actor, service, subject string
		if err := db.QueryRow(ctx, `select actor, detail->>'service', detail->>'subject' from audit
			where kind = 'launcher_credential.token_login' and detail->>'credential_id' = $1`, launch.CredentialID).Scan(&actor, &service, &subject); err != nil {
			t.Fatalf("read the token login's audit row: %v", err)
		}
		if actor != record.LauncherActor(launch.CredentialID) || service != approvalLauncherService || subject != approvalLauncherAccount {
			t.Fatalf("the token login's audit row names actor %q, service %q and account %q; want %q, %s and %s",
				actor, service, subject, record.LauncherActor(launch.CredentialID), approvalLauncherService, approvalLauncherAccount)
		}
		// Once the token verified, a refusal is the service's: a request object that does not
		// verify is refused after the login's caller is noted.
		status, code, id := refusedAs(t, live, jsonCall(t, "/v1/launcher-credentials/token",
			map[string]any{"token": pods.Token(approvalLauncherAccount, ""), "request": "not a request object"}, ""))
		if status != http.StatusBadRequest || code != "REQUEST_INVALID" {
			t.Fatalf("a token login whose request object does not verify = %d %s, want 400 REQUEST_INVALID", status, code)
		}
		host := strings.ReplaceAll(strings.TrimPrefix(subject, "system:serviceaccount:"), ":", "/")
		broker.requireRecordedCaller(t, id, answer.CallerService, service+"@"+host)
	})

	var pod podclient.Pod
	t.Run("launcher", func(t *testing.T) {
		pod = enrollUnderSession(t, live, pods, launch, "pod-principal-record", approvalPodAccount, principalRecordSession)
		var actor string
		if err := db.QueryRow(ctx, `select actor from audit where kind = 'enrollment.created' and enrollment_id = $1`, pod.EnrollmentID).Scan(&actor); err != nil {
			t.Fatalf("read the enrollment's audit row: %v", err)
		}
		if actor != record.LauncherActor(launch.CredentialID) {
			t.Fatalf("the enrollment's audit row names actor %q, want the launcher credential's %q", actor, record.LauncherActor(launch.CredentialID))
		}
		signed, err := proof.SignLauncher(launch.Key, launch.CredentialID, http.MethodPost, base+"/v1/enrollments", time.Now())
		if err != nil {
			t.Fatalf("sign the launcher's proof: %v", err)
		}
		call := jsonCall(t, "/v1/enrollments", map[string]any{"kind": "box"}, "")
		call.header = http.Header{"Proof": {signed}}
		status, code, id := refusedAs(t, live, call)
		if status != http.StatusBadRequest || code != "INVALID_KIND" {
			t.Fatalf("an enrollment of kind box = %d %s, want 400 INVALID_KIND", status, code)
		}
		broker.requireRecordedCaller(t, id, answer.CallerLauncher, strings.TrimPrefix(actor, "launcher:"))
	})

	var requestID, recordID string
	t.Run("session", func(t *testing.T) {
		reply := pods.Ask(pod, approvalSecretName)
		if reply.State != "pending" || reply.RecordID == nil {
			t.Fatalf("the pod's request for %s = %+v, want pending on a record", approvalSecretName, reply)
		}
		requestID, recordID = reply.RequestID, *reply.RecordID
		var actor, person, service string
		if err := db.QueryRow(ctx, `select actor, coalesce(detail->>'person', ''), coalesce(detail->>'service', '') from audit
			where kind = 'request.created' and request_id = $1`, requestID).Scan(&actor, &person, &service); err != nil {
			t.Fatalf("read the request.created audit row: %v", err)
		}
		if actor != "session:"+pod.EnrollmentID || person != "" || service != approvalLauncherService {
			t.Fatalf("the request.created row names actor %q, person %q and service %q; want session:%s, no person (a service's pod), and %s, the service BROKER_SERVICES binds the pod's account to",
				actor, person, service, pod.EnrollmentID, approvalLauncherService)
		}
		line := broker.AwaitRecord(t, store.GrantLogMessage, map[string]any{"kind": "request.created", "request_id": requestID})
		session, _ := line["session"].(map[string]any)
		if line["actor"] != actor || line["enrollment_id"] != pod.EnrollmentID || line["service"] != service {
			t.Errorf("the request's grant-log line names actor %v, enrollment %v and service %v; want the audit row's %s, %s and %s",
				line["actor"], line["enrollment_id"], line["service"], actor, pod.EnrollmentID, service)
		}
		if session["session_id"] != principalRecordSession || session["session_id"] == pod.EnrollmentID {
			t.Errorf("the request's grant-log line records the session %v, want %s, the session the pod enrolled under, never its enrollment %s",
				line["session"], principalRecordSession, pod.EnrollmentID)
		}
		path := "/v1/requests/" + uuid.NewString()
		signed, err := proof.Sign(pod.Key, pod.EnrollmentID, http.MethodGet, base+path, time.Now())
		if err != nil {
			t.Fatalf("sign the pod's proof: %v", err)
		}
		status, code, id := refusedAs(t, live, brokerCall{method: http.MethodGet, path: path, header: http.Header{"Proof": {signed}}})
		if status != http.StatusNotFound {
			t.Fatalf("the pod's GET %s = %d %s, want 404", path, status, code)
		}
		broker.requireRecordedCaller(t, id, answer.CallerSession, strings.TrimPrefix(actor, "session:"))
	})

	t.Run("account", func(t *testing.T) {
		status, code, id := refusedAs(t, live, jsonCall(t, "/v1/credential-requests/"+recordID+"/approve",
			map[string]any{"approver": ada}, f.dispatchToken(t)))
		if status != http.StatusForbidden || code != "DECIDE_ON_BROKER_PAGE" {
			t.Fatalf("Dispatch's approve of ada's record = %d %s, want 403 DECIDE_ON_BROKER_PAGE", status, code)
		}
		broker.requireRecordedCaller(t, id, answer.CallerAccount, dispatchCaller)
	})

	t.Run("edge listener", func(t *testing.T) {
		claims := f.issuer.Claims(edgeListenerAccount, approvalPodAudience)
		claims["iat"] = time.Now().Add(-5 * time.Second).Unix()
		edgeToken := f.issuer.Mint(t, f.podKey, claims)
		status, code, id := refusedAs(t, live, brokerCall{method: http.MethodGet, path: "/v1/project-repositories?project=ELSE", bearer: edgeToken})
		if status != http.StatusForbidden || code != "PROJECT_NOT_LISTED" {
			t.Fatalf("the edge listener's read of ELSE = %d %s, want 403 PROJECT_NOT_LISTED", status, code)
		}
		broker.requireRecordedCaller(t, id, answer.CallerEdgeListener, edgeListenerAccount)
	})

	t.Run("sign-in", func(t *testing.T) {
		b := ciphertest.NewBrowser(t, base, http.DefaultTransport, f.issuer)
		b.SignIn(t, recordID, ciphertest.Person(ada))
		refused := b.FromPage(t, "/approve", url.Values{"decision": {"maybe"}, "record": {recordID}})
		if refused.Status != http.StatusBadRequest {
			t.Fatalf("ada's POST /approve of decision maybe = %d, want 400:\n%s", refused.Status, refused.Body)
		}
		b.Decide(t, recordID, true)
		var actor string
		if err := db.QueryRow(ctx, `select actor from audit where kind = 'request.granted' and request_id = $1`, requestID).Scan(&actor); err != nil {
			t.Fatalf("read the request.granted audit row: %v", err)
		}
		if actor != record.HumanActor(ada) {
			t.Fatalf("the request.granted row names actor %q, want %q", actor, record.HumanActor(ada))
		}
		broker.requireRecordedCaller(t, refused.Header.Get(answer.Header), answer.CallerSignIn, strings.TrimPrefix(actor, "human:"))
	})
}

// requireRecordedCaller fails t unless the record of the refusal answerID names class and caller:
// the caller class and identity the broker's answer recorder takes from the request's normalized
// principal.
func (p *brokerProcess) requireRecordedCaller(t *testing.T, answerID, class, caller string) {
	t.Helper()
	if answerID == "" {
		t.Fatalf("the refusal carries no answer id, so no record can be read for the %s caller", class)
	}
	line := p.AwaitRecord(t, answer.RefusalMessage, map[string]any{"answer_id": answerID})
	if line["caller_class"] != class || line["caller"] != caller {
		t.Errorf("the refusal %s's record names caller class %v and caller %v, want %s and %q", answerID, line["caller_class"], line["caller"], class, caller)
	}
}

// refusedAs sends call to live and answers the refusal's status, its code and the answer id its
// body carries, which names the refusal's record (answer.RefusalMessage).
func refusedAs(t *testing.T, live *liveBroker, call brokerCall) (status int, code, answerID string) {
	t.Helper()
	status, raw := live.send(t, live.plain, call)
	var refusal struct {
		Code     string `json:"code"`
		AnswerID string `json:"answer_id"`
	}
	if err := json.Unmarshal(raw, &refusal); err != nil {
		t.Fatalf("%s %s answered %d %s, which is no refusal's JSON body: %v", call.method, call.path, status, raw, err)
	}
	return status, refusal.Code, refusal.AnswerID
}

// enrollUnderSession is podclient.Pods.Enroll naming session as the pod's Envoy session: by's
// launcher credential enrols the pod runtimeID, which proves with its projected token that it runs
// as account. The transcript names the pod's token rather than repeating it (jsonCall).
func enrollUnderSession(t *testing.T, live *liveBroker, pods podclient.Pods, by podclient.Launcher, runtimeID, account, session string) podclient.Pod {
	t.Helper()
	key, err := proof.NewKey()
	if err != nil {
		t.Fatalf("generate %s's key: %v", runtimeID, err)
	}
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatalf("thumbprint %s's key: %v", runtimeID, err)
	}
	signed, err := proof.SignLauncher(by.Key, by.CredentialID, http.MethodPost, pods.Base+"/v1/enrollments", time.Now())
	if err != nil {
		t.Fatalf("sign %s's enrollment: %v", runtimeID, err)
	}
	call := jsonCall(t, "/v1/enrollments", map[string]any{
		"kind": "pod", "runtime_id": runtimeID, "thumbprint": thumbprint, "pod_token": pods.Token(account, runtimeID), "session_id": session,
	}, "")
	call.header = http.Header{"Proof": {signed}}
	status, raw := live.send(t, live.plain, call)
	var enrolled struct {
		EnrollmentID string `json:"enrollment_id"`
	}
	if err := json.Unmarshal(raw, &enrolled); err != nil || status != http.StatusCreated || enrolled.EnrollmentID == "" {
		t.Fatalf("enroll %s as %s under session %s = %d %s, want 201 with an enrollment_id", runtimeID, account, session, status, raw)
	}
	return podclient.Pod{RuntimeID: runtimeID, Key: key, EnrollmentID: enrolled.EnrollmentID}
}
