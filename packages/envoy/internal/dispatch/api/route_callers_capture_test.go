package api

// route_callers_capture_test.go holds the router to the answer the base gives each kind of
// caller: TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmit sends every mount's valid request
// (callerRequests, route_callers_requests_test.go) as each kind of caller (capturedCallers), in
// the worlds of route_callers_world_test.go, and holds each answer to its row of
// testdata/caller_answers_base.json, the table captured on the base's own code
// (route_callers_table_test.go, pass (a)), and the mounts no caller is answered below 400 on to
// the ones callerUnadmitted names. Run with -capture-caller-answers, it writes that table in place
// of reading it. It reads no caller rule, so it runs on a tree whose routes declare none; where
// they declare one, route_callers_db_test.go adds the passes that read it (callerRuleChecks).

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// captureCallerAnswers makes TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmit write the table
// of this tree's answers in place of holding the tree to it. The table is the base's only when
// the tree's product code is the base's: capture it at callerAnswersBaseCommit, never later.
var captureCallerAnswers = flag.Bool("capture-caller-answers", false,
	"write testdata/caller_answers_base.json from this tree's answers, in place of holding the tree to it")

// The sessions of the broker tokens that name a session of their own, so no token's answer
// stands in for another's.
const (
	callerReaderSession   = "ses_caller_reader01"
	callerCutSession      = "ses_caller_cut0001"
	callerApproverSession = "ses_caller_approve1"
	callerMachineSession  = "ses_caller_machine1"
	callerJobSession      = "ses_caller_job00001"
	callerAccountSession  = "ses_caller_account1"
	callerCreatorSession  = "ses_caller_creator1"
	callerPodSession      = "ses_caller_pod0001"
)

// callerResultsRepo is the repository a CI job's results token names its run in: a spec check
// result's run is of its project's default repository (spec_results_test.go).
const callerResultsRepo = specResultsRepository

// callerUnkeyedMounts are the three /api/v1 writes whose handler the base let answer a request with
// no credential where it carried no Idempotency-Key; with one, the base answered it 401.
var callerUnkeyedMounts = []string{"POST /api/v1/comments/{id}/reply", "POST /api/v1/messages/{id}/reply", "POST /api/v1/messages/{id}/deliveries/{attempt}/accept"}

// callerIssueCreateMounts are the two writes Deps.IssueCreateScope decides an answer of.
var callerIssueCreateMounts = []string{"POST /api/v1/issues", "POST /api/v2/issues"}

// callerPersonDecisionMounts are the three /api/v1 routes that make a person's own decision of an
// ask, whose rule (callerThePerson) refuses a person's pod's token.
var callerPersonDecisionMounts = []string{"POST /api/v1/asks/{id}/answer", "POST /api/v1/asks/{id}/decline", "PUT /api/v1/asks/{id}/asked-of"}

// callerSend is one request without its credential, which each kind of caller presents as its
// own (capturedCaller.present).
type callerSend struct {
	method, target string
	// body is a JSON body, nil for none; raw, with contentType, a body sent as it is, such as a
	// multipart upload.
	body        any
	raw         []byte
	contentType string
	// header is each header the request carries beside its credential, such as an
	// Idempotency-Key.
	header http.Header
	// bearerActor is whether a bearer whose credential proves no session sends the JSON body with
	// the world's session as its actor where the body names none (withBearerActor): the route
	// records such a writer only as the session its body names (bearerSessionActor), and a
	// credential that proves a session writes as that session with no actor named.
	bearerActor bool
}

// withBearerActor is send as a bearer whose credential proves no session sends it: where
// bearerActor is set and the JSON body names no actor, the body names session.
func (s callerSend) withBearerActor(session string) callerSend {
	body, isMap := s.body.(map[string]any)
	if !s.bearerActor || s.raw != nil || !isMap || body["actor"] != nil {
		return s
	}
	named := maps.Clone(body)
	named["actor"] = map[string]any{"kind": "session", "id": session}
	s.body = named
	return s
}

// request is send carrying authorization and dpop, "" for none.
func (s callerSend) request(t *testing.T, authorization, dpop string) *http.Request {
	t.Helper()
	payload, contentType := s.raw, s.contentType
	if s.raw == nil && s.body != nil {
		encoded, err := json.Marshal(s.body)
		if err != nil {
			t.Fatalf("encode the body of %s %s: %v", s.method, s.target, err)
		}
		payload, contentType = encoded, "application/json"
	}
	request := httptest.NewRequest(s.method, s.target, bytes.NewReader(payload))
	request.RemoteAddr = brokerTestAddress
	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}
	if authorization != "" {
		request.Header.Set("Authorization", authorization)
	}
	if dpop != "" {
		request.Header.Set("DPoP", dpop)
	}
	for name, values := range s.header {
		for _, value := range values {
			request.Header.Add(name, value)
		}
	}
	return request
}

// rekeyed is send under a new Idempotency-Key where it carries one, so a target sent again is no
// repeat of the request before it.
func (s callerSend) rekeyed() callerSend {
	if s.header.Get(contracts.IdempotencyKeyHeader) == "" {
		return s
	}
	s.header = s.header.Clone()
	s.header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
	return s
}

