//go:build testhooks

package testserver

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/checkins"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/safedeletehooks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerservertest"
)

// RunTests sets the package's default -parallel (apiTestParallelism), sends the default log to
// a file (sendDefaultLoggerToFile), and runs the tests through the Dispatch harness's Main, which
// first makes each filled template that a test this run selects opens (first), and the issue-list
// corpora, before the tests (storetest.RunEagerFrom), and afterwards waits for their databases to drop
// and drops the templates the binary made for itself (Open's, the server's, stays on the server).
// Each merge-window harness's origin is a copy of the one built for the binary
// (mergewindowtest.Main). The contract rows' broker databases are each a
// test's own (brokerstoretest.URL), dropped in that test's cleanup, so no broker harness wraps the
// run. Before the tests start it sets every route policy's Report to recordRoutePolicyViolation
// (routePolicyReport). DISPATCH_API_ISSUE_LIST_CORPORA names the issue-list corpora made before the
// tests (eagerIssueListCorpora), whose seeds then spend the target's time and not a case's. It then
// fails the binary if any request of a test wrote a refusal code its route does not declare,
// listing each one (leftRoutePolicyViolations): a handler a server recovers, as an httptest.Server
// does, still fails the run. It also holds the body of each refusal an /api/v2 route
// answers (a status of 400 or more, or an application/problem+json answer) to the schema that the
// route's committed document (OpenAPIPathOf: a test hook has the hooks' own) declares for its
// operation at that status (heldV2Answers, holdV2Answers): a request only keeps its body, and once
// the tests end each distinct body is checked once, so no case's time pays for the check. It prints
// how many bodies it held and how long the checks took, and fails the binary on a body that holds to
// none, naming its operation, its status and its code (takeHeldV2Refusals). It lists a route that
// its document lacks and holds none of its bodies.
// listenerservertest.Run removes the listener binaries that listener_dispatch_sends_test.go builds.
func RunTests(m *testing.M, first ...func() []storetest.Filled) int {
	return runTests(m, storetest.RunEagerFrom, first...)
}

// RunTestsBeside is RunTests, except that it also makes the templates beside names beside the
// package's parallel tests, from the first test that asks for one of them
// (storetest.RunBesideFrom).
func RunTestsBeside(m *testing.M, first, beside func() []storetest.Filled) int {
	return runTests(m, func(run func() int, from []storetest.From, filled ...storetest.Filled) int {
		return storetest.RunBesideFrom(run, from, filled, storetest.Beside{Filled: beside()})
	}, first)
}

// RunTestsBesideFrom is RunTests, except that it also makes the OpenFrom templates that beside names
// beside the package's parallel tests, as RunTestsBeside makes its Filled ones.
func RunTestsBesideFrom(m *testing.M, beside ...storetest.From) int {
	return runTests(m, func(run func() int, from []storetest.From, filled ...storetest.Filled) int {
		return storetest.RunBesideFrom(run, from, filled, storetest.Beside{From: beside})
	})
}

