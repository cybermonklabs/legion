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
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/redact"
)

func newDispatchGitHubCounter(output io.Writer) *githubrate.Counter {
	counter := githubrate.NewCounter()
	counter.SetUntaggedLog(slog.New(slog.NewJSONHandler(output, nil)))
	return counter
}

func (startup *startupState) prepareServices() {
	boot, ctx, dataDir := startup.boot, startup.ctx, startup.dataDir
	database, serverURL := startup.database, startup.serverURL
	// INFRA-555: neither issuer is read at boot. The sign-in issuer's code flow and the
	// service-account token verifier each discover their issuer in the background from here, and
	// until then what needs one answers 503 (SIGNIN_UNAVAILABLE, OIDC_ISSUER_UNAVAILABLE) while
	// everything else serves; /healthz reports each as `signin` and `service_tokens`.
	signIn := signInFlow(boot)
	if signIn != nil {
		signInRule(boot).BootLog(boot.SignInIssuer, boot.SignInClientID)
		// Boot pass with retries.
		go signIn.Run(ctx)
	}

	people, signingKey, err := openPeople(boot, dataDir, database.Pool, signIn)
	if err != nil {
		slog.Error("dispatch: load signing key", "error", err)
		os.Exit(1)
	}
	// Boot pass (unleased).
	retirePlainRefreshTokens(ctx, people, clock.Real(), plainRefreshTokenRetireTimeout)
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
	// The restoration main runs after this stage (restoreDecidedWordings) schedules settlements,
	// whose version writes carry approvals, before the API is built: the form of The Spec is built
	// first, and sets its gate on the service, so no carry passes it (api.NewSpecForm). The form
	// reads links against the service's own list of origins. The API judges with this same form.
	specForm, err := api.NewSpecForm(boot.SpecRoots, documentOrigins, documentService)
	if err != nil {
		slog.Error("dispatch: read the roots of The Spec", "error", err)
		os.Exit(1)
	}
	publishRoomFigures(documentService)
	// The decisions step's second phase writes the issues' documents through this service: the
	// restore of the answered asks that left their specs and the conversion of the decisions
	// documents, on the step's tick, which startStoreLoops starts.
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
	dashboardBuild, people, sessions := startup.dashboardBuild, startup.people, startup.sessions
	requestIdentity, identityCache, signIn := startup.requestIdentity, startup.identityCache, startup.signIn
	database, serverURL, documentService := startup.database, startup.serverURL, startup.documentService
	specForm, broker := startup.specForm, startup.broker
	appCfg, agentStream, agentPublisher := startup.appCfg, startup.agentStream, startup.agentPublisher
	fileStore, serviceTokens := startup.fileStore, startup.serviceTokens
	mergeWindow := startup.mergeWindow
	// embedder is nil (meaning search off, search answers keyword-only and says so) when Bedrock,
	// the default place, finds no AWS region/credentials at boot - a CI job or a devbox with no
	// AWS_REGION set - which newEmbedder logs as a warning rather than a reason to refuse to boot.
	// DISPATCH_TEST_EMBEDDER_OFF=1 is the same nil without that check, for a test process that
	// does have the variables and no model service to spend them on.
	var embedder embed.Embedder
	if boot.EmbedderOff {
		slog.Warn("dispatch: meaning search unavailable", "error", "DISPATCH_TEST_EMBEDDER_OFF=1")
	} else {
		client, err := newEmbedder(ctx, boot.Embedder)
		if err != nil {
			slog.Error("dispatch: build the embedder", "error", err)
			os.Exit(1)
		}
		embedder = client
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
		os.Exit(1)
	}
	// Rewrite and Define are nil where their model group is unset, which
	// newRewriteDefine logs, and on whenever it is set.
	rewriteDefine, err := newRewriteDefine(boot.Writing, pacer)
	if err != nil {
		slog.Error("dispatch: build Rewrite and Define", "error", err)
		os.Exit(1)
	}
	// The models a test request may name (DISPATCH_TEST_MODELS, under the test hooks alone).
	testModels, err := newTestModels(boot.Writing, pacer)
	if err != nil {
		slog.Error("dispatch: build the test models", "error", err)
		os.Exit(1)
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
		DashboardEntry: dashboardBuild.Entry,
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
		os.Exit(1)
	}
	built.BrokerTokens = brokerTokens
	// The registry /metrics serves (dispatchHandler), built whether or not NATS is configured:
	// the probe answers from the moment the server does, and a process with no bus simply leaves
	// the outbox's counter at zero. The API adds the gauges of the mention sends it holds behind
	// an earlier event to it (api.Deps.Metrics), and the outbox those of its fallback copies.
	met := metrics.New()
	database.Pool.RegisterGitHubGraphQLMetrics(met)
	registerStreamMetric(met, startup.presence)
	met.NewGaugeFunc("envoy_dispatch_question_blocks_cache_entries", "Number of cached (document, version) entries in the question-blocks cache", func() int64 {
		entries, _ := refs.DefaultQuestionBlocksCache().Stats()
		return int64(entries)
	})
	met.NewGaugeFunc("envoy_dispatch_question_blocks_cache_bytes", "Estimated bytes held in the question-blocks cache", func() int64 {
		_, approxBytes := refs.DefaultQuestionBlocksCache().Stats()
		return approxBytes
	})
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
	startup.answersLatency = answersLatency
	// serving is closed once this process serves (serve, once the registry of live server processes
	// admits it). The keyword fill, which pauses on answersLatency, takes nothing and writes nothing
	// before, since a process that does not serve times no answers read, so it is made here, before
	// prepareServer starts it.
	startup.serving = make(chan struct{})
	startup.built = built
	startup.met = met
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
	built.TestBootID = boot.TestBootID
	built.Origins = text.ServerOrigins(serverURL, boot.ServedOrigins, boot.FormerOrigins)
	return built
}