// capturedCaller is one kind of caller every mount's valid request is sent as. Each kind that acts
// for a person acts for alice, who owns every project, and each broker token that lists projects
// lists the projects of the request's rows (callerTarget), or names the one project its shape
// names, so a caller the route admits reaches the handler with sight of the request's target. A
// personal token lists no project, so it sees no private project of a world whose projects are
// private, every world's but the public one's (callerServer.public); the shared token, the
// service-account tokens, an approve-only token, a machine nobody signed in on and an account entry
// naming no project, which list nothing, and the other project's daemon and the issue creator,
// which name the other project, see none of the request's rows there either.
type capturedCaller struct {
	// id names the kind in a row of the table, and what says what its credential is.
	id, what string
	// only, where it is not nil, is the mounts the kind is sent on; every other kind is sent on
	// every mount.
	only    []string
	present func(t *testing.T, w *callerWorld, send callerSend, target callerTarget) *http.Request
}

// capturedCallers is every kind of caller, in the order each mount is sent them. The project's own
// daemon is last: a write's last caller needs no target made after it.
var capturedCallers = []capturedCaller{
	{id: "none", what: "no credential",
		present: func(t *testing.T, _ *callerWorld, send callerSend, _ callerTarget) *http.Request {
			return send.request(t, "", "")
		}},
	{id: "none-unkeyed", what: "no credential and no Idempotency-Key", only: callerUnkeyedMounts,
		present: func(t *testing.T, _ *callerWorld, send callerSend, _ callerTarget) *http.Request {
			request := send.request(t, "", "")
			request.Header.Del(contracts.IdempotencyKeyHeader)
			return request
		}},
	{id: "cookie", what: "alice's sign-in cookie", present: callerCookie("alice")},
	{id: "cookie-changed-login", what: "alice's sign-in cookie, sending the Dispatch-Login " + callerOutsider + ": a press another person made, " +
		"retried after alice signed in in that tab",
		present: callerPressed(callerCookie("alice"), callerOutsider)},
	{id: "iap", what: "alice's assertion behind the Identity-Aware Proxy, which names her " + callerIAPEmail + ", and no cookie",
		present: func(t *testing.T, w *callerWorld, send callerSend, _ callerTarget) *http.Request {
			request := send.request(t, "", "")
			request.Header.Set(identity.IAPAssertionHeader, w.iapAssertion)
			return request
		}},
	{id: "shared", what: "the deployment's shared token", present: callerPresentsBearer(func(*testing.T, *callerWorld, callerTarget) string { return "agent-token" })},
	{id: "personal-person", what: "alice's personal token that holds person; a personal token lists no project",
		present: callerPresentsBearer(func(t *testing.T, w *callerWorld, _ callerTarget) string {
			return w.personalToken(t, model.ScopePerson)
		})},
	{id: "personal-person-login", what: "the same personal token, sending the Dispatch-Login alice: a write that names who pressed it runs only for that person at a browser",
		present: callerPressed(callerPresentsBearer(func(t *testing.T, w *callerWorld, _ callerTarget) string {
			return w.personalToken(t, model.ScopePerson)
		}), "alice")},
	{id: "personal-noscope", what: "alice's personal token that holds no scope",
		present: callerPresentsBearer(func(t *testing.T, w *callerWorld, _ callerTarget) string {
			return w.personalToken(t)
		})},
	{id: "personal-person-approve", what: "alice's personal token that holds person and approve",
		present: callerPresentsBearer(func(t *testing.T, w *callerWorld, _ callerTarget) string {
			return w.personalToken(t, model.ScopePerson, model.ScopeApprove)
		})},
	{id: "session-own", what: "the broker token of the session the request names: the {session_id} of its path, else the session its body names " +
		"as its writer, else the one session every request of its world is made for; acting for alice, under the project scope person listing " +
		"the request's projects on a route that needs the person scope, and named for the request's one project elsewhere",
		present: callerBrokered(func(_ *testing.T, w *callerWorld, target callerTarget) string {
			return w.sessionCaller(cmp.Or(target.session, w.session), target)
		})},
	{id: "session-other", what: "the broker token of " + callerOtherSession + ", a session no request names, in session-own's shape",
		present: callerBrokered(func(_ *testing.T, w *callerWorld, target callerTarget) string {
			return w.sessionCaller(callerOtherSession, target)
		})},
	{id: "session-none", what: "a live broker token that names no session: a machine login's own access token",
		present: callerBrokered(func(_ *testing.T, w *callerWorld, _ callerTarget) string { return w.says(machineLoginToken(w.key.jkt)) })},
	{id: "service-only", what: "the broker token of " + callerMachineSession + ", a machine nobody has signed in on: it names the session and the service " +
		brokerTestService + ", no person and no project, under the project scope person (serviceOnlyToken)",
		present: callerServiceOnly},
	{id: "service-only-login", what: "the same broker token, sending the Dispatch-Login alice: a press alice made, sent from a machine nobody has signed in on",
		present: callerPressed(callerServiceOnly, "alice")},
	{id: "job", what: "a job's broker token of " + callerJobSession + ": it names the job's identity " + brokerTestJob + " as its service, " +
		"no person and no OAuth scope, under the project scope named for the request's one project (liveJobNamedToken)",
		present: callerBrokered(func(_ *testing.T, w *callerWorld, target callerTarget) string {
			answer := liveJobNamedToken(w.key.jkt)
			answer.Session, answer.Projects, answer.ExpiresAt = callerJobSession, []string{target.project}, time.Now().Add(pastTheRun).Unix()
			return w.says(answer)
		})},
	{id: "account-entry", what: "the broker token of " + callerAccountSession + " minted from an account entry that names no person and no project: " +
		"it names the account " + brokerTestAccount + " as its service, under the project scope named (personlessAccountToken)",
		present: callerBrokered(func(_ *testing.T, w *callerWorld, _ callerTarget) string {
			answer := personlessAccountToken(w.key.jkt)
			answer.Session, answer.ExpiresAt = callerAccountSession, time.Now().Add(pastTheRun).Unix()
			return w.says(answer)
		})},
	{id: "read-only", what: "a read-only broker token with no cut: a machine login's token narrowed to reading, acting for alice and listing the request's projects",
		present: callerBrokered(func(t *testing.T, w *callerWorld, target callerTarget) string {
			answer := callerNarrowed(t, w, "machine-login")
			answer.Session, answer.Person, answer.Projects = callerReaderSession, "alice", target.projects
			return w.says(answer)
		})},
	{id: "read-only-cut", what: "the same read-only broker token with a cut: the database's clock once its world was made, after every row its seed made",
		present: callerBrokered(func(t *testing.T, w *callerWorld, target callerTarget) string {
			answer := callerNarrowed(t, w, "machine-login-with-a-cut")
			answer.Session, answer.Person, answer.Projects, answer.AsOf = callerCutSession, "alice", target.projects, w.cut
			return w.says(answer)
		})},
	{id: "results", what: "a CI job's results token for the request's project, of a run on " + callerResultsRepo,
		present: callerBrokered(func(_ *testing.T, w *callerWorld, target callerTarget) string {
			workflowRef := callerResultsRepo + "/" + specResultsWorkflowPath + "@refs/heads/main"
			return w.says(ciphertoken.Introspection{
				Active: true, Session: fmt.Sprintf("ci-run:%s#%d", callerResultsRepo, specResultsCheckRun), Person: "alice",
				ProjectScope: ciphertoken.ProjectScopeResults, Projects: []string{target.project},
				Scope: ciphertoken.ScopeResults, ExpiresAt: time.Now().Add(pastTheRun).Unix(),
				ClientID: ciphertoken.ExchangeClientID, Thumbprint: w.key.jkt,
				CI: &ciphertoken.CIRun{
					Repository: callerResultsRepo, WorkflowRef: workflowRef, Ref: "refs/heads/main", SHA: specResultsCommit,
					JobWorkflowSHA: specResultsCommit, EventName: "push", RunID: "42", RunAttempt: "1",
					RunnerEnvironment: "github-hosted", CheckRunID: fmt.Sprint(specResultsCheckRun),
				},
			})
		})},
	{id: "approve-only", what: "alice's approve-only broker token, which lists no project by its shape",
		present: callerBrokered(func(_ *testing.T, w *callerWorld, _ callerTarget) string {
			answer := approveOnlyAnswer(w.key.jkt)
			answer.Session, answer.Person, answer.ExpiresAt = callerApproverSession, "alice", time.Now().Add(pastTheRun).Unix()
			return w.says(answer)
		})},
	{id: "daemon-other", what: "the broker token of another project's Legion daemon: session " + legionDaemonSessionPrefix + callerOtherProject +
		", legion-status, acting for alice, named scope [" + callerOtherProject + "]",
		present: callerBrokered(func(_ *testing.T, w *callerWorld, _ callerTarget) string {
			return w.sessionToken(legionDaemonSessionPrefix+callerOtherProject, ciphertoken.ScopeLegionStatus, []string{callerOtherProject})
		})},
	{id: "service-account-listed", what: "a verified service-account token whose subject Deps.ProjectRepositoryReaders, Deps.AccessAccounts and Deps.SessionMoveConsumers list, which names a service and no person",
		present: callerPresentsBearer(func(_ *testing.T, w *callerWorld, _ callerTarget) string { return w.serviceListed })},
	{id: "service-account-unlisted", what: "a verified service-account token whose subject Deps.ProjectRepositoryReaders, Deps.AccessAccounts and Deps.SessionMoveConsumers do not list",
		present: callerPresentsBearer(func(_ *testing.T, w *callerWorld, _ callerTarget) string { return w.serviceUnlisted })},
	{id: "roster-reader", what: "the read-only broker token of " + callerRosterService + ", the service Deps.ExclusionRosterReaders lists for " +
		driveProject + ": it names that service as its session and its service, no person, under the project scope none",
		only: []string{http.MethodGet + " /api/v2/projects/{key}/exclusion-roster"},
		present: callerBrokered(func(_ *testing.T, w *callerWorld, _ callerTarget) string {
			answer := readOnlyToken(w.key.jkt)
			answer.Session, answer.Service, answer.ExpiresAt = callerRosterService, callerRosterService, time.Now().Add(pastTheRun).Unix()
			return w.says(answer)
		})},
	{id: "restricted", what: "the sign-in cookie of " + callerRestricted + ", a restricted member whom only " + callerOtherProject + "'s list names",
		present: callerCookie(callerRestricted)},
	{id: "outsider", what: "the sign-in cookie of " + callerOutsider + ", a full member whom no list names, who does not see the private projects the request's rows are in",
		present: callerCookie(callerOutsider)},
	{id: "issue-creator", what: "the broker token of " + callerCreatorSession + ", a marked project controller's: acting for alice, named for " + callerOtherProject +
		" alone and holding issue-create, while the body names the request's project",
		only: callerIssueCreateMounts,
		present: callerBrokered(func(_ *testing.T, w *callerWorld, _ callerTarget) string {
			return w.sessionToken(callerCreatorSession, model.ScopeIssueCreate, []string{callerOtherProject})
		})},
	{id: "person-pod", what: "the broker token of " + callerPodSession + ", the session of a person's pod: acting for alice under the project " +
		"scope person, listing the request's projects, and minted for her pod (PersonPod), so it holds person and is not her",
		only: callerPersonDecisionMounts,
		present: callerBrokered(func(_ *testing.T, w *callerWorld, target callerTarget) string {
			return w.says(ciphertoken.Introspection{
				Active: true, Session: callerPodSession, Person: "alice", ProjectScope: ciphertoken.ProjectScopePerson, Projects: target.projects,
				Scope: "dispatch.write", PersonPod: true, ExpiresAt: time.Now().Add(pastTheRun).Unix(), ClientID: ciphertoken.ExchangeClientID,
				Thumbprint: w.key.jkt,
			})
		})},
	{id: "daemon", what: "the broker token of the Legion daemon of the request's project: session " + legionDaemonSessionPrefix +
		"<project>, legion-status, acting for alice, named scope [<project>]",
		present: callerBrokered(func(_ *testing.T, w *callerWorld, target callerTarget) string {
			return w.sessionToken(legionDaemonSessionPrefix+target.project, ciphertoken.ScopeLegionStatus, []string{target.project})
		})},
}