func runTests(m *testing.M, storeRun func(run func() int, from []storetest.From, filled ...storetest.Filled) int, first ...func() []storetest.Filled) int {
	if !flag.Parsed() {
		if err := flag.Set("test.parallel", strconv.Itoa(apitest.ApiTestParallelism)); err != nil {
			panic("set this package's default -parallel: " + err.Error())
		}
		flag.Parse()
	}
	accesslog.SetOutput(io.Discard)
	storetest.SetDefaultDecorators(apitest.KeepUnnamedBatches, asof.Decorate, apitest.PanicOnARefusalAtACut)
	stopLogger, err := apitest.SendDefaultLoggerToFile()
	if err != nil {
		fmt.Fprintf(os.Stderr, "dispatch api tests: %v\n", err)
		return 1
	}
	defer stopLogger()
	(*api.RoutePolicyReportForTest) = apitest.RecordRoutePolicyViolation
	(*api.HeldV2AnswersForTest) = holdV2Answers
	filled, from, err := apitest.EagerIssueListCorpora()
	if err != nil {
		fmt.Fprintf(os.Stderr, "dispatch api tests: %v\n", err)
		return 1
	}
	store.ObserveUndeclaredRulesForTest(recordUndeclaredRule)
	ran := listenerservertest.Run(func() int {
		for _, templates := range first {
			filled = append(filled, templates()...)
		}
		return storeRun(func() int { return mergewindowtest.Main(m) }, from, filled...)
	})
	guards := 0
	if violations := apitest.LeftRoutePolicyViolations(); len(violations) > 0 {
		fmt.Fprint(os.Stderr, apitest.FormatRoutePolicyViolations(violations))
		guards = 1
	}
	report, failed := takeHeldV2Refusals()
	fmt.Fprint(os.Stderr, report)
	if failed {
		guards = 1
	}
	if undeclared := undeclaredContentWrites(); len(undeclared) > 0 {
		fmt.Fprintf(os.Stderr, "FAIL: routes not declared WritesContent wrote caller content in this run (TestOnlyDeclaredRoutesWriteContent):\n\t%s\n",
			strings.Join(undeclared, "\n\t"))
		guards = 1
	}
	if refused := refusedUndeclaredRules(); len(refused) > 0 {
		fmt.Fprintf(os.Stderr, "FAIL: requests of this run were refused an owner rule that their route does not declare (OwnerRules):\n\t%s\n",
			strings.Join(refused, "\n\t"))
		guards = 1
	}
	guards = max(guards, apitest.ContentWriteVerdict(os.Stderr, takeContentWriteCensus()))
	unreached, undeclared, reached := unreachedUndeclaredWrites()
	if undeclared == 0 {
		fmt.Fprintln(os.Stderr, "UNKNOWN: the servers of this run mounted no mutating route left undeclared WritesContent, so no route was looked for among its requests")
	} else {
		fmt.Fprintf(os.Stderr, "%d of the %d mutating routes not declared WritesContent (test hooks left out) were reached by no request of this run, which reached %d routes:\n",
			len(unreached), undeclared, reached)
		for _, route := range unreached {
			fmt.Fprintf(os.Stderr, "\t%s\n", route)
		}
	}
	return apitest.GuardedCode(ran, guards, apitest.InSideBySideRun())
}

func WithDocumentService(t testing.TB, input api.DepsInput) api.DepsInput {
	t.Helper()
	if input.Events == nil {
		input.Events = events.NewBroker()
	}
	origins := text.ServerOrigins(input.ServerURL, input.ServedOrigins, input.FormerOrigins)
	documents := docs.New(docs.Deps{Store: input.Store, Events: input.Events, Identity: input.Identity, Origins: origins})
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, testwait.Context(t), documents); err != nil {
			t.Errorf("shut the document service down: %v", err)
		}
	})
	input.Docs = documents
	return input
}

// RegisterServer mounts a test's server on mux.
type RegisterServer func(mux api.RouteMux, lifetime context.Context, deps core.Deps) *api.ServerForTest

type TestServerOptions struct {
	// Register is nil for the server that a deployment mounts, app.MountForTest. A test that serves
	// other routes gives a mount of its own.
	Register            RegisterServer
	TestHooks           bool
	TestHookProcessID   func() string
	ServedOrigins       []string
	FormerOrigins       []string
	PushPublicKey       string
	PushEndpointOrigins []string
	Store               *store.Store
	Telemetry           *telemetry.Reader
	Settle              time.Duration
	// RecipientsByLookup is DISPATCH_RECIPIENTS_AT_COMMIT=off.
	RecipientsByLookup     bool
	DocumentClock          clock.Clock
	Identity               identity.Identity
	IdentityCache          *identity.Cache
	IdentityCacheOff       bool
	EnvoyURL               string
	EnvoyDirectory         func(*envoy.Client) envoy.Directory
	EnvoyTimeout           time.Duration
	Logger                 *slog.Logger
	Files                  files.Store
	LargeFileStorage       string
	Lifetime               context.Context
	Clock                  clock.Clock
	CredentialCheck        time.Duration
	TakeoverWindow         time.Duration
	defineBound            time.Duration
	Tracer                 pgx.QueryTracer
	LiveSocketAge          func() time.Duration
	LiveSocketClock        clock.Clock
	LiveSocketPingClock    clock.Clock
	SocketAccessClock      clock.Clock
	GoingStreamPollClock   clock.Clock
	GoingClaimClock        clock.Clock
	BodyDrainClock         clock.Clock
	HorizonClock           clock.Clock
	CheckInClock           checkins.Clock
	routeRequests          *apitest.RouteRequests
	LiveKinds              map[string]core.LiveKindForTest
	DashboardEntry         string
	RewriteDefine          *core.RewriteDefine
	AskCompare             *core.AskCompare
	TestModels             map[string]reviewer.Model
	BuildCommit            string
	DashboardAssets        core.DashboardAssets
	Relay                  bool
	Metrics                *metrics.Registry
	Serve                  func(*api.ServerForTest) http.Handler
	Shares                 *accesslog.Shares
	ListenerRosterUncached bool
	Notices                *pglisten.Hub
	OutboxPublisher        outbox.Publisher
	ControllerDeliveryGate bool
	AdmissionMaxPayload    int
	PrepareOpenAPI         bool

	NewIssueLabel            string
	NewIssueSession          string
	DuplicateBound           time.Duration
	IssueMapWalkLimit        int
	ClaimWalkStatement       string
	ClaimWalkBound           time.Duration
	AfterIssueLoad           func(context.Context, string)
	IssueCreateScope         bool
	OutageIssueProjects      []string
	ParentStatusRuleProjects []string

	apitest.IssuesTestOptions
	DeploysTestOptions
	apitest.DocumentsTestOptions
	apitest.SearchTestOptions
	checksTestOptions
	apitest.DeliveryTestOptions
	apitest.GithubTestOptions
	apitest.DocsTestOptions
	IdentityTestOptions
	AgentsTestOptions
	postsTestOptions
	goingTestOptions
	GraphTestOptions
	apitest.AsksTestOptions
	ProjectsTestOptions
	LegionTestOptions
}

