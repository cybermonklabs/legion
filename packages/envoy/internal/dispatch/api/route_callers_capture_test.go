package api

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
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
	"github.com/sjawhar/envoy/internal/testwait"
)

var captureCallerAnswers = flag.Bool("capture-caller-answers", false,
	"write testdata/caller_answers_base.json from this tree's answers, in place of holding the tree to it")

const (
	callerReaderSession   = "ses_caller_reader01"
	callerCutSession      = "ses_caller_cut0001"
	callerApproverSession = "ses_caller_approve1"
	callerMachineSession  = "ses_caller_machine1"
	callerJobSession      = "ses_caller_job00001"
	callerAccountSession  = "ses_caller_account1"
	callerCreatorSession  = "ses_caller_creator1"
	callerPodSession      = "ses_caller_pod0001"
	callerOutsiderPod     = "ses_caller_podout1"
	callerElsewherePod    = "ses_caller_podels1"
	callerElsewhere       = "ses_caller_named01"
)

const callerResultsRepo = specResultsRepository

var callerUnkeyedMounts = []string{"POST /api/v1/comments/{id}/reply", "POST /api/v1/messages/{id}/reply", "POST /api/v1/messages/{id}/deliveries/{attempt}/accept"}

var callerIssueCreateMounts = []string{"POST /api/v1/issues", "POST /api/v2/issues"}

var callerPersonDecisionMounts = []string{"POST /api/v1/asks/{id}/answer", "POST /api/v1/asks/{id}/decline", "PUT /api/v1/asks/{id}/asked-of"}

var callerDaemonMounts = []string{
	"PUT /api/v1/issues/{key}/attestations/{generation}/{task}/{attester}/{place}",
	"PUT /api/v1/issues/{key}/plans/{id}",
	"PUT /api/v1/issues/{key}/pull-request-attestations/{generation}/{task}/{attester}/{place}/{owner}/{repo}/{number}",
	"PUT /api/v1/issues/{key}/role-holders",
	"PUT /api/v1/issues/{key}/steps/{id}/experiment",
	"PUT /api/v1/issues/{key}/steps/{id}/rating",
	"PUT /api/v2/issues/{key}/attestations/{generation}/{task}/{attester}/{place}",
	"PUT /api/v2/issues/{key}/plans/{id}",
	"PUT /api/v2/issues/{key}/pull-request-attestations/{generation}/{task}/{attester}/{place}/{owner}/{repo}/{number}",
	"PUT /api/v2/issues/{key}/role-holder-session-set",
	"PUT /api/v2/issues/{key}/role-holder-set",
	"PUT /api/v2/issues/{key}/steps/{id}/experiment",
	"PUT /api/v2/issues/{key}/steps/{id}/rating",
}

type callerSend struct {
	method, target string
	body           any
	raw            []byte
	contentType    string
	header         http.Header
	bearerActor    bool
}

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
	var body io.Reader
	if payload != nil {
		body = bytes.NewReader(payload)
	}
	request := httptest.NewRequest(s.method, s.target, body)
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

func (s callerSend) rekeyed() callerSend {
	if s.header.Get(contracts.IdempotencyKeyHeader) == "" {
		return s
	}
	s.header = s.header.Clone()
	s.header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
	return s
}

type capturedCaller struct {
	id, what string
	only     []string
	present  func(t *testing.T, w *callerWorld, send callerSend, target callerTarget) *http.Request
}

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
	{id: "personal-person-login", what: "the same personal token, sending the Dispatch-Login alice, its owner: a write that names who pressed it runs only for that person, at a browser or as the owner of a personal token that holds person",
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
			return w.personSessionToken(callerPodSession, "alice", target.projects, true)
		})},
	{id: "person-pod-hidden", what: "the broker token of " + callerOutsiderPod + ", the session of " + callerOutsider + "'s pod, in person-pod's " +
		"shape: the person it acts for does not see the private projects the request's rows are in",
		only: callerPersonDecisionMounts,
		present: callerBrokered(func(_ *testing.T, w *callerWorld, target callerTarget) string {
			return w.personSessionToken(callerOutsiderPod, callerOutsider, target.projects, true)
		})},
	{id: "person-pod-elsewhere", what: "the broker token of " + callerElsewherePod + ", alice's pod's session, in person-pod's shape " +
		"but listing " + callerOtherProject + " alone, another project than the request's",
		only: callerPersonDecisionMounts,
		present: callerBrokered(func(_ *testing.T, w *callerWorld, _ callerTarget) string {
			return w.personSessionToken(callerElsewherePod, "alice", []string{callerOtherProject}, true)
		})},
	{id: "person-elsewhere", what: "the broker token of " + callerElsewhere + ", acting for alice under the project scope person and listing " +
		callerOtherProject + " alone: it holds person and names another project than the request's, sent on the Legion daemons' writes",
		only: callerDaemonMounts,
		present: callerBrokered(func(_ *testing.T, w *callerWorld, _ callerTarget) string {
			return w.personSessionToken(callerElsewhere, "alice", []string{callerOtherProject}, false)
		})},
	{id: "daemon", what: "the broker token of the Legion daemon of the request's project: session " + legionDaemonSessionPrefix +
		"<project>, legion-status, acting for alice, named scope [<project>]",
		present: callerBrokered(func(_ *testing.T, w *callerWorld, target callerTarget) string {
			return w.sessionToken(legionDaemonSessionPrefix+target.project, ciphertoken.ScopeLegionStatus, []string{target.project})
		})},
}