// callerServiceOnly presents the broker token of callerMachineSession, which names a session and a
// service and no person (serviceOnlyToken).
var callerServiceOnly = callerBrokered(func(_ *testing.T, w *callerWorld, _ callerTarget) string {
	answer := serviceOnlyToken(w.key.jkt)
	answer.Session, answer.ExpiresAt = callerMachineSession, time.Now().Add(pastTheRun).Unix()
	return w.says(answer)
})

// callerCookie presents login's sign-in cookie.
func callerCookie(login string) func(*testing.T, *callerWorld, callerSend, callerTarget) *http.Request {
	return func(t *testing.T, w *callerWorld, send callerSend, _ callerTarget) *http.Request {
		request := send.request(t, "", "")
		request.AddCookie(w.cookies[login])
		return request
	}
}

// callerPressed is present's request naming pressed as the person who pressed the write
// (contracts.DispatchLoginHeader), as the page sends with every write.
func callerPressed(present func(*testing.T, *callerWorld, callerSend, callerTarget) *http.Request, pressed string) func(*testing.T, *callerWorld, callerSend, callerTarget) *http.Request {
	return func(t *testing.T, w *callerWorld, send callerSend, target callerTarget) *http.Request {
		request := present(t, w, send, target)
		request.Header.Set(contracts.DispatchLoginHeader, pressed)
		return request
	}
}