// decidedWordingRestoreTimeout bounds the boot's restoration of decided asks' wordings. On the
// 2026-10-11 production dump (3,739 asks, 82,153 events) the restoration and its marking of the
// documents it leaves owed took 0.17-0.77 s.
const decidedWordingRestoreTimeout = 30 * time.Second

// restoreDecidedWordings is the boot's restoration of the wording each decided ask was decided on,
// where a task of an earlier release reworded it, and its marking owed of each such block ask's own
// document and copies (docs.Service.RestoreDecidedWordings), bounded by timeout. Each ask it
// restored has its own line; this logs their count and the copies' count. A restoration that fails
// or runs out of time is logged and the start goes on, since each document's next settlement
// restores its own asks.
func restoreDecidedWordings(ctx context.Context, documents *docs.Service, timeout time.Duration) {
	bootTask(ctx, clock.Real(), timeout, "dispatch: restore decided asks' wordings", "dispatch: restored decided asks' wordings",
		func(ctx context.Context) ([]any, error) {
			restored, copies, err := documents.RestoreDecidedWordings(ctx)
			if err != nil {
				return nil, err
			}
			return []any{"restored", restored, "copies", copies}, nil
		})
}

const reviewContentHashFillTimeout = 30 * time.Second

// fillReviewContentHashes pins reviews from before the hash columns were added.
func fillReviewContentHashes(ctx context.Context, pool *store.Pool, timeout time.Duration) {
	bootTask(ctx, clock.Real(), timeout, "dispatch: fill reviews' content hashes", "dispatch: filled reviews' content hashes",
		func(ctx context.Context) ([]any, error) {
			result, err := docs.FillReviewContentHashes(ctx, pool)
			return []any{"filled", result.Filled, "unhashable", result.Unhashable}, err
		})
}

// narrowWideIssueSearch narrows each issue row stored over the single-row bound before the server
// serves (api.NarrowWideIssueSearchAtBoot): no write this build makes of such a row may enter its
// whole vector, so a boot that cannot finish it ends, and the next boot narrows what is left. It
// answers false for a stop, which ends the boot cleanly.
func narrowWideIssueSearch(ctx context.Context, database *store.Store) bool {
	started := time.Now()
	narrowed, err := api.NarrowWideIssueSearchAtBoot(ctx, database)
	if err != nil {
		if ctx.Err() != nil {
			slog.Info("dispatch: stopped while narrowing the issue rows over the single-row bound")
			return false
		}
		slog.Error("dispatch: narrow the issue rows over the single-row bound", "narrowed", narrowed, "error", err)
		os.Exit(1)
	}
	slog.Info("dispatch: narrowed the issue rows over the single-row bound", "narrowed", narrowed,
		"elapsed_ms", time.Since(started).Milliseconds())
	return true
}

// issueAskRepairBootTimeout bounds the boot's repair of the asks of closed and reopened issues.
// Each issue commits on its own, so a repair cut short keeps what it repaired, and the interval
// pass (api.RunIssueAskRepair) repairs what it left.
const issueAskRepairBootTimeout = 30 * time.Second