func NewTestHandler(t *testing.T) http.Handler {
	t.Helper()
	handler, _, _ := NewTestServer(t, TestServerOptions{})
	return handler
}

func NewTestHandlerWithStore(t *testing.T) (http.Handler, *store.Store) {
	t.Helper()
	handler, database, _ := NewTestServer(t, TestServerOptions{})
	return handler, database
}

func WithAdmittedCaller(t testing.TB, served *api.ServerForTest, request *http.Request) *http.Request {
	t.Helper()
	actor, human, err := api.ServerOptionalActorForTest(served, request)
	if err != nil {
		t.Fatalf("the caller of %s %s does not resolve, so the caller gate would refuse it: %v", request.Method, request.URL.Path, err)
	}
	return request.WithContext(context.WithValue(request.Context(), core.AdmittedCallerKeyForTest{}, *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: actor, Human: human})))
}

func NewTestServer(t testing.TB, options TestServerOptions) (http.Handler, *store.Store, core.Deps) {
	t.Helper()
	handler, database, deps, _ := NewRegisteredTestServer(t, options)
	return handler, database, deps
}

func NewRegisteredTestServer(t testing.TB, options TestServerOptions) (http.Handler, *store.Store, core.Deps, *api.ServerForTest) {
	t.Helper()
	return buildTestServer(t, options, apitest.CleanupsOf(t))
}

func NewStoppableTestServer(t testing.TB, options TestServerOptions) (handler http.Handler, deps core.Deps, served *api.ServerForTest, stop func()) {
	t.Helper()
	if options.Lifetime == nil {
		options.Lifetime = t.Context()
	}
	lifetime, end := context.WithCancel(options.Lifetime)
	options.Lifetime = lifetime
	var steps []func()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			end()
			for _, step := range slices.Backward(steps) {
				step()
			}
		})
	}
	built := false
	defer func() {
		if !built {
			stop()
		}
	}()
	handler, _, deps, served = buildTestServer(t, options, func(step func()) { steps = append(steps, step) })
	built = true
	return handler, deps, served, stop
}

