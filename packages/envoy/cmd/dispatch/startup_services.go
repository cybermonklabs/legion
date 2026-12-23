package main

import (
	"context"
	"io"
	"log/slog"
	"os"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/dashboard"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/modelpace"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/redact"
)

func newDispatchGitHubCounter(output io.Writer) *githubrate.Counter {
	counter := githubrate.NewCounter()
	counter.SetUntaggedLog(slog.New(slog.NewJSONHandler(output, nil)))
	return counter
}

func (startup *startupState) prepareServices() {
	boot, dataDir := startup.boot, startup.dataDir
	database, serverURL := startup.database, startup.serverURL
	// INFRA-555: neither issuer is read at boot. The sign-in issuer's code flow and the
	// service-account token verifier each discover their issuer in the background once
	// startIssuers starts them, and until then what needs one answers 503 (SIGNIN_UNAVAILABLE,
	// OIDC_ISSUER_UNAVAILABLE) while everything else serves; /healthz reports each as `signin` and
	// `service_tokens`.
	signIn := signInFlow(boot)
	if signIn != nil {
		signInRule(boot).BootLog(boot.SignInIssuer, boot.SignInClientID)
	}

	people, signingKey, err := openPeople(boot, dataDir, database.Pool, signIn)
	if err != nil {
		slog.Error("dispatch: load signing key", "error", err)
		startup.exitBoot()
	}
	sessions := peoplestore.NewPgSessionStore(database.Pool)

	if boot.IdentityHeader != "" {
		slog.Warn("dispatch: using test/local header identity", "header", boot.IdentityHeader)
	}
	if boot.IAPAudience != "" {
		slog.Info("dispatch: naming people from Identity-Aware Proxy's signed assertion", "audience", boot.IAPAudience, "keys", boot.IAPKeySetURL, "domain", boot.SignInDomain)
	}
	// The process's one identity cache: the request identity keeps each sign-in's answer there,
	// and the API each personal token's, for at most identity.IdentityCacheTTL, and every writer
	// that ends a credential drops its entry there.
	identityCache := identity.NewCache(clock.Real())
	requestIdentity := requestIdentityFor(boot, signingKey, people, sessions, signIn, identityCache)

	broker := events.NewBroker()
	documentService, documentOrigins := newDocumentService(boot, serverURL, docs.Deps{
		Store:       database,
		Events:      broker,
		Identity:    requestIdentity,
		BuildCommit: buildCommit,
	})
	// The leased wording restoration can schedule settlements, whose version writes carry
	// approvals. Set the gate before the repairs start; the API judges with this same form.
	specForm, err := api.NewSpecForm(boot.SpecRoots, documentOrigins, documentService)
	if err != nil {
		slog.Error("dispatch: read the roots of The Spec", "error", err)
		startup.exitBoot()
	}
	publishRoomFigures(documentService)
	// The decisions step's third phase writes the issues' documents through this service: the
	// restore of the answered asks that left their specs and the conversion of the decisions
	// documents, on the step's tick, which startStoreLoops starts, or serve once the gate opens in
	// step-on mode.
	// kept for one release: decisions-step
	startup.decisionStep.UseDocuments(documentService)
	startup.signIn = signIn
	startup.people = people
	startup.signingKey = signingKey
	startup.sessions = sessions
	startup.requestIdentity = requestIdentity
	startup.identityCache = identityCache
	startup.broker = broker
	startup.documentService = documentService
	startup.specForm = specForm
}