// callerPresentsBearer presents a bearer token: a personal token, the shared token or a
// service-account token, none of which proves a session (callerSend.withBearerActor).
func callerPresentsBearer(token func(*testing.T, *callerWorld, callerTarget) string) func(*testing.T, *callerWorld, callerSend, callerTarget) *http.Request {
	return func(t *testing.T, w *callerWorld, send callerSend, target callerTarget) *http.Request {
		return send.withBearerActor(w.session).request(t, "Bearer "+token(t, w, target), "")
	}
}

// callerBrokered presents a broker token under DPoP, with a fresh proof of the world's key.
func callerBrokered(token func(*testing.T, *callerWorld, callerTarget) string) func(*testing.T, *callerWorld, callerSend, callerTarget) *http.Request {
	return func(t *testing.T, w *callerWorld, send callerSend, target callerTarget) *http.Request {
		return w.brokered(t, send, token(t, w, target))
	}
}

// callerNarrowed is the broker's golden answer for a token narrowed from kind, bound to the
// world's key and live past the run (ciphertokentest.NarrowedAnswers).
func callerNarrowed(t *testing.T, w *callerWorld, kind string) ciphertoken.Introspection {
	t.Helper()
	answer, ok := ciphertokentest.NarrowedAnswers(t, w.key.jkt, callerReaderSession, time.Now().Add(pastTheRun).Unix())[kind]
	if !ok || (kind == "machine-login-with-a-cut") != (answer.AsOf != "") {
		t.Fatalf("the golden narrowed answers hold no %s answer of the shape this caller needs: %+v", kind, answer)
	}
	return answer
}

// callerMount is one mount the table has rows for: a row of the route table, or one of the two
// sockets register mounts beside it.
type callerMount struct {
	method, pattern string
	// route is the mount's row of the table, and the zero route for a socket.
	route  apiRoute
	socket bool
	// hook is a row only a server with the test hooks on mounts.
	hook bool
}

func (mount callerMount) name() string { return mount.method + " " + mount.pattern }

// writes is whether a call of the mount can change what a later call finds: every row but a GET
// the read class says writes nothing, and no socket, whose upgrade writes nothing.
func (mount callerMount) writes() bool {
	return !mount.socket && (mount.method != http.MethodGet || mount.route.Read.Writes != readWritesNothing)
}

