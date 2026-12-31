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
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type RouteTour struct {
	fixtureNearCopy             bool
	fixtureNearCopyRuns         atomic.Int64
	fixtureNearCopyFast         atomic.Int64
	fixtureSeedPending          atomic.Int64
	Handler                     http.Handler
	Database                    *store.Store
	Served                      *api.ServerForTest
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
	RouteRequests               *apitest.RouteRequests
}

func RoleHolderPublication[T any](issue apitest.TourIssue, holders []T) TourRequest {
	return TourRequest{
		Path: map[string]string{"key": issue.Key},
		Body: map[string]any{
			"holders": holders,
			"actor":   map[string]any{"kind": "session", "id": core.LegionDaemonSessionOfForTest(issue.Key)},
		},
		As: TourBearer("agent-token"),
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

func (tour *RouteTour) ExpectedTie(token string) string {
	answer, told := tour.BrokerAnswer(token)
	if !told || answer.Person == "" || answer.ProjectScope == ciphertoken.ProjectScopeResults {
		return ""
	}
	return answer.Session + " " + answer.Person
}

func NewRouteTour(t *testing.T) *RouteTour {
	t.Helper()
	return newRouteTourOn(t, nil, nil, nil)
}

func NewRouteTourServing(t *testing.T, register RegisterServer) *RouteTour {
	t.Helper()
	return newRouteTourOn(t, register, nil, nil)
}

func NewRouteTourTracing(t *testing.T, queryTracer pgx.QueryTracer) *RouteTour {
	t.Helper()
	return newRouteTourOn(t, nil, queryTracer, nil)
}

// NewRouteTourTimed is NewRouteTourServing with gates, which sees each request's access reads and
// the timer that is open on them.
func NewRouteTourTimed(t *testing.T, register RegisterServer, gates *GateReads) *RouteTour {
	t.Helper()
	return newRouteTourOn(t, register, gates, nil)
}

func NewRouteTourServingWithGenericPlans(t *testing.T, register RegisterServer, queryTracer pgx.QueryTracer) *RouteTour {
	t.Helper()
	tour := newRouteTourOn(t, register, queryTracer, map[string]string{"plan_cache_mode": "force_generic_plan"})
	tour.fixtureNearCopy = true
	t.Cleanup(func() {
		t.Logf("TOUR_NEAR_COPY %s runs=%d empty=%d", t.Name(), tour.fixtureNearCopyRuns.Load(), tour.fixtureNearCopyFast.Load())
		t.Logf("TOUR_VERSIONED_SEED %s pending=%d", t.Name(), tour.fixtureSeedPending.Load())
	})
	return tour
}

func newRouteTourOn(t *testing.T, register RegisterServer, queryTracer pgx.QueryTracer, runtimeParams map[string]string) *RouteTour {
	t.Helper()
	fakeURL, listener := NewFakeListener(t, nil, nil)
	moveRegistrations := &sync.Map{}
	listenerURL := TourDeliveryListener(t, fakeURL, moveRegistrations)
	github := &apitest.TourGitHub{Answers: map[string]http.HandlerFunc{}}
	githubURL := githubtest.Server(t, githubtest.Spec{Handle: github.Serve})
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
	handler, database, _, served := NewRegisteredTestServer(t, TestServerOptions{
		Register:                 register,
		TestHooks:                apitest.RouteTourTestHooks,
		EnvoyURL:                 listenerURL,
		App:                      &auth.AppConfig{ClientID: "Iv1.tour", PEM: pemText},
		GithubAPIBase:            githubURL,
		AgentSecretsURL:          secrets.Server.URL,
		BrokerTokens:             apitest.StubBrokerTokens(t, brokerTokens),
		Oidc:                     serviceTokens.Verifier(t),
		ProjectRepositoryReaders: []core.ServiceSubject{{Subject: apitest.ProjectRepositoryReader}},
		AccessAccounts:           []core.ServiceSubject{{Subject: apitest.TourAccessAccount}},
		SessionMoveConsumers:     []core.ServiceSubject{{Subject: apitest.SessionMoveWatch}},
		PrivacyStores:            PrivacyTestStores(),
		ExclusionRosterReaders:   map[string]string{apitest.TourExclusionProject: apitest.TourExclusionService, "NOROSTER": apitest.TourExclusionService},
		AgentStream:              agentStream,
		PodView:                  &apitest.FakePodReader{},
		RewriteDefine:            api.NewRewriteDefine(core.RewriteDefineConfig{Model: apitest.StandInModel(stand.URL), Rules: reviewer.DefaultRules}),
		DashboardAssets:          HoldingSourceMap(apitest.TourSourceMap),
		Identity:                 principals,
		Admins:                   []string{"alice"},
		Tracer:                   tracer,
		tracedRuntimeParams:      runtimeParams,
		Metrics:                  metrics.New(),
		CiStamps:                 StampedCIStamps{},
		PushPublicKey:            apitest.PushTestPublicKey,
		routeRequests:            requests,
		Files:                    filestest.NewMemory(),
	})
	principals.Header = apitest.HeaderIdentity(database)
	tour := &RouteTour{
		Handler: handler, Database: database, Served: served, Routes: tourRouteIndex(served),
		Listener: listener, MoveRegistrations: moveRegistrations, Github: github, Secrets: secrets, BrokerTokens: brokerTokens,
		ServiceTokens:  serviceTokens,
		AgentStream:    agentStream,
		PersonToken:    PersonalTokenOwnedBy(t, database, "alice", model.ScopePerson),
		ScopelessToken: PersonalTokenOwnedBy(t, database, "alice"),
		RewriteModel:   stand,
		Statements:     statements,
		RouteRequests:  requests,
	}
	if _, err := database.Pool.Exec(t.Context(), `update agent_tokens set last_used_at = now() + make_interval(secs => $2) where owner = $1`, "alice", apitest.RunLeft(t).Seconds()); err != nil {
		t.Fatalf("set the last use of the tour's personal tokens: %v", err)
	}
	return tour
}

func tourRouteIndex(served *api.ServerForTest) map[string]core.ApiRouteForTest {
	routes := map[string]core.ApiRouteForTest{}
	for _, route := range ServedRoutes(served) {
		if core.ApiRouteV2BoundForTest(route) {
			routes[route.Method+" "+route.Pattern] = route
		}
	}
	return routes
}

func (tour *RouteTour) RequireMounted(t *testing.T, method, pattern string) core.ApiRouteForTest {
	t.Helper()
	name := method + " /api/v2" + pattern
	route, mounted := tour.Routes[name]
	if !mounted {
		t.Fatalf("the test calls %s, which is no /api/v2 route the tour walks: a route the server does not mount, "+
			"a row of the INFRA-979 tree, or a test hook", name)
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
	measure := captureTourFixture(t.Name())
	var before, projectRows tourFixtureRows
	if measure {
		before = snapshotTourFixture(t, tour.Database)
	}
	project := tour.Project(t)
	if measure {
		projectRows = snapshotTourFixture(t, tour.Database)
	}
	handler := tour.Handler
	if tour.fixtureNearCopy {
		handler = http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
			ctx := core.WithFixtureNearCopyCheck(request.Context(), func(empty bool) {
				tour.fixtureNearCopyRuns.Add(1)
				if empty {
					tour.fixtureNearCopyFast.Add(1)
				}
			})
			tour.Handler.ServeHTTP(w, request.WithContext(docs.WithVersionedSeedForTest(ctx)))
		})
	}
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": project, "title": "A toured issue", "spec": "# Spec\n\nA passage the tour reads.",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: %d %s", created.Code, created.Body.String())
	}
	issue := apitest.DecodeBody[apitest.TourIssue](t, created)
	if tour.fixtureNearCopy && apitest.DocumentOwesSettlement(t, tour.Database, issue.Document) {
		tour.fixtureSeedPending.Add(1)
		RoutedDocuments(t, tour.Served).SettleNow(issue.Document)
	}
	AwaitSettled(t, tour.Database, issue.Document)
	if measure {
		settled := snapshotTourFixture(t, tour.Database)
		logTourFixtureDelta(t, "project", project, issue.Key, before, projectRows)
		logTourFixtureDelta(t, "issue", project, issue.Key, projectRows, settled)
	}
	return issue
}

