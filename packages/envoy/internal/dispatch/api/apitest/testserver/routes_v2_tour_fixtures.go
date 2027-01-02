//go:build testhooks

package testserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/checkins"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type RouteTour struct {
	Handler                     http.Handler
	Database                    *store.Store
	Docs                        *docs.Service
	Served                      *api.ServerForTest
	register                    RegisterServer
	Routes                      map[string]core.ApiRouteForTest
	Listener                    *apitest.FakeListener
	MoveRegistrations           *sync.Map
	AgentStream                 *agentstream.Memory
	Github                      *apitest.TourGitHub
	Secrets                     *apitest.TourSecretsBroker
	BrokerTokens                *ciphertokentest.StubBroker
	brokerAnswersMu             sync.Mutex
	brokerAnswers               map[string]ciphertoken.Introspection
	ServiceTokens               *apitest.ServiceTokenIssuer
	PersonToken, ScopelessToken string
	RewriteModel                *modeltest.Model
	Statements                  *apitest.StatementCounter
	Keys                        atomic.Int32
	commentIssue                apitest.TourIssue
	RouteRequests               *apitest.RouteRequests
	DocumentsDown               *atomic.Bool
	EventStore                  *SightEventStore
	Note                        func(state sidebyside.State)
	beside                      []core.ApiRouteForTest
}

func RoleHolderPublication[T any](t *testing.T, tour *RouteTour, issue apitest.TourIssue, holders []T) TourRequest {
	t.Helper()
	return TourRequest{
		Path: map[string]string{"key": issue.Key},
		Body: map[string]any{
			"holders": holders,
			"actor":   map[string]any{"kind": "session", "id": core.LegionDaemonSessionOfForTest(issue.Key)},
		},
		As: tour.ProvenDaemon(t, issue),
	}
}

func (tour *RouteTour) BrokerSays(token string, answer ciphertoken.Introspection) {
	tour.BrokerTokens.Says(token, answer)
	tour.brokerAnswersMu.Lock()
	defer tour.brokerAnswersMu.Unlock()
	if tour.brokerAnswers == nil {
		tour.brokerAnswers = make(map[string]ciphertoken.Introspection)
	}
	tour.brokerAnswers[token] = answer
}

func (tour *RouteTour) BrokerAnswer(token string) (ciphertoken.Introspection, bool) {
	tour.brokerAnswersMu.Lock()
	defer tour.brokerAnswersMu.Unlock()
	answer, told := tour.brokerAnswers[token]
	return answer, told
}

// WriterSession is the session that request acts as: the one its token proves, else the one its body names.
func (tour *RouteTour) WriterSession(request TourRequest) string {
	if answer, told := tour.BrokerAnswer(request.As.Token); told && answer.Session != "" {
		return answer.Session
	}
	var named struct {
		Actor model.Actor `json:"actor"`
	}
	if encoded, err := json.Marshal(request.Body); err != nil || json.Unmarshal(encoded, &named) != nil || named.Actor.Kind != "session" {
		return ""
	}
	return named.Actor.ID
}

type TourTables struct {
	all, sessions map[string]string
	proofs        map[apitest.DpopProof]bool
	owners        map[string]bool
}

func (tour *RouteTour) tables(t *testing.T) TourTables {
	t.Helper()
	return TourTables{
		all: apitest.DatabaseFingerprint(t, tour.Database), sessions: apitest.AgentSessionRows(t, tour.Database),
		proofs: apitest.DpopProofRows(t, tour.Database), owners: apitest.SessionOwnerRows(t, tour.Database),
	}
}

func (tour *RouteTour) TablesBeforeRefusal(t *testing.T) TourTables {
	t.Helper()
	AwaitBackgroundWrites(t, tour.Served)
	AwaitRelayAndOutboxIdle(t, tour.Database)
	if _, err := tour.Database.Pool.Exec(t.Context(), `update agent_tokens set last_used_at = now()`); err != nil {
		t.Fatalf("stamp the personal tokens' last use: %v", err)
	}
	return tour.tables(t)
}