var callerServiceOnly = callerBrokered(func(_ *testing.T, w *callerWorld, _ callerTarget) string {
	answer := serviceOnlyToken(w.key.jkt)
	answer.Session, answer.ExpiresAt = callerMachineSession, time.Now().Add(pastTheRun).Unix()
	return w.says(answer)
})

func callerCookie(login string) func(*testing.T, *callerWorld, callerSend, callerTarget) *http.Request {
	return func(t *testing.T, w *callerWorld, send callerSend, _ callerTarget) *http.Request {
		request := send.request(t, "", "")
		request.AddCookie(w.cookies[login])
		return request
	}
}

func callerPressed(present func(*testing.T, *callerWorld, callerSend, callerTarget) *http.Request, pressed string) func(*testing.T, *callerWorld, callerSend, callerTarget) *http.Request {
	return func(t *testing.T, w *callerWorld, send callerSend, target callerTarget) *http.Request {
		request := present(t, w, send, target)
		request.Header.Set(contracts.DispatchLoginHeader, pressed)
		return request
	}
}

func callerPresentsBearer(token func(*testing.T, *callerWorld, callerTarget) string) func(*testing.T, *callerWorld, callerSend, callerTarget) *http.Request {
	return func(t *testing.T, w *callerWorld, send callerSend, target callerTarget) *http.Request {
		return send.withBearerActor(w.session).request(t, "Bearer "+token(t, w, target), "")
	}
}

func callerBrokered(token func(*testing.T, *callerWorld, callerTarget) string) func(*testing.T, *callerWorld, callerSend, callerTarget) *http.Request {
	return func(t *testing.T, w *callerWorld, send callerSend, target callerTarget) *http.Request {
		return w.brokered(t, send, token(t, w, target))
	}
}

func callerNarrowed(t *testing.T, w *callerWorld, kind string) ciphertoken.Introspection {
	t.Helper()
	answer, ok := ciphertokentest.NarrowedAnswers(t, w.key.jkt, callerReaderSession, time.Now().Add(pastTheRun).Unix())[kind]
	if !ok || (kind == "machine-login-with-a-cut") != (answer.AsOf != "") {
		t.Fatalf("the golden narrowed answers hold no %s answer of the shape this caller needs: %+v", kind, answer)
	}
	return answer
}

type callerMount struct {
	method, pattern string
	route           apiRoute
	socket          bool
	hook            bool
}

func (mount callerMount) name() string { return mount.method + " " + mount.pattern }

func (mount callerMount) writes() bool {
	return !mount.socket && (mount.method != http.MethodGet || mount.route.Read.Writes != readWritesNothing)
}

func (mount callerMount) needsPerson() bool {
	return !mount.socket && slices.Contains(routeIndexEntries([]apiRoute{mount.route})[0].Scopes, model.ScopePerson)
}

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

func (mount callerMount) pathValue(target, wildcard string) string {
	return mount.pathValues(target)[strings.Trim(wildcard, "{}")]
}

func (mount callerMount) pathValues(target string) map[string]string {
	path, _, _ := strings.Cut(target, "?")
	values := strings.Split(path, "/")
	named := map[string]string{}
	for at, segment := range strings.Split(mount.pattern, "/") {
		name, wildcard := strings.CutPrefix(segment, "{")
		if !wildcard || at >= len(values) {
			continue
		}
		name = strings.TrimSuffix(name, "}")
		value := values[at]
		if rest, ok := strings.CutSuffix(name, "..."); ok {
			name, value = rest, strings.Join(values[at:], "/")
		}
		if unescaped, err := url.PathUnescape(value); err == nil {
			named[name] = unescaped
		}
	}
	return named
}

type callerDocumentService struct{ docs.API }

func (callerDocumentService) ServeHTTP(http.ResponseWriter, *http.Request) {}
func (callerDocumentService) RefuseHiddenDocument(http.ResponseWriter)     {}

var (
	_ documentSocket = (*docs.Service)(nil)
	_ documentSocket = callerDocumentService{}
)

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