// needsPerson is whether every caller of the mount needs the person scope, as the route index
// lists the route's scopes (routeIndexEntries), which name the same scopes on the base and on a
// tree whose routes declare who may call them; no socket needs one.
func (mount callerMount) needsPerson() bool {
	return !mount.socket && slices.Contains(routeIndexEntries([]apiRoute{mount.route})[0].Scopes, model.ScopePerson)
}

// sessionOf is the session target names in the mount's {session_id}, and "" where the pattern
// names none.
func (mount callerMount) sessionOf(target string) string {
	path, _, _ := strings.Cut(target, "?")
	values := strings.Split(path, "/")
	for at, segment := range strings.Split(mount.pattern, "/") {
		if segment == "{session_id}" && at < len(values) {
			if session, err := url.PathUnescape(values[at]); err == nil {
				return session
			}
		}
	}
	return ""
}

// callerDocumentService is a document service that serves the document socket and nothing else:
// register reads only that of Deps.Docs to mount the socket, and callerMounts' server reads
// nothing.
type callerDocumentService struct{ docs.API }

func (callerDocumentService) ServeHTTP(http.ResponseWriter, *http.Request) {}
func (callerDocumentService) RefuseHiddenDocument(http.ResponseWriter)     {}

// A deployment's document service serves the document socket, so register mounts it there, as it
// does on callerMounts' server.
var (
	_ documentSocket = (*docs.Service)(nil)
	_ documentSocket = callerDocumentService{}
)

// callerMounts is every mount the table has rows for, read from the code: each row of the table
// with the test hooks on (readOnlyTable), a hook where a deployment's table does not hold it, and
// each mount register makes beside the table's rows for a deployment, whose document service
// serves the document socket: the two sockets.
func callerMounts(t *testing.T) []callerMount {
	t.Helper()
	lifetime, end := context.WithCancel(context.Background())
	defer end()
	mux := &routing.RecordingMux{}
	served := register(mux, lifetime, Deps{Docs: callerDocumentService{}})
	deployed := map[string]bool{}
	for _, route := range served.routes() {
		deployed[route.Method+" "+route.Pattern] = true
	}
	var mounts []callerMount
	for _, route := range readOnlyTable() {
		mount := callerMount{method: route.Method, pattern: route.Pattern, route: route}
		mount.hook = !deployed[mount.name()]
		mounts = append(mounts, mount)
	}
	for _, mounted := range mux.Mounts {
		if deployed[mounted.Pattern] {
			continue
		}
		method, path, _ := strings.Cut(mounted.Pattern, " ")
		mounts = append(mounts, callerMount{method: method, pattern: path, socket: true})
	}
	if sockets := len(mounts) - len(readOnlyTable()); sockets != 2 {
		t.Fatalf("register mounted %d mounts beside the route table's rows, want the two sockets: %v", sockets, mux.Mounts)
	}
	return mounts
}

// callerRuleCheck is what a tree whose routes declare who may call them adds to the test
// (route_callers_db_test.go), which reads the rule: the rows a decision changed, and passes (b),
// (c) and (d).
type callerRuleCheck struct {
	// decided names the decision that changes the base's answer want for kind on mount, and the
	// answer the decision gives in its place, which it reads off the base's answers (want; base,
	// the base's answer to another kind of caller on the same mount and server; and public, the
	// base's answer to a kind of caller on that mount in the world whose projects are public) and,
	// for a decision that holds of the router's refusals alone, which judge then holds the answer
	// to, off got, the head's answer; ok is false where no decision changes it.
	decided func(mount callerMount, kind capturedCaller, want callerAnswer, got callerReply, base, public func(caller string) (callerAnswer, bool)) (decision string, expected callerReply, ok bool)
	// judge sends built as kind through the mount's own chain once its answer is held, and
	// records what passes (b), (c) and (d) find of it; want is the base's answer, or the one a
	// decision gave in its place.
	judge func(t *testing.T, run *callerRun, w *callerWorld, mount callerMount, kind capturedCaller, built callerBuilt, want callerReply)
	// passes is the name of each pass it records failures and counts under.
	passes []string
}

// callerRuleChecks is nil on a tree whose routes declare no caller rule, the base's;
// route_callers_db_test.go sets it where they do.
var callerRuleChecks *callerRuleCheck

// passBase is the pass every tree runs.
const passBase = "pass (a): each answer is the base's"

// callerWriteLanes is how many worlds the deployment's writes are dealt to: each write makes its
// target fresh for every caller its answer may have changed, so in one world they would be the
// run's longest chain by far.
const callerWriteLanes = 4

// callerRun is one run of the test over every mount: in capture, the answers it got, and
// otherwise the table's rows, which of them an answer was held to, and each pass's failures and
// counts.
type callerRun struct {
	capture bool
	mu      sync.Mutex
	got     []callerAnswer
	want    map[callerRow]callerAnswer
	held    map[callerRow]bool
	// failures and counts are each pass's, by its name.
	failures map[string][]string
	counts   map[string]map[string]int
}

// fail records a failure of pass, which its subtest reports.
func (run *callerRun) fail(pass, format string, args ...any) {
	run.mu.Lock()
	defer run.mu.Unlock()
	run.failures[pass] = append(run.failures[pass], fmt.Sprintf(format, args...))
}