func (startup *startupState) configureRuntime() {
	boot, ctx := startup.boot, startup.ctx
	signingKey, webDistDir := startup.signingKey, startup.webDistDir
	dashboardEntry, people, sessions := startup.dashboardEntry, startup.people, startup.sessions
	requestIdentity, identityCache, signIn := startup.requestIdentity, startup.identityCache, startup.signIn
	database, serverURL, documentService := startup.database, startup.serverURL, startup.documentService
	specForm, broker := startup.specForm, startup.broker
	appCfg, agentStream, agentPublisher := startup.appCfg, startup.agentStream, startup.agentPublisher
	fileStore, serviceTokens := startup.fileStore, startup.serviceTokens
	mergeWindow, met := startup.mergeWindow, startup.met
	// embedder is nil where meaning search is off, in the cases selectEmbedder names.
	embedder, err := selectEmbedder(ctx, boot)
	if err != nil {
		slog.Error("dispatch: build the embedder", "error", err)
		startup.exitBoot()
	}

	// pacer is the process's one pacer of model deployments (modelpace): every part of the server
	// that calls a model joins it, so the callers of one deployment share its quota.
	pacer := modelpace.New(modelpace.Config{Quotas: boot.Writing.DeploymentQuotas})
	// answerer is nil where the deployment configured no command bar model, which newAnswerer
	// logs: the server boots and says it cannot answer. A shape it could not build from is a
	// refusal to boot, as the embedder's is, since the deployment asked for a model and got none.
	answerer, err := newAnswerer(boot.Writing.CommandBarModel, pacer)
	if err != nil {
		slog.Error("dispatch: build the answerer", "error", err)
		startup.exitBoot()
	}
	// Rewrite and Define are nil where their model group is unset, which
	// newRewriteDefine logs, and on whenever it is set.
	rewriteDefine, err := newRewriteDefine(boot.Writing, pacer)
	if err != nil {
		slog.Error("dispatch: build Rewrite and Define", "error", err)
		startup.exitBoot()
	}
	// The models a test request may name (DISPATCH_TEST_MODELS, under the test hooks alone).
	testModels, err := newTestModels(boot.Writing, pacer)
	if err != nil {
		slog.Error("dispatch: build the test models", "error", err)
		startup.exitBoot()
	}
	// The process's one count of its own calls to GitHub, by installation, counter and caller
	// kind, which every githubapp client of the process counts on, the rate reading reports
	// (runRateReading) and the GitHub series on /metrics record (api.RegisterGitHubCalls, below):
	// the API's, which the architecture importer and the delivery intakes and reconcile share, the
	// CI reconcile's, the merge-group cancel App's (mergeGroupCancelClient), whose installation the
	// reading lists no line of, and the webhook redelivery sweep's, whose calls the App's JWT signs
	// and the counter counts under the App, since GitHub charges them to no installation. The
	// account link's OAuth client (githuboauth) counts on it not at all: GitHub charges none of its
	// calls to an installation, since its /user read spends the person's own limit and its token
	// requests and revocation the App's OAuth client's. The access line counts them
	// (accesslog.GitHubTransport).
	gitHubCalls := newDispatchGitHubCounter(os.Stderr)
	// What the process's github_rate messages carry (githubRatePass): every call the counter counts
	// and every 304 it leaves out, by installation, caller kind, resource and status class, set
	// before the first GitHub client is built so no call escapes it. Dispatch's holds come from its
	// ledger of limits (ratelimit.Store), not from the counter's secondary-limit notes.
	gitHubCalls.SetAccumulator(githubrate.NewAccumulator(dispatchGitHubCallers...), false)
	receipts := githubrate.NewReceiptStream(githubrate.NativeIdentity("dispatch", buildCommit),
		slog.New(slog.NewJSONHandler(os.Stderr, nil)), time.Now)
	gitHubCalls.SetReceiptStream(receipts)
	// Per-process worker.
	go receipts.Run(ctx)

	// The answers reads this process serves, each timed from the moment it enters the route's
	// handler chain, as its access-log line times it: the API records them, and the keyword fill
	// (textversions.Run, in prepareServer) pauses on them, so they share this one Latency.
	answersLatency := sessionanswers.NewLatency(time.Now)
	built := routes.AppContextOptions{
		SigningKey:     signingKey,
		WebDistDir:     webDistDir,
		AssetStore:     dashboard.NewStore(database.Pool),
		DashboardEntry: dashboardEntry,
		BuildCommit:    buildCommit,
		People:         people,
		Sessions:       sessions,
		Identity:       requestIdentity,
		IdentityCache:  identityCache,
		SignIn:         signIn,
		Store:          database,
		ServerURL:      serverURL,
		Docs:           documentService,
		SpecForm:       &specForm,
		Embedder:       embedder,
		Events:         broker,
		App:            appCfg,
		GitHubRate:     gitHubCalls,
		AgentStream:    agentStream,
		AgentPublisher: agentPublisher,
		Files:          fileStore,
		Lifetime:       ctx,
		RewriteDefine:  rewriteDefine,
		TestModels:     testModels,
		AnswersLatency: answersLatency,
	}
	// The meaning vector residency this process prewarms (api.RunMeaningVectorPrewarm, which
	// startStoreLoops starts once the fill is done) whatever DISPATCH_MEANING_VECTOR_ARMS says, so a
	// deployment's graphs are recorded warm before it turns the arms on; a search is handed it only
	// where the arms are on (appContextOptions).
	built.MeaningVectors = api.NewMeaningVectorResidency()
	api.RegisterMeaningGraphMisses(met, built.MeaningVectors)
	// The API's Attributor owes the merge window the reads this process's does (mergeWindow), and
	// its tail route plans the removal of a queue's tail for those repositories alone, at the caps
	// this process's evaluator judges by.
	built.MergeWindowRepos = mergeWindow
	built.MergeWindowQueueCaps = boot.MergeWindowQueueCaps
	if boot.MergeWindowWorkerURL != "" {
		built.ConflictWorker = conflicts.NewClient(boot.MergeWindowWorkerURL, nil)
	}
	// Set only when configured: a nil *oidc.VerifierSet in the interface field would read as a
	// configured verifier, and every JWT-shaped bearer would be sent to it.
	if serviceTokens != nil {
		built.OIDC = serviceTokens
	}
	// Set only when configured, for the reason above: a nil *going.Answerer in the interface
	// field would read as a model configured, and the capability route would say so.
	if answerer != nil {
		built.Answerer = answerer
		built.AnswerModel = boot.Writing.CommandBarModel.Deployment
	}
	brokerTokens, err := brokerTokenVerifier(boot, database, serverURL)
	if err != nil {
		slog.Error("dispatch: build the broker access-token verifier", "error", err)
		startup.exitBoot()
	}
	built.BrokerTokens = brokerTokens
	database.Pool.RegisterGitHubGraphQLMetrics(met)
	database.Pool.RegisterMeaningVectorRepeatMetrics(met)
	registerStreamMetric(met, startup.presence)
	met.NewGaugeFunc("envoy_dispatch_question_blocks_cache_entries", "Number of cached (document, version) entries in the question-blocks cache", func() int64 {
		entries, _ := refs.DefaultQuestionBlocksCache().Stats()
		return int64(entries)
	})
	met.NewGaugeFunc("envoy_dispatch_question_blocks_cache_bytes", "Estimated bytes held in the question-blocks cache", func() int64 {
		_, approxBytes := refs.DefaultQuestionBlocksCache().Stats()
		return approxBytes
	})
	// The same registry serves /metrics on the starting and full handlers.
	built.Metrics = met
	// The series of the calls gitHubCalls counts, whose recorder is set here, once, before the
	// first GitHub client is built and the first loop that calls GitHub starts: a call the
	// counter sees before its recorder is set is in no series.
	api.RegisterGitHubCalls(met, gitHubCalls)
	if brokerTokens != nil {
		slog.Info("dispatch: deciding access tokens the secrets broker issued", "broker", redact.URL(boot.AgentSecretsURL))
	}
	startup.embedder = embedder
	startup.gitHubCalls = gitHubCalls
	startup.githubRatePublications = newGitHubRatePublications(met)
	startup.answersLatency = answersLatency
	// serving is closed once this process serves (serve, once the registry of live server processes
	// admits it). The keyword fill, which pauses on answersLatency, takes nothing and writes nothing
	// before, since a process that does not serve times no answers read, so it is made here, before
	// prepareServer starts it.
	startup.serving = make(chan struct{})
	startup.built = built
}