// repairIssueAsks is the boot's repair of the asks a close or a reopen by a release older than
// the withdrawal left (api.RepairIssueAsks), bounded by timeout: open asks on closed issues are
// withdrawn, and withdrawn asks on open issues are restored. It sweeps only the closed issues'
// documents marked owing a settlement within the last api.IssueAskRepairInterval, so a boot does
// not read every closed issue's documents before it serves; the interval pass's first run sweeps
// them all. Each issue it repairs has its own line; this logs the counts. A repair that fails or
// runs out of time is logged and the start goes on, since api.RunIssueAskRepair repairs the rest
// every api.IssueAskRepairInterval.
func repairIssueAsks(ctx context.Context, deps api.Deps, timeout time.Duration) {
	bootTask(ctx, clock.Real(), timeout, "dispatch: repair the asks of closed and reopened issues", "dispatch: repaired the asks of closed and reopened issues",
		func(ctx context.Context) ([]any, error) {
			markedSince := time.Now().Add(-api.IssueAskRepairInterval)
			repair, err := api.RepairIssueAsks(ctx, deps, &markedSince)
			return repair.LogArgs(), err
		})
}

// bootTask runs task, a repair the boot makes before it serves, bounded by timeout on clk, and logs
// what it reports: the counts task returns under done at INFO, or, when task fails or runs out of
// time, those counts and the error under failed at ERROR. Document refusal chains use a safe
// group that also retains joined operational causes; other errors keep their full diagnostics.
// Either way the start goes on.
func bootTask(ctx context.Context, clk bootClock, timeout time.Duration, failed, done string, task func(context.Context) ([]any, error)) {
	taskCtx, cancel := clk.WithTimeout(ctx, timeout)
	defer cancel()
	counts, err := task(taskCtx)
	if err != nil {
		logged := slog.AnyValue(err)
		if docs.RefusalClass(err) != "" {
			logged = docs.LoggedFault(err)
		}
		slog.Error(failed, append(counts, "error", logged)...)
		return
	}
	slog.Info(done, counts...)
}

// bootClock is the clock a boot task's bound runs on, and each read of the keyword fill's deferral
// line (searchFillTableHoldsRow), a narrowing of clock.Clock: clock.Real in main, and a
// clocktest.Fake in a test, which moves a bound or never moves it.
type bootClock interface {
	WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc)
}

// appContextOptions is what main hands routes.BuildAppContext: built, what main made from the
// configuration, with every setting the router takes from boot filled in. The settings tests build
// the router through it, so dropping any hand-off here fails a case.
func appContextOptions(boot bootConfig, built routes.AppContextOptions) routes.AppContextOptions {
	built.SignInRule = signInRule(boot)
	built.AgentTokens = boot.AgentTokens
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
	// The link names the App main loaded: DISPATCH_APP_CLIENT_ID's client id where it is set,
	// which the App's own client id then is, and app.json's where only that file names the App.
	built.GitHubLink = boot.GitHubLink
	if built.GitHubLink.ClientID == "" && built.App != nil {
		built.GitHubLink.ClientID = built.App.ClientID
	}
	built.AgentSecretsURL = boot.AgentSecretsURL
	built.AgentSecretsTokenFile = boot.AgentSecretsTokenFile
	built.IssueCreateScope = boot.IssueCreateScope
	built.ProjectRepositoryReaders = boot.ProjectRepositoryReaders
	built.ExclusionRosterReaders = boot.ExclusionRosterReaders
	built.SearchHedgeAfter = boot.SearchHedgeAfter
	// main starts the search items worker (startStoreLoops, api.RunSearchItemsWorker) before it
	// serves, in every process, so no search drains the queue itself (api.Deps.SearchItemsWorkerRuns).
	built.SearchItemsWorkerRuns = true
	built.TestHooksEnabled = boot.TestHooksEnabled
	built.TestBootID = boot.TestBootID
	built.RouteRosterTTL = boot.RouteRosterTTL
	built.CredentialCheck = boot.CredentialCheck
	built.ListenerTakeoverWindow = boot.ListenerTakeoverWindow
	built.DefineBound = boot.DefineBound
	built.GoingFrozenSearch = boot.GoingFrozenSearch
	built.HorizonStallAfter = boot.HorizonStallAfter
	built.HorizonWarnEvery = boot.HorizonWarnEvery
	built.ListenerRosterUncached = boot.ListenerRosterUncached
	built.OutboxPublishes = !boot.NATSDisabled
	built.DevSignIn = boot.DevSignIn
	built.APIV1End = boot.APIV1End
	built.RUM = boot.RUM
	built.LargeFileStorage = boot.LargeFileStorage
	return built
}