func buildTestServer(t testing.TB, options TestServerOptions, atEnd func(func())) (http.Handler, *store.Store, core.Deps, *api.ServerForTest) {
	t.Helper()
	options.IssuesTestOptions = issueTestOptions(options)
	if options.DocumentClock != nil && options.Settle != 0 {
		t.Fatalf("testServerOptions: settle (%v) and documentClock are both set: a document service on documentClock runs production's settle (docs.DefaultSettle), so leave settle zero", options.Settle)
	}
	logs := apitest.TestServerLogger(t)
	settle := options.Settle
	if settle == 0 && options.DocumentClock == nil {
		settle = 20 * time.Millisecond
	}
	serverClock := options.Clock
	switch {
	case serverClock == clock.Real():
		serverClock = nil
	case options.Relay && serverClock == nil:
		serverClock = clocktest.Held()
	}
	lifetime := options.Lifetime
	if lifetime == nil {
		lifetime = t.Context()
	}
	database := options.Store
	// A database the server's own setup opened is dropped once the test ends, so its document
	// service's Shutdown leaves the settlements it owes there (LeaveOwedSettlementsAtStopForTest).
	// A server on a store the test passes shuts down as a production one does: a parent's database
	// that a subtest's server ran on, or a template a Fill seeds, is read again after the server.
	leaveOwed := database == nil || options.LeavesOwedSettlements
	if database == nil {
		database = storetest.Open(t)
	}
	checksTestCIRecord(options.checksTestOptions, database)
	if options.Tracer != nil {
		traced := &store.Store{Pool: storetest.Traced(t, database.Pool, options.Tracer, nil)}
		traced.FileSearch = database.FileSearch
		database = traced
	}
	broker := events.NewBroker()
	if options.RecipientsByLookup {
		broker.LeaveRecipients()
	}
	documentPersistence := apitest.DocsTestPersistence(options.DocsTestOptions, database)
	brokerTokens := identityTestBrokerTokens(options.IdentityTestOptions, database)
	origins := text.ServerOrigins(apitest.TestServerURL, options.ServedOrigins, options.FormerOrigins)
	socketIdentity := apitest.DocsTestSocketIdentity(options.DocsTestOptions, database)
	var safeDeleteHooks *safedeletehooks.Switches
	if options.TestHooks {
		safeDeleteHooks = &safedeletehooks.Switches{}
	}
	documentService := docs.New(apitest.DocsTestServiceDeps(options.DocsTestOptions, docs.Deps{
		Store: database, Persistence: documentPersistence, Events: broker, Settle: settle, Clock: options.DocumentClock, Identity: socketIdentity,
		Origins: origins, Logger: logs, SafeDeleteHooks: safeDeleteHooks,
		Metrics: options.Metrics,
	}))
	if leaveOwed {
		documentService.LeaveOwedSettlementsAtStopForTest()
	}
	apitest.DocsTestServiceHooks(options.DocsTestOptions, documentService)
	atEnd(func() {
		apitest.FinishTestServerCleanup(t, "shutdown document service", documentService.Shutdown)
	})
	apitest.SeedPeople(t, database, apitest.TestServerPeople...)
	var people identity.Identity = apitest.HeaderIdentity(database)
	if options.Identity != nil {
		people = options.Identity
	}
	postsInput := postsTestInput(options.postsTestOptions)
	identityInput := identityTestInput(t, options.IdentityTestOptions, brokerTokens)
	graphInput := graphTestInput(options.GraphTestOptions)
	deps, err := api.NewDeps(api.DepsInput{
		Store:                  database,
		Identity:               people,
		IdentityCache:          options.IdentityCache,
		AgentTokens:            apitest.SharedAgentTokens(t, "agent-token"),
		ChecksDepsInput:        checksTestInput(options.checksTestOptions),
		Telemetry:              options.Telemetry,
		IssuesDepsInput:        issuesTestInput(options.IssuesTestOptions),
		DocumentsDepsInput:     documentsTestInput(t, options.DocumentsTestOptions, origins, documentService),
		ServerURL:              apitest.TestServerURL,
		PushPublicKey:          options.PushPublicKey,
		PushEndpointOrigins:    options.PushEndpointOrigins,
		ServedOrigins:          options.ServedOrigins,
		FormerOrigins:          options.FormerOrigins,
		Docs:                   documentService,
		Events:                 broker,
		DeliveryDepsInput:      deliveryTestInput(options.DeliveryTestOptions),
		GitHubDepsInput:        githubTestInput(options.GithubTestOptions),
		TestHooks:              core.TestHooks{Enabled: options.TestHooks, Models: options.TestModels, SafeDelete: safeDeleteHooks, ProcessID: options.TestHookProcessID, ListenerRosterUncached: options.ListenerRosterUncached},
		CredentialCheck:        options.CredentialCheck,
		EnvoyURL:               options.EnvoyURL,
		EnvoyDirectory:         options.EnvoyDirectory,
		EnvoyTimeout:           options.EnvoyTimeout,
		EnvoyAccountTokenFile:  apitest.TestEnvoyAccountTokenFile(t, options.EnvoyURL),
		ListenerTakeoverWindow: cmp.Or(options.TakeoverWindow, apitest.TestTakeoverWindow),
		DefineBound:            options.defineBound,
		HorizonStallAfter:      horizontest.StallWarning,
		HorizonWarnEvery:       horizontest.StallWarning,
		IdentityDepsInput:      identityInput,
		AgentsDepsInput:        agentsTestInput(options.AgentsTestOptions),
		PostsDepsInput:         postsInput,
		SearchDepsInput:        searchTestInput(options.SearchTestOptions),
		GoingDepsInput:         goingTestInput(options.goingTestOptions),
		Files:                  options.Files,
		LargeFileStorage:       options.LargeFileStorage,
		DashboardEntry:         options.DashboardEntry,
		RewriteDefine:          options.RewriteDefine,
		AskCompare:             options.AskCompare,
		BuildCommit:            options.BuildCommit,
		GraphDepsInput:         graphInput,
		DashboardAssets:        options.DashboardAssets,
		Metrics:                options.Metrics,
		Shares:                 options.Shares,
		DeploysDepsInput:       deploysTestInput(options.DeploysTestOptions),
		ProjectsDepsInput:      projectsTestInput(options.ProjectsTestOptions),
		Clock:                  serverClock,
		Logger:                 cmp.Or(options.Logger, logs),
	})
	if err != nil {
		t.Fatalf("new API dependencies: %v", err)
	}
	if options.IdentityCacheOff {
		deps.IdentityCache = nil
	}
	deps.LiveSocketAge = options.LiveSocketAge
	deps.ControllerDeliveryGate = options.ControllerDeliveryGate
	searchTestDeps(options.SearchTestOptions, &deps)
	deps.LiveSocketClock = options.LiveSocketClock
	deps.LiveSocketPingClock = options.LiveSocketPingClock
	deps.SocketAccessClock = options.SocketAccessClock
	deps.GoingStreamPollClock = options.GoingStreamPollClock
	deps.GoingClaimClock = options.GoingClaimClock
	deps.BodyDrainClock = options.BodyDrainClock
	deps.HorizonClock = options.HorizonClock
	if options.CheckInClock != nil {
		deps.CheckInClock = options.CheckInClock
	}
	test, isTest := t.(*testing.T)
	relaying := isTest && options.Relay && options.Notices == nil
	var notices *apitest.NoticeHub
	var relayWake <-chan struct{}
	if relaying {
		notices = apitest.NewNoticeHub(database)
		relayWake = notices.Hub.Wake(events.EventsChannel)
	}
	deps.Notices = options.Notices
	deliveryTestDeps(options.DeliveryTestOptions, &deps)
	mux := http.NewServeMux()
	registered := deps
	registered.Docs = ContentWriteRecorder{Service: documentService}
	if notices != nil {
		registered.Notices = notices.Hub
	}
	register := options.Register
	if register == nil {
		register = app.MountForTest
	}
	served := register(apitest.RouteCounting{ServeMux: mux, Own: options.routeRequests}, lifetime, registered)
	failOnConflict(t, served)
	noteMountedWrites(served)
	maps.Copy(api.ServerLiveKindsForTest(served), options.LiveKinds)
	issuesTestServed(options.IssuesTestOptions, served)
	graphTestServed(options.GraphTestOptions, served)
	issuesTestIssueMapLimit(options.IssuesTestOptions, served)
	asksTestServed(options.AsksTestOptions, served)
	searchTestServed(options.SearchTestOptions, served)
	issuesTestClaimWalk(options.IssuesTestOptions, served)
	checksTestServed(options.checksTestOptions, served)
	legionTestServed(options.LegionTestOptions, served)
	issuesTestIssueLoad(options.IssuesTestOptions, served)
	graphTestQuestionMaps(options.GraphTestOptions, served, logs)
	searchTestRelatedBound(options.SearchTestOptions, served)
	// PrepareOpenAPI renders the /api/v2 OpenAPI document through the server's own PrepareOpenAPI
	// hook before the server answers a request, as the dispatch command does before it serves
	// (cmd/dispatch/startup_http.go). Without it the first GET /api/v2/openapi renders it.
	if options.PrepareOpenAPI {
		if err := api.ServerBackgroundForTest(served).PrepareOpenAPI(); err != nil {
			t.Fatalf("prepare the /api/v2 OpenAPI document, as the dispatch command does before it serves: %v", err)
		}
	}
	documentClock, _ := options.DocumentClock.(*clocktest.Fake)
	registerQuietServerUntil(atEnd, database, served, documentService, documentClock, mux, relaying)
	atEnd(func() { WaitBackgroundOf(t, served) })
	if relaying {
		notices.RunUntil(test, atEnd)
		publisher := options.OutboxPublisher
		if publisher == nil {
			publisher = &apitest.RecordingOutboxPublisher{}
		}
		if options.ControllerDeliveryGate {
			publisher = AdmittedOutboxPublisher{Publisher: publisher, Admission: ControllerDeliveryAdmissionUpTo(t, database, options.AdmissionMaxPayload)}
		}
		runRelayOnWake(served, publisher, relayWake, atEnd)
	}
	if options.Serve != nil {
		return options.Serve(served), database, deps, served
	}
	return mux, database, deps, served
}