func (before TourTables) HoldAfterRefusal(t *testing.T, tour *RouteTour, request TourRequest, sent *http.Request, what string) {
	t.Helper()
	AwaitBackgroundWrites(t, tour.Served)
	AwaitRelayAndOutboxIdle(t, tour.Database)
	after := tour.tables(t)
	apitest.AllowTheUseOf(tour.WriterSession(request), before.all, after.all, before.sessions, after.sessions)
	proof, carried := apitest.DpopProofOf(t, sent)
	for _, problem := range apitest.RefusedWriteProblems(before.all, after.all, before.proofs, after.proofs, before.owners, after.owners,
		proof, carried, tour.ExpectedTie(request.As.Token)) {
		t.Errorf("%s %s", what, problem)
	}
}

func (tour *RouteTour) ExpectedTie(token string) string {
	answer, told := tour.BrokerAnswer(token)
	if !told || answer.Person == "" || answer.ProjectScope == cipheroauth.ProjectScopeResults {
		return ""
	}
	return answer.Session + " " + answer.Person
}

func NewRouteTour(t *testing.T) *RouteTour {
	t.Helper()
	return newRouteTourOn(t, nil, nil)
}

// NewRouteTourOnStore serves the normal routes on a populated test store.
func NewRouteTourOnStore(t *testing.T, database *store.Store) *RouteTour {
	t.Helper()
	return newRouteTourOnStore(t, nil, nil, database)
}

func NewRouteTourServing(t *testing.T, register RegisterServer) *RouteTour {
	t.Helper()
	return newRouteTourOn(t, register, nil)
}

func NewRouteTourTracing(t *testing.T, queryTracer pgx.QueryTracer) *RouteTour {
	t.Helper()
	return newRouteTourOn(t, nil, queryTracer)
}

// NewRouteTourTimed is NewRouteTourServing with gates, which sees each request's access reads and
// the timer that is open on them.
func NewRouteTourTimed(t *testing.T, register RegisterServer, gates *GateReads) *RouteTour {
	t.Helper()
	return newRouteTourOn(t, register, gates)
}

func newRouteTourOn(t *testing.T, register RegisterServer, queryTracer pgx.QueryTracer) *RouteTour {
	t.Helper()
	return newRouteTourOnStore(t, register, queryTracer, nil)
}