// selectEmbedder builds the server's embedder. It is nil (meaning search off, search answers
// keyword-only and says so) when Bedrock, the default place, finds no AWS region/credentials at
// boot - a CI job or a devbox with no AWS_REGION set - which newEmbedder logs as a warning rather
// than a reason to refuse to boot. DISPATCH_TEST_EMBEDDER_OFF=1 is the same nil without that check,
// for a test process that does have the variables and no model service to spend them on.
// DISPATCH_TEST_EMBEDDER_FILE builds the file's embedder (embed.NewFile) in place of the one
// DISPATCH_EMBEDDER names, for a test process that searches by meaning with no model service. A
// file it cannot build from is an error, which refuses the boot as a place newEmbedder cannot
// build does, since the test asked for meaning search and would otherwise search by keyword alone.
func selectEmbedder(ctx context.Context, boot bootConfig) (embed.Embedder, error) {
	if boot.EmbedderOff {
		slog.Warn("dispatch: meaning search unavailable", "error", "DISPATCH_TEST_EMBEDDER_OFF=1")
		return nil, nil
	}
	if boot.EmbedderFile != "" {
		client, err := embed.NewFile(boot.EmbedderFile)
		if err != nil {
			return nil, err
		}
		slog.Warn("dispatch: meaning search embeds from DISPATCH_TEST_EMBEDDER_FILE, which calls no model service; its vectors rank nothing a model embedded",
			"place", embed.PlaceDev, "identity", client.Identity(), "file", boot.EmbedderFile)
		return client, nil
	}
	return newEmbedder(ctx, boot.Embedder)
}