func WaitBackgroundOf(t testing.TB, served *api.ServerForTest) {
	t.Helper()
	apitest.ReleaseHeld(t)
	apitest.FinishTestServerCleanup(t, "wait for the server's background work", func(context.Context) error {
		api.ServerBackgroundForTest(served).Stop()
		api.ServerWaitBackgroundForTest(served)
		return nil
	})
}

// RegisterJoined registers a server on mux with deps for the rest of the test, as app.MountForTest does on
// the test's context, and waits out its background work at the test's end (waitBackgroundOf).
func RegisterJoined(t testing.TB, mux api.RouteMux, deps core.Deps) {
	t.Helper()
	served := app.MountForTest(mux, t.Context(), deps)
	testcleanup.Add(t, func() { WaitBackgroundOf(t, served) })
}

func DirectServer(deps core.Deps) *api.ServerForTest {
	deps.Requests = cmp.Or(deps.Requests, deps.Store)
	served := api.NewServerForTest(core.ServerFieldsForTest{Deps: deps, Lifetime: context.Background(), Telemetry: deps.Telemetry})
	(*api.ServerBrokerTokenCheckForTest(served)) = api.ServerBrokerTokenStillLiveFuncForTest(served)
	(*api.ServerEmbedBudgetForTest(served)), (*api.ServerWriteSearchBudgetForTest(served)) = apitest.PastTheRun, apitest.PastTheRun
	api.ServerGithubSnippetsForTest(served).Exit = context.Background()
	return served
}