func captureTourFixture(name string) bool {
	_, short, ok := strings.Cut(name, "TestV2RouteTour/")
	if !ok {
		return false
	}
	phase, route, _ := strings.Cut(short, "/")
	if phase != "contract" && phase != "unknown-keys" {
		return false
	}
	switch route {
	case "DELETE_/api/v2/artifacts/{id}", "GET_/api/v2/issues/{key}/events",
		"GET_/api/v2/near-copy-checks/{id}", "PUT_/api/v2/results/{id}/supersession":
		return true
	}
	return false
}

type tourFixtureRows map[string]map[string]int

func snapshotTourFixture(t *testing.T, database *store.Store) tourFixtureRows {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("start the tour fixture snapshot: %v", err)
	}
	defer tx.Rollback(ctx)
	catalog, err := tx.Query(ctx, `select tablename from pg_catalog.pg_tables where schemaname = 'public' order by tablename`)
	if err != nil {
		t.Fatalf("list the tour fixture tables: %v", err)
	}
	tables, err := pgx.CollectRows(catalog, pgx.RowTo[string])
	if err != nil || len(tables) == 0 {
		t.Fatalf("read the tour fixture catalog, %d tables: %v", len(tables), err)
	}
	queries := make([]string, len(tables))
	args := make([]any, len(tables))
	snapshot := make(tourFixtureRows, len(tables))
	for index, name := range tables {
		args[index] = name
		queries[index] = fmt.Sprintf("select $%d::text as name, to_jsonb(r)::text as row from %s r", index+1, pgx.Identifier{"public", name}.Sanitize())
		snapshot[name] = map[string]int{}
	}
	rows, err := tx.Query(ctx, strings.Join(queries, " union all "), args...)
	if err != nil {
		t.Fatalf("read the tour fixture rows: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var name, row string
		if err := rows.Scan(&name, &row); err != nil {
			t.Fatalf("scan a tour fixture row: %v", err)
		}
		snapshot[name][row]++
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("finish reading the tour fixture rows: %v", err)
	}
	return snapshot
}