// newDocumentService is the document service main serves the document websocket and the API's
// documents from: built, what main made from the rest of the configuration, with every setting the
// service takes from boot filled in and its origins beside serverURL (documentDeps). It answers
// those origins too, so the form of The Spec reads links against the same list (api.NewSpecForm).
func newDocumentService(boot bootConfig, serverURL string, built docs.Deps) (*docs.Service, text.Origins) {
	deps := documentDeps(boot, serverURL, built)
	return docs.New(deps), deps.Origins
}

// documentDeps is built with every setting the document service takes from boot filled in, and
// its origins: serverURL, the canonical origin, then boot's served addresses and former addresses,
// built by the constructor api.NewDeps builds the API's with (text.ServerOrigins), so the document
// service and the API read one list and a server URL ending in `//` alike. The settings tests read
// its answer, as they build the router through appContextOptions, so dropping a hand-off here
// fails a case (TestDocumentDepsCarryEveryBootSetting, TestDocumentDepsReadLinksAsTheAPIDoes).
func documentDeps(boot bootConfig, serverURL string, built docs.Deps) docs.Deps {
	built.Settle = boot.SettleDelay
	built.MarkWait = boot.MarkWait
	built.UnrecordedMarkTTL = boot.UnrecordedMarkTTL
	built.RoomQueryDeadline = boot.RoomQueryDeadline
	built.EditNoticeQuiet = boot.EditNoticeQuiet
	built.MaxLiveRooms = boot.MaxLiveRooms
	built.MaxDocConnections = boot.MaxDocConnections
	built.TestHooks = boot.TestHooksEnabled
	built.Origins = text.ServerOrigins(serverURL, boot.ServedOrigins, boot.FormerOrigins)
	return built
}

// bootClock bounds a boot repair pass and each read of the keyword fill's deferral line
// (searchFillTableHoldsRow). A test can move the bound on a fake clock.
type bootClock interface {
	WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc)
}