// count counts one send pass judged, under label.
func (run *callerRun) count(pass, label string) {
	run.mu.Lock()
	defer run.mu.Unlock()
	if run.counts[pass] == nil {
		run.counts[pass] = map[string]int{}
	}
	run.counts[pass][label]++
}

// callerBuilt is one valid request of a mount, built on a world, and what the callers that name
// projects or a session name for it.
type callerBuilt struct {
	send   callerSend
	target callerTarget
	// sentKey is the Idempotency-Key the request as its caller presented it sent, "" for none
	// (answers sets it).
	sentKey string
}

// answers sends mount's valid request on w as each kind of caller in turn that is sent on it, and
// takes each answer (take). A mount that writes is sent a target made fresh for each caller that
// follows an answer which may have changed the last one (leavesItsTarget), so no caller finds what
// another's call changed.
func (run *callerRun) answers(t *testing.T, w *callerWorld, mount callerMount, build func(t *testing.T) callerBuilt) {
	t.Helper()
	var built callerBuilt
	untouched := false
	for _, kind := range capturedCallers {
		if kind.only != nil && !slices.Contains(kind.only, mount.name()) {
			continue
		}
		if untouched {
			built.send = built.send.rekeyed()
		} else {
			built = build(t)
		}
		request := kind.present(t, w, built.send, built.target)
		built.sentKey = request.Header.Get(contracts.IdempotencyKeyHeader)
		reply := w.send(t, mount, request)
		untouched = !mount.writes() || reply.leavesItsTarget()
		answer := callerAnswer{
			Method: mount.method, Pattern: mount.pattern, Hooks: callerSetting(w.server.hooks), IssueCreateScope: w.server.issueCreateScopeSetting(),
			Projects: w.server.projectsSetting(), Caller: kind.id, Status: reply.status, Code: reply.code, WWWAuthenticate: reply.challenge,
			Connection: reply.connection, CacheControl: reply.cacheControl, NamesKey: reply.namesKey, NamesExpiry: reply.namesExpiry,
		}
		if want, ok := run.take(answer, mount, kind); ok && callerRuleChecks != nil {
			callerRuleChecks.judge(t, run, w, mount, kind, built, want)
		}
	}
}

// take keeps got for the table in capture. Otherwise it holds got to its row of the table: the
// status, the code, the WWW-Authenticate, Connection and Cache-Control headers, each or its
// absence, whether it names the request's Idempotency-Key back and whether it names a personal
// token's expiry (pass (a)), or, where a decision changes the row (callerRuleCheck.decided), to the
// answer the decision gives in its place, which a decision read off the base's answers gives
// whatever got is, and one that reads got gives only where got is it. It answers the answer it
// held got to, and false where the table holds no row for it or in capture.
func (run *callerRun) take(got callerAnswer, mount callerMount, kind capturedCaller) (callerReply, bool) {
	run.mu.Lock()
	if run.capture {
		run.got = append(run.got, got)
		run.mu.Unlock()
		return callerReply{}, false
	}
	want, ok := run.want[got.row()]
	if ok {
		run.held[got.row()] = true
	}
	run.mu.Unlock()
	where := got.where()
	if !ok {
		run.fail(passBase, "%s answered %s, and %s holds no row for it: a mount or a caller the table was not captured with", where, got.reply(), callerAnswersPath)
		return callerReply{}, false
	}
	if callerRuleChecks != nil {
		public := want
		public.Projects = callerServer{public: true}.projectsSetting()
		if decision, expected, decided := callerRuleChecks.decided(mount, kind, want, got.reply(), run.baseOf(want), run.baseOf(public)); decided {
			if got.reply() != expected {
				run.fail(passBase, "%s answered %s; the base answered %s, which %s changes to %s", where, got.reply(), want.reply(), decision, expected)
			} else {
				run.count(passBase, "changed by "+decision)
			}
			return expected, true
		}
	}
	if got.reply() != want.reply() {
		run.fail(passBase, "%s answered %s, and the base answered %s", where, got.reply(), want.reply())
	} else {
		run.count(passBase, "the base's answer")
	}
	return want.reply(), true
}

// baseOf is the base's answer to each kind of caller on row's mount and server, by its id.
func (run *callerRun) baseOf(row callerAnswer) func(caller string) (callerAnswer, bool) {
	return func(caller string) (callerAnswer, bool) {
		answer, ok := run.want[callerRow{row.Pattern, row.Method, row.Hooks, row.IssueCreateScope, row.Projects, caller}]
		return answer, ok
	}
}

// send carries request to the world's server and answers what it answered: a row through the
// world's handler, and a socket's upgrade dialed on a listener of it, since an upgrade takes the
// connection over.
func (w *callerWorld) send(t *testing.T, mount callerMount, request *http.Request) callerReply {
	t.Helper()
	sent, key := request.Method+" "+request.URL.RequestURI(), request.Header.Get(contracts.IdempotencyKeyHeader)
	if !mount.socket {
		response := httptest.NewRecorder()
		w.handler.ServeHTTP(response, request)
		return callerReplyOf(t, sent, response.Code, response.Result().Header, response.Body, key)
	}
	conn, response, err := dialLive(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(w.listener.URL, "http")+request.URL.RequestURI(), request.Header)
	if conn != nil {
		_ = conn.Close()
	}
	if response == nil {
		t.Fatalf("the upgrade of %s got no answer: %v", mount.name(), err)
	}
	return callerReplyOf(t, sent, response.StatusCode, response.Header, response.Body, key)
}

// TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmit holds every mount to the answer the base gives
// each kind of caller. The mounts are read from the code (callerMounts): each row of the route
// table, the test hooks among them, and the two sockets. Each is sent its valid request
// (callerRequests) as each kind of caller (capturedCallers), on a server that mounts it: a test
// hook on one with the test hooks on, and every other mount on one with them off, and again on one
// whose world leaves its projects public; the two issue-create mounts also on one with
// Deps.IssueCreateScope on. Once every mount has been sent, each pass is a subtest of its own:
//
//   - (a) Each answer's status, code, WWW-Authenticate, Connection and Cache-Control, whether it
//     names the request's Idempotency-Key back and whether it names a personal token's expiry
//     (Dispatch-Token-Expires), must be its row's of
//     testdata/caller_answers_base.json, or, where a decision changes the row, the answer the
//     decision gives in its place (callerRuleCheck.decided); a mount or a caller with no row
//     fails, and so does a row no answer was held to. The mounts no caller is answered below 400
//     on must be the ones callerUnadmitted names.
//   - (b), (c) and (d), on a tree whose routes declare who may call them, are
//     route_callers_db_test.go's (callerRuleChecks).
//
// With -capture-caller-answers the test writes that table from the answers it gets, and judges no
// pass but the mounts no caller is answered below 400 on, which must be callerUnadmitted's for it
// to write the table. The table is the base's only where the tree's product code is: it names the
// base's commit and the command.
//
// Each server setting has a world of the reads and one of the writes, and the deployment's writes,
// the most, are dealt by their order to callerWriteLanes worlds of their own; each world runs as a
// subtest of its own beside the others. Within a world the mounts are sent one after another, in
// the table's order, since a write's answer and the order a later request finds it in decide what
// a caller after it is answered.
func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmit(t *testing.T) {
	t.Parallel()
	began := time.Now()
	mounts := callerMounts(t)
	requests := callerRequests(t, mounts)
	run := &callerRun{capture: *captureCallerAnswers, failures: map[string][]string{}, counts: map[string]map[string]int{}}
	if !run.capture {
		run.want, run.held = map[callerRow]callerAnswer{}, map[callerRow]bool{}
		table := readCallerAnswers(t)
		if table.BaseCommit != callerAnswersBaseCommit || table.Command != callerAnswersCommand {
			t.Errorf("%s names base %s and the command %q, and the table is captured at %s with %q", callerAnswersPath,
				table.BaseCommit, table.Command, callerAnswersBaseCommit, callerAnswersCommand)
		}
		if !slices.Equal(table.Callers, callerEntries()) {
			t.Errorf("%s names the callers %v, and the test sends %v", callerAnswersPath, table.Callers, callerEntries())
		}
		for _, row := range table.rows(t) {
			if _, twice := run.want[row.row()]; twice {
				t.Fatalf("%s holds two rows for %+v", callerAnswersPath, row.row())
			}
			run.want[row.row()] = row
		}
	}
	service, iap := newServiceTokenIssuer(t), newCallerIAP(t)
	// The worlds run inside one subtest, which ends only once every world has, so the test's
	// passes read every answer.
	t.Run("worlds", func(t *testing.T) {
		for _, server := range callerServers {
			for _, reads := range []bool{true, false} {
				var sent []callerMount
				for _, mount := range mounts {
					if server.sends(mount) && (mount.method == http.MethodGet) == reads {
						sent = append(sent, mount)
					}
				}
				if len(sent) == 0 {
					continue
				}
				lanes := 1
				if !reads && (server == callerServer{} || server == callerServer{public: true}) {
					lanes = callerWriteLanes
				}
				for lane := range lanes {
					name := fmt.Sprintf("writes, %s, lane %d of %d", server, lane+1, lanes)
					if reads {
						name = "reads, " + server.String()
					}
					t.Run(name, func(t *testing.T) {
						t.Parallel()
						var world *callerWorld
						if reads {
							world = newCallerReads(t, server, service, iap)
						} else {
							world = newCallerWrites(t, server, service, iap)
						}
						for at := lane; at < len(sent); at += lanes {
							mount := sent[at]
							t.Run(mount.name(), func(t *testing.T) {
								run.answers(t, world, mount, requests[mount.name()](t, world, mount))
							})
						}
					})
				}
			}
		}
	})
	// A world that failed, at its making or on a mount, may have sent only some of its mounts; the
	// passes still judge every answer the worlds took, so what they find is named beside that
	// failure, and no row a failed world did not reach is called unheld.
	worldFailed := t.Failed()
	if run.capture {
		if worldFailed {
			return
		}
		t.Logf("%s", callerTally(run.got, mounts, time.Since(began)))
		if problems := callerUnadmittedProblems(run.got, mounts); len(problems) > 0 {
			t.Errorf("the table is not written: %s", strings.Join(problems, "\n"))
			return
		}
		callerTableOf(run.got).write(t)
		return
	}
	var rows []callerAnswer
	var unheld []string
	for name, row := range run.want {
		rows = append(rows, row)
		if !run.held[name] && !worldFailed {
			unheld = append(unheld, row.where())
		}
	}
	t.Logf("%s", callerTally(rows, mounts, time.Since(began)))
	passes := []string{passBase}
	if callerRuleChecks != nil {
		passes = append(passes, callerRuleChecks.passes...)
	}
	for _, pass := range passes {
		t.Run(pass, func(t *testing.T) {
			if pass == passBase && len(unheld) > 0 {
				slices.Sort(unheld)
				t.Errorf("%d rows of %s name a mount or a caller that no answer was held to: nothing serves the mount, or no caller is of the kind:\n\t%s",
					len(unheld), callerAnswersPath, strings.Join(unheld, "\n\t"))
			}
			if pass == passBase {
				for _, problem := range callerUnadmittedProblems(rows, mounts) {
					t.Error(problem)
				}
			}
			failures := slices.Sorted(slices.Values(run.failures[pass]))
			for _, failure := range failures {
				t.Error(failure)
			}
			counts := run.counts[pass]
			judged := 0
			var lines []string
			for _, label := range slices.Sorted(maps.Keys(counts)) {
				judged += counts[label]
				lines = append(lines, fmt.Sprintf("%s: %d", label, counts[label]))
			}
			t.Logf("%d sends judged, %d failures; by kind:\n\t%s", judged, len(failures), strings.Join(lines, "\n\t"))
			if judged == 0 {
				t.Error("the pass judged no send")
			}
		})
	}
}

