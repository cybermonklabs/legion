//go:build testhooks

package callerfixture

import (
	"bytes"
	"cmp"
	"encoding/json"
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

	gws "github.com/gorilla/websocket"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/identity"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/cipheroauth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken/ciphertokentest"
)

const (
	callerReaderSession   = "ses_caller_reader01"
	callerCutSession      = "ses_caller_cut0001"
	callerApproverSession = "ses_caller_approve1"
	CallerMachineSession  = "ses_caller_machine1"
	CallerJobSession      = "ses_caller_job00001"
	CallerAccountSession  = "ses_caller_account1"
	callerCreatorSession  = "ses_caller_creator1"
	callerPodSession      = "ses_caller_pod0001"
	callerOutsiderPod     = "ses_caller_podout1"
	callerElsewherePod    = "ses_caller_podels1"
	CallerElsewhere       = "ses_caller_named01"
)

const callerResultsRepo = apitest.SpecResultsRepository

var CallerResultsSession = fmt.Sprintf("ci-run:%s#%d", callerResultsRepo, apitest.SpecResultsCheckRun)

var callerUnkeyedMounts = []string{"POST /api/v1/comments/{id}/reply", "POST /api/v1/messages/{id}/reply", "POST /api/v1/messages/{id}/deliveries/{attempt}/accept"}

var CallerIssueCreateMounts = []string{"POST /api/v1/issues", "POST /api/v2/issues"}

var callerPersonDecisionMounts = []string{"POST /api/v1/asks/{id}/answer", "POST /api/v1/asks/{id}/decline", "PUT /api/v1/asks/{id}/asked-of"}

type CallerSend struct {
	Method, Target string
	Body           any
	Raw            []byte
	ContentType    string
	Header         http.Header
	BearerActor    bool
	At             *MountedCase
}

func (s CallerSend) WithBearerActor(session string) CallerSend {
	body, isMap := s.Body.(map[string]any)
	if !s.BearerActor || s.Raw != nil || !isMap || body["actor"] != nil {
		return s
	}
	named := maps.Clone(body)
	named["actor"] = map[string]any{"kind": "session", "id": session}
	s.Body = named
	return s
}

func (s CallerSend) Request(t *testing.T, authorization, dpop string) *http.Request {
	t.Helper()
	s = s.AtItsCase(t)
	payload, contentType := s.Raw, s.ContentType
	if s.Raw == nil && s.Body != nil {
		encoded, err := json.Marshal(s.Body)
		if err != nil {
			t.Fatalf("encode the body of %s %s: %v", s.Method, s.Target, err)
		}
		payload, contentType = encoded, "application/json"
	}
	var body io.Reader
	if payload != nil {
		body = bytes.NewReader(payload)
	}
	request := httptest.NewRequest(s.Method, s.Target, body)
	request.RemoteAddr = apitest.BrokerTestAddress
	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}
	if authorization != "" {
		request.Header.Set("Authorization", authorization)
	}
	if dpop != "" {
		request.Header.Set("DPoP", dpop)
	}
	for name, values := range s.Header {
		for _, value := range values {
			request.Header.Add(name, value)
		}
	}
	return request
}

type CapturedCaller struct {
	Id, What   string
	Credential core.AuthCredentialForTest
	Only       []string
	Present    func(t *testing.T, w *CallerWorld, send CallerSend, target CallerTarget) *http.Request
}