func logTourFixtureDelta(t *testing.T, action, project, issue string, before, after tourFixtureRows) {
	t.Helper()
	deltas := map[string]map[string]int{}
	if len(before) != len(after) {
		t.Fatalf("the public catalog changed size from %d to %d", len(before), len(after))
	}
	for table, oldRows := range before {
		newRows, ok := after[table]
		if !ok {
			t.Fatalf("the tour fixture lost the public table %s", table)
		}
		delta := map[string]int{}
		for row, count := range oldRows {
			if change := newRows[row] - count; change < 0 {
				delta[row] = change
			}
		}
		for row, count := range newRows {
			if change := count - oldRows[row]; change > 0 {
				delta[row] = change
			}
		}
		if len(delta) > 0 {
			deltas[table] = delta
		}
	}
	if len(deltas["projects"]) == 0 || (action == "issue" && len(deltas["issues"]) == 0) {
		t.Fatalf("the observed %s setup did not write the expected rows for %s", action, project)
	}
	record, err := json.Marshal(map[string]any{
		"test": t.Name(), "operation": action, "project": project, "issue": issue,
		"public_tables": len(before), "rows_changed": deltas,
	})
	if err != nil {
		t.Fatalf("encode the tour fixture delta: %v", err)
	}
	t.Logf("TOUR_FIXTURE_DELTA %s", record)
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

func (tour *RouteTour) WriteStep(t *testing.T, issue apitest.TourIssue, run string, body map[string]any) model.StepRecord {
	t.Helper()
	written := tour.Send(t, tour.StepRoute(t, TourStep{Method: http.MethodPut, Pattern: "/issues/{key}/steps/{id}"}),
		StepWriteOf(issue, run, body), "")
	if written.Code != http.StatusOK {
		t.Fatalf("write step %s of %s: %d %s", run, issue.Key, written.Code, written.Body.String())
	}
	return apitest.DecodeBody[model.StepRecord](t, written)
}

func (tour *RouteTour) WritePlan(t *testing.T, issue apitest.TourIssue, plan string, body map[string]any) model.PlanRecord {
	t.Helper()
	written := tour.Send(t, tour.StepRoute(t, TourStep{Method: http.MethodPut, Pattern: "/issues/{key}/plans/{id}"}),
		StepWriteOf(issue, plan, body), "")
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
		`"roles":[],"capabilities":["aside","btw","steer"]}]`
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
			core.WriteJSON(w, http.StatusOK, map[string]string{"event_id": "tour-envelope-" + uuid.NewString(), "recipient": apitest.TourRecipient})
		default:
			forward.ServeHTTP(w, r)
		}
	}))
	testcleanup.Add(t, server.Close)
	return server.URL
}

func (tour *RouteTour) ArchitectureRepo(t *testing.T) string {
	t.Helper()
	repo := "tour/arch-" + uuid.NewString()[:8]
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
	tour.Github.Answer(http.MethodGet, "/repos/"+repo, answerJSON(http.StatusOK, map[string]any{}))
	tour.Github.Answer(http.MethodGet, "/repos/"+repo+"/git/ref/heads/main", answerJSON(http.StatusOK, map[string]any{
		"ref": "refs/heads/main", "object": map[string]string{"sha": apitest.ShaOne, "type": "commit"},
	}))
	return repo
}

func OutageByItsDaemon(t *testing.T, tour *RouteTour, key string, body map[string]any) TourRequest {
	t.Helper()
	caller := NewBrokerCaller(t)
	token := "a-tour-outage-daemon-token-" + key
	answer := LiveDaemonTokenOf(caller.Jkt, key)
	tour.BrokerSays(token, answer)
	return TourRequest{
		Path: map[string]string{"key": key},
		Body: body,
		As:   TourCaller{Token: token, Broker: caller},
	}
}