// callerUnadmitted is each mount no kind of caller is answered below 400 on, on these worlds, and
// why no request to it is valid there. Every other mount answers some caller below 400, so its
// request is valid and a caller its rule admits reaches its handler and succeeds.
var callerUnadmitted = map[string]string{
	"POST /api/v1/artifacts/{id}/restores": callerNoRestore,
	"POST /api/v2/artifacts/{id}/restores": callerNoRestore,
	"POST /api/v2/session-moves":           callerNoBoxSession,
	"POST /api/v2/session-moves/consume":   callerNoBoxSession,
	"POST /api/v2/session-moves/assign":    "an assignment reads the session's owner from the Envoy listener's registration of the session (sessionMoveRegistryOwner), which no world's listener serves",
}

const callerNoRestore = "no build of Dispatch restores a document yet: restoreArtifact answers 409 RESTORE_NOT_AVAILABLE once it has read the document"

const callerNoBoxSession = "a session move is reserved by a session's own box sign-in token alone, the reservation a consumption needs, and no caller of these worlds presents one"

// callerUnadmittedOf is each of mounts no row of rows answered below 400, in the order of mounts.
func callerUnadmittedOf(rows []callerAnswer, mounts []callerMount) []string {
	admitted := map[string]bool{}
	for _, row := range rows {
		if row.Status < http.StatusBadRequest {
			admitted[row.Method+" "+row.Pattern] = true
		}
	}
	var unadmitted []string
	for _, mount := range mounts {
		if !admitted[mount.name()] {
			unadmitted = append(unadmitted, mount.name())
		}
	}
	return unadmitted
}

// callerUnadmittedProblems is each difference between the mounts rows answered no caller below 400
// on and the ones callerUnadmitted names: a mount it does not name, and a mount it names that some
// caller was answered below 400 on or that is no mount of mounts.
func callerUnadmittedProblems(rows []callerAnswer, mounts []callerMount) []string {
	var problems []string
	unadmitted := callerUnadmittedOf(rows, mounts)
	for _, name := range unadmitted {
		if _, listed := callerUnadmitted[name]; !listed {
			problems = append(problems, fmt.Sprintf("no caller was answered below 400 on %s, which callerUnadmitted does not name: "+
				"give its request the state a caller its rule admits succeeds on, or name the mount with the reason no request to it is valid", name))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(callerUnadmitted)) {
		if !slices.Contains(unadmitted, name) {
			problems = append(problems, fmt.Sprintf("callerUnadmitted names %s, on which a caller was answered below 400 or which no server mounts: "+
				"take it off the list", name))
		}
	}
	return problems
}

// callerTally is the run in a few lines: how many rows, mounts and callers, how many rows of each
// caller answered below 400, how many GET mounts a session's broker token resolves on (session-own
// answered other than 401), the mounts no caller was answered below 400 on, and how long the run
// took.
func callerTally(rows []callerAnswer, mounts []callerMount, took time.Duration) string {
	byCaller := map[string]int{}
	gets, resolved, live := 0, 0, false
	for _, row := range rows {
		if row.Status < http.StatusBadRequest {
			byCaller[row.Caller]++
		}
		if row.Method != http.MethodGet || row.Caller != "session-own" {
			continue
		}
		gets++
		if row.Status != http.StatusUnauthorized {
			resolved++
			live = live || row.Pattern == liveSocketPattern
		}
	}
	var callers []string
	for _, kind := range capturedCallers {
		callers = append(callers, fmt.Sprintf("%s %d", kind.id, byCaller[kind.id]))
	}
	refused := callerUnadmittedOf(rows, mounts)
	return fmt.Sprintf("%d rows of %d mounts and %d callers in %s; answered below 400, by caller: %s; "+
		"a session's broker token resolves on %d of %d GET mounts (GET %s among them: %t); %d mounts no caller was answered below 400 on:\n\t%s",
		len(rows), len(mounts), len(capturedCallers), took.Round(time.Second), strings.Join(callers, ", "),
		resolved, gets, liveSocketPattern, live, len(refused), strings.Join(refused, "\n\t"))
}