func JoinOf(served *api.ServerForTest) func() {
	if served.DeliveryHub == nil {
		served.DeliveryHub = &core.DeliveryHubForTest{}
	}
	if relay := api.ServerEventRelayForTest(served); *relay == nil {
		*relay = &events.EventStreamRelay{}
	}
	return func() {
		api.ServerBackgroundForTest(served).Stop()
		api.ServerWaitBackgroundForTest(served)
	}
}

func AwaitBackgroundWrites(t testing.TB, srv *api.ServerForTest) {
	t.Helper()
	AwaitArchitectureImports(t, srv)
	idle := make(chan struct{})
	go func() {
		api.ServerDetachedForTest(srv).Wait()
		close(idle)
	}()
	testwait.Receive(t, "the server's detached work to end", idle)
}

func AssertCapExceeded(t *testing.T, request string, response *httptest.ResponseRecorder, field string, length, limit int, hint string) {
	t.Helper()
	want := fmt.Sprintf("%s is %d characters over the %d-character limit (%d/%d)", field, length-limit, limit, length, limit)
	if hint != "" {
		want += "; " + hint
	}
	AssertRefusalMessage(t, request, response, want)
}

func AssertBlockCapExceeded(t *testing.T, request string, response *httptest.ResponseRecorder, field string, position int, blockType string, units int) {
	t.Helper()
	limit := contracts.DispatchBlockUnits
	want := fmt.Sprintf("%s block %d (%s) is %d characters over the %d-character block limit (%d/%d)",
		field, position, blockType, units-limit, limit, units, limit)
	AssertRefusalMessage(t, request, response, want)
}

func AssertRefusalMessage(t *testing.T, request string, response *httptest.ResponseRecorder, want string) {
	t.Helper()
	body := response.Body.String()
	refusal := apitest.DecodeBody[struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}](t, response)
	if response.Code != http.StatusBadRequest || refusal.Code != "CAP_EXCEEDED" || refusal.Error != want {
		t.Fatalf("%s: status=%d body=%.300s, want 400 CAP_EXCEEDED %q", request, response.Code, body, want)
	}
}