type callerRuleCheck struct {
	decided   func(mount callerMount, kind capturedCaller, want callerAnswer, got callerReply, base, public func(caller string) (callerAnswer, bool)) (decision string, expected callerReply, ok bool)
	judge     func(t *testing.T, run *callerRun, w *callerWorld, mount callerMount, kind capturedCaller, built callerBuilt, want callerReply)
	witnesses func() []callerWitness
	unreached func(run *callerRun, witness callerWitness)
	passes    []string
}

var callerRuleChecks *callerRuleCheck

const (
	passBase     = "pass (a): each answer is the base's"
	passObserved = "pass (e): a request that resolves a credential or runs an access gate is observed once, under the credential it presents, and no other is observed"
)

const callerWriteLanes = 4

type callerRun struct {
	capture  bool
	mu       sync.Mutex
	got      []callerAnswer
	want     map[callerRow]callerAnswer
	held     map[callerRow]bool
	failures map[string][]string
	counts   map[string]map[string]int
	reached  map[callerReach]bool
}

func (run *callerRun) fail(pass, format string, args ...any) {
	run.mu.Lock()
	defer run.mu.Unlock()
	run.failures[pass] = append(run.failures[pass], fmt.Sprintf(format, args...))
}

func (run *callerRun) count(pass, label string) {
	run.mu.Lock()
	defer run.mu.Unlock()
	if run.counts[pass] == nil {
		run.counts[pass] = map[string]int{}
	}
	run.counts[pass][label]++
}

type callerBuilt struct {
	send    callerSend
	target  callerTarget
	sentKey string
}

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
		selected, bound := w.forCaller(t, mount, kind)
		request := kind.present(t, selected, built.send, built.target)
		built.sentKey = request.Header.Get(contracts.IdempotencyKeyHeader)
		counted := authCounts(t, selected.registry)
		reply := selected.send(t, bound, request)
		run.observed(t, selected, bound, kind, counted)
		untouched = !mount.writes() || reply.leavesItsTarget()
		answer := callerAnswer{
			Method: mount.method, Pattern: mount.pattern, Hooks: callerSetting(w.server.hooks), IssueCreateScope: w.server.issueCreateScopeSetting(),
			Projects: w.server.projectsSetting(), Caller: kind.id, Status: reply.status, Code: reply.code, WWWAuthenticate: reply.challenge,
			Connection: reply.connection, CacheControl: reply.cacheControl, NamesKey: reply.namesKey, NamesExpiry: reply.namesExpiry,
		}
		if want, ok := run.take(answer, mount, kind); ok && callerRuleChecks != nil {
			callerRuleChecks.judge(t, run, selected, bound, kind, built, want)
		}
	}
}

func (kind capturedCaller) credential() authCredential {
	switch {
	case strings.HasPrefix(kind.id, "none"):
		return authNone
	case strings.HasPrefix(kind.id, "personal-"):
		return authPersonalToken
	case strings.HasPrefix(kind.id, "service-account-"):
		return authServiceToken
	}
	switch kind.id {
	case "cookie", "cookie-changed-login", "restricted", "outsider":
		return authCookie
	case "iap":
		return authIAP
	case "shared":
		return authSharedToken
	}
	return authBrokerToken
}

// observedAs is what a request of kind to mount adds to the series, by the mount's caller rule. A
// route that takes no credential resolves the kinds that can name a limited token all the same, to
// refuse that token there: a personal token, a broker token and a service account's.
func (w *callerWorld) observedAs(mount callerMount, kind capturedCaller) map[authCredential]int64 {
	credential := kind.credential()
	if !mount.socket && mount.route.Caller.Kind == callerNone {
		switch credential {
		case authPersonalToken, authBrokerToken, authServiceToken:
		default:
			return map[authCredential]int64{}
		}
	}
	if _, behindProxy := w.deps.Identity.(identity.IAPIdentity); credential == authIAP && !behindProxy {
		// The worlds' own sign-in reads every kind of sign-in, so it is of no type the series names.
		credential = authNone
	}
	return map[authCredential]int64{credential: 1}
}

func (run *callerRun) observed(t *testing.T, w *callerWorld, mount callerMount, kind capturedCaller, before map[authCredential]int64) {
	t.Helper()
	if run.capture {
		return
	}
	want := w.observedAs(mount, kind)
	var moved map[authCredential]int64
	if mount.socket {
		// A socket's refusal reaches its client before the server counts it.
		moved = testwait.Until(t, "the series to observe the upgrade of "+mount.name()+" as "+kind.id, func() (map[authCredential]int64, bool) {
			moved := authMoved(before, authCounts(t, w.registry))
			return moved, len(moved) > 0
		})
	} else {
		moved = authMoved(before, authCounts(t, w.registry))
	}
	if !maps.Equal(moved, want) {
		run.fail(passObserved, "%s sent as %s was observed %v, want %v", mount.name(), kind.id, moved, want)
		return
	}
	run.count(passObserved, fmt.Sprintf("observed %v", want))
}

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
				return callerReply{}, false
			} else {
				run.count(passBase, "changed by "+decision)
			}
			return expected, true
		}
	}
	if got.reply() != want.reply() {
		run.fail(passBase, "%s answered %s, and the base answered %s", where, got.reply(), want.reply())
		return callerReply{}, false
	} else {
		run.count(passBase, "the base's answer")
	}
	return want.reply(), true
}