// appContextOptions is what main hands routes.BuildAppContext: built, what main made from the
// configuration, with every setting the router takes from boot filled in. The settings tests build
// the router through it, so dropping any hand-off here fails a case.
func appContextOptions(boot bootConfig, built routes.AppContextOptions) routes.AppContextOptions {
	built.Decider = newDecider(boot.Decision)
	built.SignInRule = signInRule(boot)
	built.AgentTokens = boot.AgentTokens
	built.Admins = boot.Admins
	built.AccessAccounts = boot.AccessAccounts
	built.NewIssueLabel = boot.NewIssueLabel
	built.NewIssueSession = boot.NewIssueSession
	built.ServedOrigins = boot.ServedOrigins
	built.FormerOrigins = boot.FormerOrigins
	built.ConversationFrameOrigins = boot.ConversationFrameOrigins
	built.TrustedProxyRanges = boot.TrustedProxyRanges
	built.InsecureCookie = boot.InsecureCookie
	built.EnvoyURL = boot.EnvoyURL
	built.EnvoyToken = boot.EnvoyToken
	built.EnvoyAccountTokenFile = boot.EnvoyAccountTokenFile
	built.EnvoyGoogleAudience = boot.EnvoyGoogleAudience
	built.EnvoyCallDeadline = boot.EnvoyCallDeadline
	built.GitHubAPIBase = boot.GitHubAPIBase
	built.ResultsGitHubTokenSource = boot.ResultsGitHubTokenSource
	// The link names the App main loaded: DISPATCH_APP_CLIENT_ID's client id where it is set,
	// which the App's own client id then is, and app.json's where only that file names the App.
	built.GitHubLink = boot.GitHubLink
	if built.GitHubLink.ClientID == "" && built.App != nil {
		built.GitHubLink.ClientID = built.App.ClientID
	}
	built.AgentSecretsURL = boot.AgentSecretsURL
	built.AgentSecretsTokenFile = boot.AgentSecretsTokenFile
	built.IssueCreateScope = boot.IssueCreateScope
	built.OutageIssueProjects = boot.OutageIssueProjects
	built.ProjectRepositoryReaders = boot.ProjectRepositoryReaders
	built.ExclusionRosterReaders = boot.ExclusionRosterReaders
	built.SearchHedgeAfter = boot.SearchHedgeAfter
	// A search walks meaning_vectors only where DISPATCH_MEANING_VECTOR_ARMS is on, through the
	// residency configureRuntime made, which startStoreLoops prewarms (api.RunMeaningVectorPrewarm).
	// Off, the residency is nil, a server with no arm (api.Deps.MeaningVectors), whatever the caller
	// handed in.
	if !boot.MeaningVectorArms {
		built.MeaningVectors = nil
	}
	// main starts the search items worker (startStoreLoops, api.RunSearchItemsWorker) before it
	// serves, in every process, so no search drains the queue itself (api.Deps.SearchItemsWorkerRuns).
	built.SearchItemsWorkerRuns = true
	built.TestHooksEnabled = boot.TestHooksEnabled
	built.BeforeDeliveryCommit = beforeDeliveryCommit(boot.DeliveryCommit)
	built.RouteRosterTTL = boot.RouteRosterTTL
	built.CredentialCheck = boot.CredentialCheck
	built.ListenerTakeoverWindow = boot.ListenerTakeoverWindow
	built.DefineBound = boot.DefineBound
	built.GoingFrozenSearch = boot.GoingFrozenSearch
	built.GoingRunEvents = api.NewGoingRunEventSignal()
	built.HorizonStallAfter = boot.HorizonStallAfter
	built.HorizonWarnEvery = boot.HorizonWarnEvery
	built.ListenerRosterUncached = boot.ListenerRosterUncached
	built.DevSignIn = boot.DevSignIn
	built.APIV1End = boot.APIV1End
	built.RUM = boot.RUM
	built.LargeFileStorage = boot.LargeFileStorage
	// The store's views are read as DISPATCH_CLICKHOUSE_READ_USER; a boot that names no read user
	// reads none, and its board and pages say telemetry is not configured.
	built.Telemetry = telemetry.NewReader(boot.ClickHouse)
	return built
}