func newRouteTourOnStore(t *testing.T, register RegisterServer, queryTracer pgx.QueryTracer, database *store.Store) *RouteTour {
	t.Helper()
	fakeURL, listener := NewFakeListener(t, nil, nil)
	moveRegistrations := &sync.Map{}
	listenerURL := TourDeliveryListener(t, fakeURL, moveRegistrations)
	github := &apitest.TourGitHub{Answers: map[string]http.HandlerFunc{}}
	githubURL := githubtest.Server(t, githubtest.Spec{Handle: github.Counted(github.Serve)})
	secrets := apitest.NewTourSecretsBroker(t)
	brokerTokens := ciphertokentest.NewStubBroker(t)
	pemText := apitest.FixtureAppPEM(t)
	stand := modeltest.New(t,
		modeltest.Rule{Contains: apitest.TourContentWriteInstructions, Reply: modeltest.Reply{Text: `{
			"body":"Which store keeps these records?",
			"options":[
				{"label":"Postgres","description":"The store Dispatch runs on."},
				{"label":"Files","description":"A directory beside it."}
			],"multiple":false,"kept":[]
		}`}},
		modeltest.Rule{Contains: apitest.RewriteMarker, Reply: modeltest.Reply{Text: `{"body":"Which way does the tour go?","options":[],"multiple":false}`}},
		modeltest.Rule{Contains: apitest.DefineMarker, Reply: modeltest.Reply{Text: `{"definitions":[{"words":"tour","meaning":"The way the tour goes.","links":[]}]}`}},
	)
	agentStream := agentstream.NewMemory()
	statements := &apitest.StatementCounter{}
	var tracer pgx.QueryTracer = statements
	if queryTracer != nil {
		tracer = multitracer.New(statements, queryTracer)
	}
	agentStream.SetInterrupt(apitest.InterruptTestSession, agentstream.Frame(`{"v":1,"outcome":"nothing_to_stop"}`))
	principals := &apitest.OnePrincipalIdentity{LoginField: apitest.TourPrincipalLogin, PrincipalField: apitest.TourPrincipal}
	serviceTokens := apitest.NewServiceTokenIssuer(t)
	requests := apitest.NewRouteRequests()
	documentsDown := &atomic.Bool{}
	eventStore := NewSightEventStore(t)
	handler, database, deps, served := NewRegisteredTestServer(t, TestServerOptions{
		Store: database,
		DocsTestOptions: apitest.DocsTestOptions{LeavesOwedSettlements: true, Persistence: func(database *store.Store) docs.VersionedStore {
			return apitest.SwitchedLoadStore{VersionedStore: docs.NewPgVersioned(database), Down: documentsDown}
		}},
		Register:                 register,
		TestHooks:                apitest.RouteTourTestHooks,
		DuplicateBound:           apitest.NearCopyVerdictBound(t),
		EnvoyURL:                 listenerURL,
		EnvoyTimeout:             apitest.PastTheRun,
		App:                      &auth.AppConfig{ClientID: apitest.TourOAuthClient, PEM: pemText},
		GithubAPIBase:            githubURL,
		GithubOAuth:              githuboauth.New(apitest.TourOAuthClient, "tour-oauth-secret", githubURL, githubURL),
		AgentSecretsURL:          secrets.Server.URL,
		BrokerTokens:             apitest.StubBrokerTokens(t, brokerTokens),
		Oidc:                     serviceTokens.Verifier(t),
		ProjectRepositoryReaders: []core.ServiceSubject{{Subject: apitest.ProjectRepositoryReader}},
		AccessAccounts:           []core.ServiceSubject{{Subject: apitest.TourAccessAccount}},
		SessionMoveConsumers:     []core.ServiceSubject{{Subject: apitest.SessionMoveWatch}},
		PrivacyStores:            PrivacyTestStores(),
		ExclusionRosterReaders:   map[string]string{apitest.TourExclusionProject: apitest.TourExclusionService, "NOROSTER": apitest.TourExclusionService},
		AgentStream:              &apitest.TourStopSource{Memory: agentStream},
		PodView:                  &apitest.FakePodReader{},
		RewriteDefine:            requestkit.NewRewriteDefine(core.RewriteDefineConfig{Model: apitest.StandInModel(stand.URL), Rules: reviewer.DefaultRules}),
		Identity:                 principals,
		Admins:                   []string{"alice"},
		Tracer:                   tracer,
		Metrics:                  metrics.New(),
		Telemetry:                eventStore.Reader(),
		CiStamps:                 StampedCIStamps{},
		PushPublicKey:            apitest.PushTestPublicKey,
		routeRequests:            requests,
		Files:                    filestest.NewMemory(),
		CheckInClock:             checkins.NewOffsetClock(clocktest.New(time.Now())),
	})
	principals.Header = apitest.HeaderIdentity(database)
	tour := &RouteTour{
		Handler: handler, Database: database, Docs: deps.Docs.(*docs.Service), Served: served, register: register, Routes: tourRouteIndex(served),
		Listener: listener, MoveRegistrations: moveRegistrations, Github: github, Secrets: secrets, BrokerTokens: brokerTokens,
		ServiceTokens:  serviceTokens,
		AgentStream:    agentStream,
		PersonToken:    PersonalTokenOwnedBy(t, database, "alice", model.ScopePerson),
		ScopelessToken: PersonalTokenOwnedBy(t, database, "alice"),
		RewriteModel:   stand,
		Statements:     statements,
		RouteRequests:  requests,
		DocumentsDown:  documentsDown,
		EventStore:     eventStore,
	}
	if _, err := database.Pool.Exec(t.Context(), `update agent_tokens set last_used_at = now() + make_interval(secs => $2) where owner = $1`, "alice", apitest.RunLeft(t).Seconds()); err != nil {
		t.Fatalf("set the last use of the tour's personal tokens: %v", err)
	}
	return tour
}