var CapturedCallers = sync.OnceValue(func() []CapturedCaller {
	return []CapturedCaller{
		{Id: "none", Credential: core.AuthNoneForTest, What: "no credential",
			Present: func(t *testing.T, _ *CallerWorld, send CallerSend, _ CallerTarget) *http.Request {
				return send.Request(t, "", "")
			}},
		{Id: "none-unkeyed", Credential: core.AuthNoneForTest, What: "no credential and no Idempotency-Key", Only: callerUnkeyedMounts,
			Present: func(t *testing.T, _ *CallerWorld, send CallerSend, _ CallerTarget) *http.Request {
				request := send.Request(t, "", "")
				request.Header.Del(contracts.IdempotencyKeyHeader)
				return request
			}},
		{Id: "cookie", Credential: core.AuthCookieForTest, What: "alice's sign-in cookie", Present: callerCookie("alice")},
		{Id: "cookie-changed-login", Credential: core.AuthCookieForTest, What: "alice's sign-in cookie, sending the Dispatch-Login " + CallerOutsider + ": a press another person made, " +
			"retried after alice signed in in that tab",
			Present: callerPressed(callerCookie("alice"), CallerOutsider)},
		{Id: "iap", Credential: core.AuthIAPForTest, What: "alice's assertion behind the Identity-Aware Proxy, which names her " + callerIAPEmail + ", and no cookie",
			Present: func(t *testing.T, w *CallerWorld, send CallerSend, _ CallerTarget) *http.Request {
				request := send.Request(t, "", "")
				request.Header.Set(identity.IAPAssertionHeader, w.iapAssertion)
				return request
			}},
		{Id: "shared", Credential: core.AuthSharedTokenForTest, What: "the deployment's shared token", Present: CallerPresentsBearer(func(*testing.T, *CallerWorld, CallerTarget) string { return "agent-token" })},
		{Id: "personal-person", Credential: core.AuthPersonalTokenForTest, What: "alice's personal token that holds person; a personal token lists no project",
			Present: CallerPresentsBearer(func(t *testing.T, w *CallerWorld, _ CallerTarget) string {
				return w.PersonalToken(t, model.ScopePerson)
			})},
		{Id: "personal-person-login", Credential: core.AuthPersonalTokenForTest, What: "the same personal token, sending the Dispatch-Login alice, its owner: a write that names who pressed it runs only for that person, at a browser or as the owner of a personal token that holds person",
			Present: callerPressed(CallerPresentsBearer(func(t *testing.T, w *CallerWorld, _ CallerTarget) string {
				return w.PersonalToken(t, model.ScopePerson)
			}), "alice")},
		{Id: "personal-noscope", Credential: core.AuthPersonalTokenForTest, What: "alice's personal token that holds no scope",
			Present: CallerPresentsBearer(func(t *testing.T, w *CallerWorld, _ CallerTarget) string {
				return w.PersonalToken(t)
			})},
		{Id: "personal-person-approve", Credential: core.AuthPersonalTokenForTest, What: "alice's personal token that holds person and approve",
			Present: CallerPresentsBearer(func(t *testing.T, w *CallerWorld, _ CallerTarget) string {
				return w.PersonalToken(t, model.ScopePerson, model.ScopeApprove)
			})},
		{Id: "session-own", Credential: core.AuthBrokerTokenForTest, What: "the broker token of the session the request names: the {session_id} of its path, else the session its body names " +
			"as its writer, else the one session every request of its world is made for; acting for alice, under the project scope person listing " +
			"the request's projects on a route that needs the person scope, and named for the request's one project elsewhere",
			Present: CallerBrokered(func(_ *testing.T, w *CallerWorld, target CallerTarget) string {
				return w.SessionCaller(cmp.Or(target.Session, w.Session), target)
			})},
		{Id: "session-other", Credential: core.AuthBrokerTokenForTest, What: "the broker token of " + CallerOtherSession + ", a session no request names, in session-own's shape",
			Present: CallerBrokered(func(_ *testing.T, w *CallerWorld, target CallerTarget) string {
				return w.SessionCaller(CallerOtherSession, target)
			})},
		{Id: "session-none", Credential: core.AuthBrokerTokenForTest, What: "a live broker token that names no session: a machine login's own access token",
			Present: CallerBrokered(func(_ *testing.T, w *CallerWorld, _ CallerTarget) string {
				return w.Says(apitest.MachineLoginToken(w.Key.Jkt))
			})},
		{Id: "service-only", Credential: core.AuthBrokerTokenForTest, What: "the broker token of " + CallerMachineSession + ", a machine nobody has signed in on: it names the session and the service " +
			apitest.BrokerTestService + ", no person and no project, under the project scope person (serviceOnlyToken)",
			Present: callerServiceOnly},
		{Id: "service-only-login", Credential: core.AuthBrokerTokenForTest, What: "the same broker token, sending the Dispatch-Login alice: a press alice made, sent from a machine nobody has signed in on",
			Present: callerPressed(callerServiceOnly, "alice")},
		{Id: "job", Credential: core.AuthBrokerTokenForTest, What: "a job's broker token of " + CallerJobSession + ": it names the job's identity " + apitest.BrokerTestJob + " as its service, " +
			"no person and no OAuth scope, under the project scope named for the request's one project (liveJobNamedToken)",
			Present: CallerBrokered(func(_ *testing.T, w *CallerWorld, target CallerTarget) string {
				answer := apitest.LiveJobNamedToken(w.Key.Jkt)
				answer.Session, answer.Projects, answer.ExpiresAt = CallerJobSession, []string{target.Project}, time.Now().Add(apitest.PastTheRun).Unix()
				return w.Says(answer)
			})},
		{Id: "account-entry", Credential: core.AuthBrokerTokenForTest, What: "the broker token of " + CallerAccountSession + " minted from an account entry that names no person and no project: " +
			"it names the account " + apitest.BrokerTestAccount + " as its service, under the project scope named (personlessAccountToken)",
			Present: CallerBrokered(func(_ *testing.T, w *CallerWorld, _ CallerTarget) string {
				answer := apitest.PersonlessAccountToken(w.Key.Jkt)
				answer.Session, answer.ExpiresAt = CallerAccountSession, time.Now().Add(apitest.PastTheRun).Unix()
				return w.Says(answer)
			})},
		{Id: "read-only", Credential: core.AuthBrokerTokenForTest, What: "a read-only broker token with no cut: a machine login's token narrowed to reading, acting for alice and listing the request's projects",
			Present: CallerBrokered(func(t *testing.T, w *CallerWorld, target CallerTarget) string {
				answer := callerNarrowed(t, w, "machine-login")
				answer.Session, answer.Person, answer.Projects = callerReaderSession, "alice", target.Projects
				return w.Says(answer)
			})},
		{Id: "read-only-cut", Credential: core.AuthBrokerTokenForTest, What: "the same read-only broker token with a cut: the database's clock once its world was made, after every row its seed made",
			Present: CallerBrokered(func(t *testing.T, w *CallerWorld, target CallerTarget) string {
				answer := callerNarrowed(t, w, "machine-login-with-a-cut")
				answer.Session, answer.Person, answer.Projects, answer.AsOf = callerCutSession, "alice", target.Projects, w.Cut
				return w.Says(answer)
			})},
		{Id: "results", Credential: core.AuthBrokerTokenForTest, What: "a CI job's results token for the request's project, of a run on " + callerResultsRepo,
			Present: CallerBrokered(func(_ *testing.T, w *CallerWorld, target CallerTarget) string {
				workflowRef := callerResultsRepo + "/" + apitest.SpecResultsWorkflowPath + "@refs/heads/main"
				return w.Says(ciphertoken.Introspection{
					Active: true, Session: CallerResultsSession, Person: "alice",
					ProjectScope: cipheroauth.ProjectScopeResults, Projects: []string{target.Project},
					Scope: cipheroauth.ScopeResults, ExpiresAt: time.Now().Add(apitest.PastTheRun).Unix(),
					ClientID: cipheroauth.ExchangeClientID, Thumbprint: w.Key.Jkt,
					CI: &cipheroauth.CIRun{
						Repository: callerResultsRepo, WorkflowRef: workflowRef, Ref: "refs/heads/main", SHA: apitest.SpecResultsCommit,
						JobWorkflowSHA: apitest.SpecResultsCommit, EventName: "push", RunID: "42", RunAttempt: "1",
						RunnerEnvironment: "github-hosted", CheckRunID: fmt.Sprint(apitest.SpecResultsCheckRun),
					},
				})
			})},
		{Id: "approve-only", Credential: core.AuthBrokerTokenForTest, What: "alice's approve-only broker token, which lists no project by its shape",
			Present: CallerBrokered(func(_ *testing.T, w *CallerWorld, _ CallerTarget) string {
				answer := apitest.ApproveOnlyAnswer(w.Key.Jkt)
				answer.Session, answer.Person, answer.ExpiresAt = callerApproverSession, "alice", time.Now().Add(apitest.PastTheRun).Unix()
				return w.Says(answer)
			})},
		{Id: "daemon-other", Credential: core.AuthBrokerTokenForTest, What: "the broker token of another project's Legion daemon: session " + core.LegionDaemonSessionPrefixForTest + CallerOtherProject +
			", legion-status, acting for alice, named scope [" + CallerOtherProject + "]",
			Present: CallerBrokered(func(_ *testing.T, w *CallerWorld, _ CallerTarget) string {
				return w.SessionToken(core.LegionDaemonSessionPrefixForTest+CallerOtherProject, cipheroauth.ScopeLegionStatus, []string{CallerOtherProject})
			})},
		{Id: "service-account-listed", Credential: core.AuthServiceTokenForTest, What: "a verified service-account token whose subject Deps.ProjectRepositoryReaders, Deps.AccessAccounts and Deps.SessionMoveConsumers list, which names a service and no person",
			Present: CallerPresentsBearer(func(_ *testing.T, w *CallerWorld, _ CallerTarget) string { return w.ServiceListed })},
		{Id: "service-account-unlisted", Credential: core.AuthServiceTokenForTest, What: "a verified service-account token whose subject Deps.ProjectRepositoryReaders, Deps.AccessAccounts and Deps.SessionMoveConsumers do not list",
			Present: CallerPresentsBearer(func(_ *testing.T, w *CallerWorld, _ CallerTarget) string { return w.serviceUnlisted })},
		{Id: "roster-reader", Credential: core.AuthBrokerTokenForTest, What: "the read-only broker token of " + callerRosterService + ", the service Deps.ExclusionRosterReaders lists for " +
			apitest.DriveProject + ": it names that service as its session and its service, no person, under the project scope none",
			Only: []string{http.MethodGet + " /api/v2/projects/{key}/exclusion-roster"},
			Present: CallerBrokered(func(_ *testing.T, w *CallerWorld, _ CallerTarget) string {
				answer := apitest.ReadOnlyToken(w.Key.Jkt)
				answer.Session, answer.Service, answer.ExpiresAt = callerRosterService, callerRosterService, time.Now().Add(apitest.PastTheRun).Unix()
				return w.Says(answer)
			})},
		{Id: "restricted", Credential: core.AuthCookieForTest, What: "the sign-in cookie of " + CallerRestricted + ", a restricted member whom only " + CallerOtherProject + "'s list names",
			Present: callerCookie(CallerRestricted)},
		{Id: "outsider", Credential: core.AuthCookieForTest, What: "the sign-in cookie of " + CallerOutsider + ", a full member whom no list names, who does not see the private projects the request's rows are in",
			Present: callerCookie(CallerOutsider)},
		{Id: "issue-creator", Credential: core.AuthBrokerTokenForTest, What: "the broker token of " + callerCreatorSession + ", a marked project controller's: acting for alice, named for " + CallerOtherProject +
			" alone and holding issue-create, while the body names the request's project",
			Only: CallerIssueCreateMounts,
			Present: CallerBrokered(func(_ *testing.T, w *CallerWorld, _ CallerTarget) string {
				return w.SessionToken(callerCreatorSession, model.ScopeIssueCreate, []string{CallerOtherProject})
			})},
		{Id: "person-pod", Credential: core.AuthBrokerTokenForTest, What: "the broker token of " + callerPodSession + ", the session of a person's pod: acting for alice under the project " +
			"scope person, listing the request's projects, and minted for her pod (PersonPod), so it holds person and is not her",
			Only: callerPersonDecisionMounts,
			Present: CallerBrokered(func(_ *testing.T, w *CallerWorld, target CallerTarget) string {
				return w.PersonSessionToken(callerPodSession, "alice", target.Projects, true)
			})},
		{Id: "person-pod-hidden", Credential: core.AuthBrokerTokenForTest, What: "the broker token of " + callerOutsiderPod + ", the session of " + CallerOutsider + "'s pod, in person-pod's " +
			"shape: the person it acts for does not see the private projects the request's rows are in",
			Only: callerPersonDecisionMounts,
			Present: CallerBrokered(func(_ *testing.T, w *CallerWorld, target CallerTarget) string {
				return w.PersonSessionToken(callerOutsiderPod, CallerOutsider, target.Projects, true)
			})},
		{Id: "person-pod-elsewhere", Credential: core.AuthBrokerTokenForTest, What: "the broker token of " + callerElsewherePod + ", alice's pod's session, in person-pod's shape " +
			"but listing " + CallerOtherProject + " alone, another project than the request's",
			Only: callerPersonDecisionMounts,
			Present: CallerBrokered(func(_ *testing.T, w *CallerWorld, _ CallerTarget) string {
				return w.PersonSessionToken(callerElsewherePod, "alice", []string{CallerOtherProject}, true)
			})},
		{Id: "person-elsewhere", Credential: core.AuthBrokerTokenForTest, What: "the broker token of " + CallerElsewhere + ", acting for alice under the project scope person and listing " +
			CallerOtherProject + " alone: it holds person and names another project than the request's, sent on the Legion daemons' writes",
			Only: slices.Concat(CallerDaemonMounts, CallerIssuePlanMounts),
			Present: CallerBrokered(func(_ *testing.T, w *CallerWorld, _ CallerTarget) string {
				return w.PersonSessionToken(CallerElsewhere, "alice", []string{CallerOtherProject}, false)
			})},
		{Id: "daemon", Credential: core.AuthBrokerTokenForTest, What: "the broker token of the Legion daemon of the request's project: session " + core.LegionDaemonSessionPrefixForTest +
			"<project>, legion-status, acting for alice, named scope [<project>]",
			Present: CallerBrokered(func(_ *testing.T, w *CallerWorld, target CallerTarget) string {
				return w.SessionToken(core.LegionDaemonSessionPrefixForTest+target.Project, cipheroauth.ScopeLegionStatus, []string{target.Project})
			})},
	}
})