func NewCookieServerOn(t *testing.T, database *store.Store, check time.Duration) (http.Handler, *peoplestore.PgSessionStore, *http.Cookie, apitest.CookieRequest, *docs.Service) {
	t.Helper()
	sessions := peoplestore.NewPgSessionStore(database.Pool)
	cookieIdentity := identity.CookieIdentity{SigningKey: apitest.TestSigningKey, Sessions: sessions}
	broker := events.NewBroker()
	// These tests never move the fake document clock, so no settlement runs during the test.
	documentService := docs.New(docs.Deps{
		Store: database, Events: broker, Identity: cookieIdentity, Clock: clocktest.New(time.Now()),
	})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, testwait.Context(t), documentService) })
	deps, err := api.NewDeps(api.DepsInput{
		Store: database, Identity: cookieIdentity, AgentTokens: apitest.SharedAgentTokens(t, "agent-token"),
		Docs: documentService, Events: broker, CredentialCheck: check,
	})
	if err != nil {
		t.Fatalf("new API dependencies: %v", err)
	}
	handler := http.NewServeMux()
	RegisterJoined(t, handler, deps)
	generation, err := sessions.EnsureSession(context.Background(), "alice@d.example")
	if err != nil {
		t.Fatalf("establish alice's session: %v", err)
	}
	apitest.SeedPeople(t, database, "alice@d.example")
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie("alice@d.example", generation, apitest.TestSigningKey, true))
	if err != nil {
		t.Fatalf("parse session cookie: %v", err)
	}
	request := func(method, target string, body any) *httptest.ResponseRecorder {
		t.Helper()
		var payload *bytes.Reader
		if body == nil {
			payload = bytes.NewReader(nil)
		} else {
			encoded, err := json.Marshal(body)
			if err != nil {
				t.Fatalf("encode request: %v", err)
			}
			payload = bytes.NewReader(encoded)
		}
		req := httptest.NewRequest(method, target, payload)
		req.AddCookie(cookie)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		return response
	}
	return handler, sessions, cookie, request, documentService
}

func AwaitSettledDocuments(t *testing.T, database *store.Store) {
	t.Helper()
	AwaitQuietDatabase(t, database, true)
}

func AwaitQuietDatabase(t *testing.T, database *store.Store, settled bool) {
	t.Helper()
	name := database.Pool.Config().ConnConfig.Database
	servers := QuietServersOn(name)
	if len(servers) == 0 {
		t.Fatalf("awaitQuietDatabase: no test server is registered on database %s, so nothing tells the wait what runs there past a request (newRegisteredTestServer and newRepairFixtureOn register theirs)", name)
	}
	var clocks []*clocktest.Fake
	for _, quiet := range servers {
		if quiet.documentClock != nil {
			clocks = append(clocks, quiet.documentClock)
		}
	}
	ctx := testwait.GiveUpContext(t)
	what := "the work the servers on database " + name + " run past their requests to end and no other backend to hold an xid (busy at the last read)"
	if settled {
		what = "every document to settle, " + what
	}
	apitest.AwaitSettledOn(t, what, func() (string, bool) {
		busy := quietBusy(t, ctx, database, name, settled)
		return busy, busy == ""
	}, clocks...)
}

func quietBusy(t testing.TB, ctx context.Context, database *store.Store, name string, settled bool) string {
	t.Helper()
	servers := QuietServersOn(name)
	for index, quiet := range servers {
		served, at := quiet.Served, fmt.Sprintf("server %d", index+1)
		if mark := api.ServerBootMarkForTest(served); mark != nil {
			select {
			case <-mark:
			default:
				return at + ": its boot mark is still being taken"
			}
		}
		if apitest.WorkRunning(&(*api.ServerDetachedForTest(served))) {
			return at + ": detached work is running"
		}
		if apitest.WorkRunning(api.ServerReadWorkersForTest(served)) {
			return at + ": a read worker is running"
		}
	}
	joined := map[*docs.Service]bool{}
	for index, quiet := range servers {
		at := fmt.Sprintf("server %d", index+1)
		if quiet.Documents == nil || joined[quiet.Documents] {
			continue
		}
		joined[quiet.Documents] = true
		if err := quiet.Documents.IdleForTest(ctx); err != nil {
			return at + ": its document service: " + err.Error()
		}
	}
	relays := slices.ContainsFunc(servers, func(quiet *QuietServer) bool { return quiet.Relaying.Load() })
	var xid, owed, due bool
	if err := database.Pool.QueryRow(context.Background(), `
		select exists (select 1 from pg_stat_activity
		               where datname = current_database() and backend_xid is not null and pid <> pg_backend_pid()),
		       $1::boolean and exists (select 1 from doc_settlements_pending),
		       $2::boolean and exists (select 1 from public.delivery_intents
		                               where state = 'pending' and (next_attempt_at is null or next_attempt_at <= now()))
	`, settled, relays).Scan(&xid, &owed, &due); err != nil {
		t.Fatalf("read whether another backend holds an xid, a document owes its settlement or a delivery intent is due: %v", err)
	}
	switch {
	case xid:
		return "another backend of the database holds an xid"
	case owed:
		return "a document owes its settlement"
	case due:
		return "a delivery intent is due to the relay beside a server"
	}
	return ""
}