func tourRouteIndex(served *api.ServerForTest) map[string]core.ApiRouteForTest {
	routes := map[string]core.ApiRouteForTest{}
	for _, route := range ServedRoutes(served) {
		if Toured(route) {
			routes[route.Method+" "+route.Pattern] = route
		}
	}
	return routes
}

func (tour *RouteTour) RequireMounted(t *testing.T, method, pattern string) core.ApiRouteForTest {
	t.Helper()
	return tour.requireRoute(t, method+" /api/v2"+pattern)
}

func (tour *RouteTour) requireRoute(t *testing.T, name string) core.ApiRouteForTest {
	t.Helper()
	route, mounted := tour.Routes[name]
	if !mounted {
		t.Fatalf("the test calls %s, which is no route the tour walks: a route the server does not mount, "+
			"the second address of a row, a row of the INFRA-979 tree, or a test hook", name)
	}
	return route
}

func (tour *RouteTour) Project(t *testing.T) string {
	t.Helper()
	key := fmt.Sprintf("TOUR%d", tour.Keys.Add(1))
	if created := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": key, "name": key + " project",
	}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create project %s: %d %s", key, created.Code, created.Body.String())
	}
	return key
}

func (tour *RouteTour) Issue(t *testing.T) apitest.TourIssue {
	t.Helper()
	created := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v2/issues", map[string]string{
		"project": tour.Project(t), "title": "A toured issue", "spec": "# Spec\n\nA passage the tour reads.",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: %d %s", created.Code, created.Body.String())
	}
	issue := apitest.DecodeBody[apitest.TourIssue](t, created)
	AwaitSettled(t, tour.Database, issue.Document)
	return issue
}

// ShareCommentIssue keeps ordinary comment fixtures on one issue while each
// request still gets its own comment. The setups that change a spec use Issue.
func (tour *RouteTour) ShareCommentIssue(t *testing.T) {
	t.Helper()
	tour.commentIssue = tour.Issue(t)
}

func (tour *RouteTour) CommentIssue(t *testing.T) apitest.TourIssue {
	t.Helper()
	if tour.commentIssue.Key != "" {
		return tour.commentIssue
	}
	return tour.Issue(t)
}

func (tour *RouteTour) Ask(t *testing.T, issue apitest.TourIssue) string {
	t.Helper()
	created := apitest.SessionRequest(t, tour.Handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which way does the tour go?",
		"actor":    map[string]any{"kind": "session", "id": apitest.TourSession},
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create ask: %d %s", created.Code, created.Body.String())
	}
	return apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, created).ID
}

func (tour *RouteTour) Comment(t *testing.T, issue apitest.TourIssue) string {
	t.Helper()
	created := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "A toured comment.",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create comment: %d %s", created.Code, created.Body.String())
	}
	return apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, created).ID
}

func (tour *RouteTour) TargetedMessage(t *testing.T, issue apitest.TourIssue) string {
	t.Helper()
	created := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": "Is the tour green?", "target": "session:" + apitest.TourRecipient, "delivery": "btw",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("post targeted message: %d %s", created.Code, created.Body.String())
	}
	id := apitest.DecodeBody[model.Message](t, created).ID
	return id
}