var callerServiceOnly = CallerBrokered(func(_ *testing.T, w *CallerWorld, _ CallerTarget) string {
	answer := apitest.ServiceOnlyToken(w.Key.Jkt)
	answer.Session, answer.ExpiresAt = CallerMachineSession, time.Now().Add(apitest.PastTheRun).Unix()
	return w.Says(answer)
})

func callerCookie(login string) func(*testing.T, *CallerWorld, CallerSend, CallerTarget) *http.Request {
	return func(t *testing.T, w *CallerWorld, send CallerSend, _ CallerTarget) *http.Request {
		request := send.Request(t, "", "")
		request.AddCookie(w.cookies[login])
		return request
	}
}

func callerPressed(present func(*testing.T, *CallerWorld, CallerSend, CallerTarget) *http.Request, pressed string) func(*testing.T, *CallerWorld, CallerSend, CallerTarget) *http.Request {
	return func(t *testing.T, w *CallerWorld, send CallerSend, target CallerTarget) *http.Request {
		request := present(t, w, send, target)
		request.Header.Set(contracts.DispatchLoginHeader, pressed)
		return request
	}
}

func CallerPresentsBearer(token func(*testing.T, *CallerWorld, CallerTarget) string) func(*testing.T, *CallerWorld, CallerSend, CallerTarget) *http.Request {
	return func(t *testing.T, w *CallerWorld, send CallerSend, target CallerTarget) *http.Request {
		return send.WithBearerActor(w.Session).Request(t, "Bearer "+token(t, w, target), "")
	}
}