type QuietServer struct {
	Served        *api.ServerForTest
	Documents     *docs.Service
	documentClock *clocktest.Fake
	handler       http.Handler
	Relaying      atomic.Bool
}

var quietServers = struct {
	sync.Mutex
	byDatabase map[string][]*QuietServer
}{byDatabase: map[string][]*QuietServer{}}

func registerQuietServerUntil(atEnd func(func()), database *store.Store, served *api.ServerForTest, documents *docs.Service, documentClock *clocktest.Fake, handler http.Handler, relaying bool) {
	entry := &QuietServer{Served: served, Documents: documents, documentClock: documentClock, handler: handler}
	entry.Relaying.Store(relaying)
	AddQuietServer(atEnd, database, entry)
}

func AddQuietServer(atEnd func(func()), database *store.Store, entry *QuietServer) {
	name := database.Pool.Config().ConnConfig.Database
	quietServers.Lock()
	quietServers.byDatabase[name] = append(quietServers.byDatabase[name], entry)
	quietServers.Unlock()
	atEnd(func() {
		quietServers.Lock()
		defer quietServers.Unlock()
		kept := slices.DeleteFunc(quietServers.byDatabase[name], func(registered *QuietServer) bool { return registered == entry })
		if len(kept) == 0 {
			delete(quietServers.byDatabase, name)
			return
		}
		quietServers.byDatabase[name] = kept
	})
}

func QuietServersOn(name string) []*QuietServer {
	quietServers.Lock()
	defer quietServers.Unlock()
	return slices.Clone(quietServers.byDatabase[name])
}

func RelayBesideOnce(t *testing.T, database *store.Store) {
	t.Helper()
	name := database.Pool.Config().ConnConfig.Database
	var held bool
	if err := database.Pool.QueryRow(context.Background(),
		`select exists (select 1 from duty_holds where name = 'dispatch-outbox' and expires_at > now())`,
	).Scan(&held); err != nil {
		t.Fatalf("read whether an outbox holds the publisher hold on %s: %v", name, err)
	}
	if held {
		return
	}
	EnsureRelayBeside(t, database)
}

func EnsureRelayBeside(t *testing.T, database *store.Store) {
	t.Helper()
	name := database.Pool.Config().ConnConfig.Database
	quietServers.Lock()
	servers := quietServers.byDatabase[name]
	if len(servers) == 0 {
		quietServers.Unlock()
		t.Fatalf("no test server runs on %s, so no relay can run beside one", name)
	}
	for _, quiet := range servers {
		if quiet.Relaying.Load() {
			quietServers.Unlock()
			return
		}
	}
	beside := servers[len(servers)-1]
	beside.Relaying.Store(true)
	quietServers.Unlock()
	var publisher outbox.Publisher = &apitest.RecordingOutboxPublisher{}
	if deps := api.ServerDepsForTest(beside.Served); deps.ControllerDeliveryGate {
		publisher = AdmittedOutboxPublisher{Publisher: publisher, Admission: ControllerDeliveryAdmission(t, deps.Store)}
	}
	RunRelayBesideUntil(t, beside.Served, publisher, func(stop func()) {
		testcleanup.Add(t, func() {
			stop()
			beside.Relaying.Store(false)
		})
	})
}

func RelayBesideServing(t *testing.T, handler http.Handler) {
	t.Helper()
	if database, ok := storeServing(handler); ok {
		RelayBesideOnce(t, database)
	}
}

func storeServing(handler http.Handler) (*store.Store, bool) {
	quietServers.Lock()
	defer quietServers.Unlock()
	for _, servers := range quietServers.byDatabase {
		for _, quiet := range servers {
			if quiet.handler == handler {
				return api.ServerDepsForTest(quiet.Served).Store, true
			}
		}
	}
	return nil, false
}

// AwaitArchitectureImports waits for a source import that is still running.
func AwaitArchitectureImports(t testing.TB, srv *api.ServerForTest) {
	t.Helper()
	importer := api.ServerDepsForTest(srv).Architecture
	if importer.Idle() {
		return
	}
	testwait.Returns(t, "the architecture importer's imports to end", importer.Wait)
}

func AnotherProcess(t *testing.T, database *store.Store) http.Handler {
	t.Helper()
	handler, _, _ := NewTestServer(t, TestServerOptions{Store: storetest.SecondProcess(t, database), Settle: time.Hour})
	return handler
}