func (tour *RouteTour) EventCount(t *testing.T, issue, eventType string) int {
	t.Helper()
	AwaitBackgroundWrites(t, tour.Served)
	var count int
	if err := tour.Database.Pool.QueryRow(t.Context(), `
		select count(*) from events where ($1 = '' or issue_key = $1) and ($2 = '' or type = $2)`,
		issue, eventType).Scan(&count); err != nil {
		t.Fatalf("count events: %v", err)
	}
	return count
}

func (tour *RouteTour) EventsBesideReceipts(t *testing.T) int {
	t.Helper()
	AwaitQuietDatabase(t, tour.Database, false)
	var count int
	if err := tour.Database.Pool.QueryRow(t.Context(), `
		select count(*) from events where type not in ('comment.delivery', 'message.delivery')
	`).Scan(&count); err != nil {
		t.Fatalf("count the events that are no delivery receipt: %v", err)
	}
	return count
}

type StampedCIStamps struct{}

func (StampedCIStamps) Stamp(context.Context, string, string, string, string) (core.CIStamp, bool, error) {
	return core.CIStamp{VerifiedRev: 7, VerifiedStream: 11}, true, nil
}

func StepWriteOf(issue apitest.TourIssue, run string, body map[string]any) TourRequest {
	body["actor"] = map[string]any{"kind": "session", "id": core.LegionDaemonSessionOfForTest(issue.Key)}
	return TourRequest{
		Path: map[string]string{"key": issue.Key, "id": run},
		Body: body,
		As:   TourBearer("agent-token"),
	}
}

// ProvenStepWriteOf is StepWriteOf sent by the issue's daemon on a broker token that proves it.
func (tour *RouteTour) ProvenStepWriteOf(t *testing.T, issue apitest.TourIssue, run string, body map[string]any) TourRequest {
	t.Helper()
	request := StepWriteOf(issue, run, body)
	request.As = tour.ProvenDaemon(t, issue)
	return request
}

// ProvenDaemon is the issue's project daemon, legion-daemon:<P>, on a broker token that proves it.
func (tour *RouteTour) ProvenDaemon(t *testing.T, issue apitest.TourIssue) TourCaller {
	t.Helper()
	caller := NewBrokerCaller(t)
	token := "tour-daemon-" + uuid.NewString()
	tour.BrokerSays(token, LiveDaemonTokenOf(caller.Jkt, tour.ProjectOf(t, issue)))
	return TourCaller{Token: token, Broker: caller}
}

// StepHandler serves the tour and sends each daemon record as a proven daemon.
func (tour *RouteTour) StepHandler(t *testing.T) *DaemonStepHandler {
	t.Helper()
	return &DaemonStepHandler{Handler: tour.Handler, Broker: tour.BrokerTokens, Caller: NewBrokerCaller(t)}
}

func (tour *RouteTour) WriteStep(t *testing.T, issue apitest.TourIssue, run string, body map[string]any) model.StepRecord {
	t.Helper()
	written := tour.Send(t, tour.StepRoute(t, TourStep{Method: http.MethodPut, Pattern: "/issues/{key}/steps/{id}"}),
		tour.ProvenStepWriteOf(t, issue, run, body), "")
	if written.Code != http.StatusOK {
		t.Fatalf("write step %s of %s: %d %s", run, issue.Key, written.Code, written.Body.String())
	}
	return apitest.DecodeBody[model.StepRecord](t, written)
}

func (tour *RouteTour) WritePlan(t *testing.T, issue apitest.TourIssue, plan string, body map[string]any) model.PlanRecord {
	t.Helper()
	written := tour.Send(t, tour.StepRoute(t, TourStep{Method: http.MethodPut, Pattern: "/issues/{key}/plans/{id}"}),
		tour.ProvenStepWriteOf(t, issue, plan, body), "")
	if written.Code != http.StatusOK {
		t.Fatalf("write plan %s of %s: %d %s", plan, issue.Key, written.Code, written.Body.String())
	}
	return apitest.DecodeBody[model.PlanRecord](t, written)
}