func CallerBrokered(token func(*testing.T, *CallerWorld, CallerTarget) string) func(*testing.T, *CallerWorld, CallerSend, CallerTarget) *http.Request {
	return func(t *testing.T, w *CallerWorld, send CallerSend, target CallerTarget) *http.Request {
		return w.Brokered(t, send, token(t, w, target))
	}
}

func callerNarrowed(t *testing.T, w *CallerWorld, kind string) ciphertoken.Introspection {
	t.Helper()
	answer, ok := ciphertokentest.NarrowedAnswers(t, w.Key.Jkt, callerReaderSession, time.Now().Add(apitest.PastTheRun).Unix())[kind]
	if !ok || (kind == "machine-login-with-a-cut") != (answer.AsOf != "") {
		t.Fatalf("the golden narrowed answers hold no %s answer of the shape this caller needs: %+v", kind, answer)
	}
	return answer
}

func (mount CallerMount) Writes() bool {
	return !mount.Socket && (mount.Method != http.MethodGet || mount.Route.Read.Writes != routing.ReadWritesNothing)
}

func (mount CallerMount) Alone() bool {
	// What a write leaves behind, such as a session's tie to a person, its place in a project or a
	// project's fence, decides what the callers of another mount are answered. So does a session's own
	// read, which makes the session known, for the reads that name one. In a shared world, a route that
	// comes or goes would give the others new neighbours.
	return mount.Method != http.MethodGet || strings.Contains(mount.Pattern, "/{session_id}")
}