func (run *callerRun) baseOf(row callerAnswer) func(caller string) (callerAnswer, bool) {
	return func(caller string) (callerAnswer, bool) {
		answer, ok := run.want[callerRow{row.Pattern, row.Method, row.Hooks, row.IssueCreateScope, row.Projects, caller}]
		return answer, ok
	}
}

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

// TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmit and its parts, the tests callerParts lists,
// hold every mount to the answer the base gives each kind of caller. The mounts are read from the
// code (callerMounts): each row of the route table, the test hooks among them, and the two sockets.
// Each is sent its valid request (callerRequests) as each kind of caller (capturedCallers), on a
// server that mounts it: a test hook on one with the test hooks on, and every other mount on one
// with them off, and again on one whose world leaves its projects public; the two issue-create
// mounts and the outage join also on one with Deps.IssueCreateScope on.
//
// This test starts no server. It holds the parts to a partition of those sends
// (callerPartitionProblems), so that each row of testdata/caller_answers_base.json is one part's to
// answer, and the table to the callers, the command and the base commit this package names. The
// mounts no caller is answered below 400 on must be the ones callerUnadmitted names.
//
// Each part (compareCallerPart) sends its own mounts to a world of its own, in the table's order,
// since a write's answer and the order a later request finds it in decide what a caller after it
// is answered. Each pass is then a subtest of the part:
//
//   - (a) Each answer's status, code, WWW-Authenticate, Connection and Cache-Control, whether it
//     names the request's Idempotency-Key back and whether it names a personal token's expiry
//     (Dispatch-Token-Expires), must be its row's of the table, or, where a decision changes the
//     row, the answer the decision gives in its place (callerRuleCheck.decided); a mount or a
//     caller with no row fails, and so does a row of the part's mounts no answer was held to.
//   - (b), (c) and (d), on a tree whose routes declare who may call them, are
//     route_callers_db_test.go's (callerRuleChecks).
//   - (e) Each request must add to envoy_dispatch_auth_duration_seconds what its route's rule and its
//     caller's kind say (observedAs): one observation under the credential it presents, or none. The
//     rows of auth_series_test.go prove the label of an IAP assertion and of a header sign-in, which
//     these worlds' own sign-in does not get.
//
// With -capture-caller-answers this test alone runs. It writes the table from the answers it gets,
// and judges only the mounts no caller is answered below 400 on, which must be callerUnadmitted's
// for it to write the table. The table records the checkout's commit and the command; its answers
// are the base's only when the checkout's product code is. A capture has worlds of its own, which
// are not the parts': one of the reads and one of the writes for each server setting, and the
// deployment's writes, the most, dealt by their order to callerWriteLanes worlds. The parts deal
// those writes, on projects private and public, to a multiple of callerWriteLanes lanes, so that
// no two mounts share a world in a part that shared none when the table was captured.
func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmit(t *testing.T) {
	t.Parallel()
	began := time.Now()
	mounts := callerMounts(t)
	if !*captureCallerAnswers {
		holdCallerPartition(t, mounts)
		return
	}
	requests := callerRequests(t, mounts)
	run := &callerRun{capture: true}
	service, iap := newServiceTokenIssuer(t), newCallerIAP(t)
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
	if t.Failed() {
		return
	}
	t.Logf("%s", callerTally(run.got, mounts, time.Since(began)))
	if problems := callerUnadmittedProblems(run.got, mounts); len(problems) > 0 {
		t.Errorf("the table is not written: %s", strings.Join(problems, "\n"))
		return
	}
	callerTableOf(run.got).write(t)
}

var callerUnadmitted = map[string]string{
	"POST /api/v1/artifacts/{id}/restores": callerNoRestore,
	"POST /api/v2/artifacts/{id}/restores": callerNoRestore,
	"POST /api/v2/session-moves":           callerNoBoxSession,
	"POST /api/v2/session-moves/consume":   callerNoBoxSession,
	"POST /api/v2/session-moves/assign":    "an assignment reads the session's owner from the Envoy listener's registration of the session (sessionMoveRegistryOwner), which no world's listener serves",
}

const callerNoRestore = "no build of Dispatch restores a document yet: restoreArtifact answers 409 RESTORE_NOT_AVAILABLE once it has read the document"

const callerNoBoxSession = "a session move is reserved by a session's own box sign-in token alone, the reservation a consumption needs, and no caller of these worlds presents one"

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