func TourDeliveryListener(t *testing.T, upstream string, moveRegistrations *sync.Map) string {
	t.Helper()
	target, err := url.Parse(upstream)
	if err != nil {
		t.Fatalf("read the fake listener's URL: %v", err)
	}
	forward := httputil.NewSingleHostReverseProxy(target)
	recipients := `[{"session_id":"` + apitest.TourRecipient + `","title":"tour recipient","dir":"/w/tour","machine_id":"m1",` +
		`"roles":[],"capabilities":["aside","btw","steer"]},{"session_id":"` + apitest.SightHiddenSession + `","title":"` + SightHiddenSessionTitle +
		`","dir":"` + SightHiddenSessionFolder + `","machine_id":"` + SightHiddenSessionMachine + `","roles":[],"capabilities":["aside","btw","steer"]},{"session_id":"` + SightHiddenAgentSession +
		`","title":"` + SightHiddenAgentTitle + `","dir":"` + SightHiddenAgentFolder + `","machine_id":"` + SightHiddenAgentMachine + `","roles":[],"capabilities":["aside","btw","steer"]}]`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Query().Get("view") == "live-move-registration":
			registration, live := moveRegistrations.Load(strings.TrimPrefix(r.URL.Path, "/v1/registry/"))
			if !live {
				http.NotFound(w, r)
				return
			}
			core.WriteJSON(w, http.StatusOK, registration)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
			apitest.WriteSessionRecord(t, w, recipients, strings.TrimPrefix(r.URL.Path, "/v1/registry/"))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var sent struct {
				TargetSession string `json:"target_session"`
			}
			reached := apitest.TourRecipient
			if err := json.NewDecoder(r.Body).Decode(&sent); err == nil && slices.Contains([]string{apitest.SightHiddenSession, SightHiddenAgentSession}, sent.TargetSession) {
				reached = sent.TargetSession
			}
			core.WriteJSON(w, http.StatusOK, map[string]string{"event_id": "tour-envelope-" + uuid.NewString(), "recipient": reached})
		default:
			forward.ServeHTTP(w, r)
		}
	}))
	testcleanup.Add(t, server.Close)
	return server.URL
}

func (tour *RouteTour) ArchitectureRepo(t *testing.T) string {
	t.Helper()
	repo := fmt.Sprintf("tour/arch-%d", tour.Keys.Add(1))
	answerJSON := func(status int, body any) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			if err := json.NewEncoder(w).Encode(body); err != nil {
				t.Errorf("encode GitHub's answer: %v", err)
			}
		}
	}
	tour.Github.Answer(http.MethodGet, "/repos/"+repo+"/installation", answerJSON(http.StatusOK, map[string]any{
		"id": apitest.TourInstallation, "app_slug": "dispatch-tour", "permissions": map[string]string{"contents": "read"},
	}))
	tour.Github.Answer(http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", apitest.TourInstallation),
		answerJSON(http.StatusCreated, map[string]any{"token": "ghs_tour", "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339)}))
	tour.Github.Answer(http.MethodGet, "/repos/"+repo, answerJSON(http.StatusOK, map[string]any{"default_branch": "main"}))
	tour.Github.Answer(http.MethodGet, "/repos/"+repo+"/git/ref/heads/main", answerJSON(http.StatusOK, map[string]any{
		"ref": "refs/heads/main", "object": map[string]string{"sha": apitest.ShaOne, "type": "commit"},
	}))
	return repo
}

func OutageByItsDaemon(t *testing.T, tour *RouteTour, key string, body map[string]any) TourRequest {
	t.Helper()
	caller := NewBrokerCaller(t)
	token := "a-tour-outage-daemon-token-" + key + "-" + caller.Jkt
	answer := LiveDaemonTokenOf(caller.Jkt, key)
	tour.BrokerSays(token, answer)
	return TourRequest{
		Path: map[string]string{"key": key},
		Body: body,
		As:   TourCaller{Token: token, Broker: caller},
	}
}