func (mount CallerMount) needsPerson() bool {
	return !mount.Socket && slices.Contains(api.RouteIndexEntriesForTest([]core.ApiRouteForTest{mount.Route})[0].Scopes, model.ScopePerson)
}

func (mount CallerMount) SessionOf(target string) string {
	path, _, _ := strings.Cut(target, "?")
	values := strings.Split(path, "/")
	for at, segment := range strings.Split(mount.Pattern, "/") {
		if segment == "{session_id}" && at < len(values) {
			if session, err := url.PathUnescape(values[at]); err == nil {
				return session
			}
		}
	}
	return ""
}

func (mount CallerMount) PathValue(target, wildcard string) string {
	return mount.PathValues(target)[strings.Trim(wildcard, "{}")]
}

func (mount CallerMount) PathValues(target string) map[string]string {
	path, _, _ := strings.Cut(target, "?")
	values := strings.Split(path, "/")
	named := map[string]string{}
	for at, segment := range strings.Split(mount.Pattern, "/") {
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

type CallerBuilt struct {
	Send    CallerSend
	Target  CallerTarget
	SentKey string
}

func (w *CallerWorld) Send(t *testing.T, mount CallerMount, request *http.Request) CallerReply {
	t.Helper()
	reply, _ := w.SendForBody(t, mount, request)
	return reply
}

type WalkedAnswer struct {
	Status            int
	ContentType, Text string
}

func (w *CallerWorld) SendForBody(t *testing.T, mount CallerMount, request *http.Request) (CallerReply, WalkedAnswer) {
	t.Helper()
	sent, key := request.Method+" "+request.URL.RequestURI(), request.Header.Get(contracts.IdempotencyKeyHeader)
	if !mount.Socket {
		response := httptest.NewRecorder()
		w.Handler.ServeHTTP(response, request)
		header := response.Result().Header
		body := WalkedAnswer{Status: response.Code, ContentType: header.Get("Content-Type"), Text: response.Body.String()}
		return CallerReplyOf(t, sent, response.Code, header, response.Body, key), body
	}
	conn, response, err := apitest.DialLive(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(w.listener.URL, "http")+request.URL.RequestURI(), request.Header)
	if conn != nil {
		_ = conn.Close()
	}
	if response == nil {
		t.Fatalf("the upgrade of %s got no answer: %v", mount.Name(), err)
	}
	testwait.Receive(t, "the handler of "+mount.Name()+" to return", w.upgradeDone)
	if w.SocketServed != nil {
		w.SocketServed(t)
	}
	return CallerReplyOf(t, sent, response.StatusCode, response.Header, response.Body, key), WalkedAnswer{}
}
