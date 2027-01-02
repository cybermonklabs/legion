package main

import (
	"context"
	"io"
	"log/slog"
	runtimemetrics "runtime/metrics"
	"time"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/github"

	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"

	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/dashboard"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/githubfacts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/modelpace"
	"github.com/sjawhar/envoy/internal/dispatch/platform/serverlog"
	"github.com/sjawhar/envoy/internal/dispatch/podview"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/redact"
	"golang.org/x/oauth2/google"
)

func newDispatchGitHubCounter(output io.Writer) *githubrate.Counter {
	counter := githubrate.NewCounter()
	counter.SetUntaggedLog(slog.New(serverlog.NewHandler(output)))
	return counter
}

func (startup *startupState) countGitHubCalls() *githubrate.Counter {
	counter := newDispatchGitHubCounter(startup.diagnostics)
	counter.SetReceiptStream(githubrate.NewReceiptStream(githubrate.NativeIdentity("dispatch", buildCommit),
		slog.New(serverlog.NewHandler(startup.diagnostics)), time.Now))
	return counter
}

func (startup *startupState) prepareServices() {
	boot, dataDir, runner := startup.boot, startup.dataDir, &startup.runner
	database, serverURL := startup.database, startup.serverURL
	signIn := signInFlow(boot)
	if signIn != nil && runner.allows(jobSignIn) {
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
	identityCache := identity.NewCache(clock.Real())
	requestIdentity := requestIdentityFor(boot, signingKey, people, sessions, signIn, identityCache)
	var passkeys *identity.Passkeys
	if browser, ok := requestIdentity.(identity.CookieIdentity); ok {
		origins, err := routes.PasskeyOrigins(serverURL, boot.ServedOrigins)
		if err == nil {
			passkeys, err = identity.NewPasskeys(origins, database.Pool,
				app.Invitations{Pool: database.Pool}, signInRule(boot))
		}
		if err != nil {
			slog.Error("dispatch: configure passkey origins", "error", err)
			startup.exitBoot()
		}
		passkeys.Cache = identityCache
		if browser.Membership != nil {
			browser.Membership.Passkeys = passkeys
		}
		requestIdentity = browser
	}

	broker := newBroker(boot.RecipientsByLookup)
	startup.stopCount = broker.Count(startup.met, database.Pool)
	broker.TimeDeliveries(events.NewLiveDelivery(startup.met, clock.Real()))
	documentService, documentOrigins := newDocumentService(boot, serverURL, docs.Deps{
		Store:       database,
		Events:      broker,
		Identity:    requestIdentity,
		BuildCommit: buildCommit,
		ProcessID:   database.Pool.Identity().String(),
		Metrics:     startup.met,
		Rooms:       startup.connectRooms(signingKey),
		RoomSeal:    startup.roomSeal(signingKey),
	})
	if err := applyRoomSettings(boot, documentService); err != nil {
		slog.Error("dispatch: apply the test process's room settings", "error", err)
		startup.exitBoot()
	}
	logProcessRoles(startup.ctx, boot, len(startup.declaredCallers), documentService.ProcessID())
	specForm, err := documents.NewSpecForm(boot.SpecRoots, documentOrigins, documentService)
	if err != nil {
		slog.Error("dispatch: read the roots of The Spec", "error", err)
		startup.exitBoot()
	}
	publishRoomFigures(documentService)
	startup.signIn = signIn
	startup.passkeys = passkeys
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
	appCfg, agentStream := startup.appCfg, startup.agentStream
	fileStore, serviceTokens := startup.fileStore, startup.serviceTokens
	mergeWindow, met := startup.mergeWindow, startup.met
	var embedder embed.Embedder
	if !boot.skipsEmbedder() {
		client, err := newEmbedder(ctx, boot.Embedder)
		if err != nil {
			slog.Error("dispatch: build the embedder", "error", err)
			startup.exitBoot()
		}
		embedder = client
	}
	hedge, keepWarm := newQueryHedge(boot.Embedder, embedder), newKeepWarmTarget(boot.Embedder, embedder)

	pacer := modelpace.New(modelpace.Config{Quotas: boot.Writing.DeploymentQuotas})
	answerer, changeWriter, err := newAnswerer(boot.Writing.CommandBarModel, pacer)
	if err != nil {
		slog.Error("dispatch: build the answerer", "error", err)
		startup.exitBoot()
	}
	rewriteDefine, err := newRewriteDefine(boot.Writing, pacer)
	if err != nil {
		slog.Error("dispatch: build Rewrite and Define", "error", err)
		startup.exitBoot()
	}
	askCompare, err := newAskCompare(boot.Writing.AskCompareModel, pacer)
	if err != nil {
		slog.Error("dispatch: build the ask comparison", "error", err)
		startup.exitBoot()
	}
	gitHubCalls := startup.countGitHubCalls()
	startup.gitHubCalls = gitHubCalls
	gitHubCalls.SetAccumulator(githubrate.NewAccumulator(dispatchGitHubCallers...), false)
	startup.runner.startJob(jobGitHubCallReceipts, func() { gitHubCalls.ReceiptStream().Run(ctx) })
	gitHubConditional := githubapp.NewConditionalReads()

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
		Passkeys:       startup.passkeys,
		Store:          database,
		Requests:       startup.requests,
		ServerURL:      serverURL,
		Docs:           documentService,
		SpecForm:       &specForm,
		Embedder:       embedder,
		HedgeEmbedder:  hedge,
		Events:         broker,
		App:            appCfg,
		GitHubRate:     gitHubCalls,
		AgentStream:    agentStream,
		AgentRelay:     startup.agentRelay,
		PostsDepsInput: startup.postsDeps(),
		EnvoyDirectory: startup.envoyDirectory,
		Files:          fileStore,
		Lifetime:       ctx,
		RewriteDefine:  rewriteDefine,
		AskCompare:     askCompare,
		GitHubFacts:    githubfacts.Store{DB: database.Pool},
	}
	startup.meaningVectorResidency = searchkit.NewMeaningVectorResidency()
	searchkit.RegisterMeaningGraphMisses(met, startup.meaningVectorResidency)
	slog.Info("dispatch: session copies on Dispatch's own form", "enabled", bool(boot.SessionCopyForm))
	if keepWarm != nil {
		built.EmbedKeepWarmInterval, built.EmbedKeepWarmIdentity = boot.Embedder.KeepWarmInterval, keepWarm.Identity()
	}
	built.GitHubConditional = gitHubConditional
	built.AwaitPrivateListed = startup.awaitPrivateListed
	testHookModels(&built, boot.Writing, pacer, startup.exitBoot)
	built.MergeWindowRepos = mergeWindow
	built.MergeWindowQueueCaps = boot.MergeWindowQueueCaps
	if boot.MergeWindowWorkerURL != "" {
		built.ConflictWorker = conflicts.NewClient(boot.MergeWindowWorkerURL, nil)
	}
	if serviceTokens != nil {
		built.OIDC = serviceTokens
	}
	if answerer != nil {
		built.Answerer = answerer
		built.ChangeWriter = changeWriter
		built.AnswerModel = boot.Writing.CommandBarModel.Deployment
	}
	if boot.PodView.Enabled() {
		client, err := google.DefaultClient(ctx, podview.Scope)
		if err != nil {
			slog.Error("dispatch: find the Google credential the pod view reads with", "error", err)
			startup.exitBoot()
		}
		boot.PodView.PersonDomain = boot.SignInDomain
		built.PodView = podview.New(ctx, boot.PodView, client, time.Now, database.Pool)
	}
	brokerTokens, err := brokerTokenVerifier(boot, database, serverURL)
	if err != nil {
		slog.Error("dispatch: build the broker access-token verifier", "error", err)
		startup.exitBoot()
	}
	built.BrokerTokens = brokerTokens
	database.Pool.RegisterGitHubGraphQLMetrics(met)
	database.Pool.RegisterMeaningVectorRepeatMetrics(met)
	database.Pool.RegisterTurnMetrics(met)
	registerStreamMetric(met, startup.presence)
	met.NewGaugeFunc("envoy_dispatch_question_blocks_cache_entries", "Number of cached (document, version) entries in the question-blocks cache", func() int64 {
		entries, _ := refs.DefaultQuestionBlocksCache().Stats()
		return int64(entries)
	})
	met.NewGaugeFunc("envoy_dispatch_question_blocks_cache_bytes", "Estimated bytes held in the question-blocks cache", func() int64 {
		_, approxBytes := refs.DefaultQuestionBlocksCache().Stats()
		return approxBytes
	})
	met.NewGaugeFunc("envoy_dispatch_live_heap_bytes", "Bytes of this process's Go heap that the last collection found in use", func() int64 {
		heap := []runtimemetrics.Sample{{Name: "/gc/heap/live:bytes"}}
		runtimemetrics.Read(heap)
		return int64(heap[0].Value.Uint64())
	})

	ciphertoken.RegisterGauges(met, "envoy_dispatch", "this process", func() *ciphertoken.Verifier { return brokerTokens })

	built.Metrics = met
	shares := accesslog.NewShares(met, clock.Real())
	built.Shares = shares
	github.RegisterGitHubCalls(met, gitHubCalls)
	if brokerTokens != nil {
		slog.Info("dispatch: deciding access tokens the secrets broker issued", "broker", redact.URL(boot.AgentSecretsURL))
	}
	startup.embedder = embedder
	startup.keepWarm = keepWarm
	startup.githubRatePublications = newGitHubRatePublications(met)
	startup.gitHubConditional = gitHubConditional
	startup.serving = make(chan struct{})
	startup.built = built
	startup.shares = shares
}

func newDocumentService(boot bootConfig, serverURL string, built docs.Deps) (*docs.Service, text.Origins) {
	deps := documentDeps(boot, serverURL, built)
	return docs.New(deps), deps.Origins
}

func documentDeps(boot bootConfig, serverURL string, built docs.Deps) docs.Deps {
	built.Settle = boot.SettleDelay
	built.SettlementResumePeriod = boot.SettlementResumePeriod
	built.MarkWait = boot.MarkWait
	built.UnrecordedMarkTTL = boot.UnrecordedMarkTTL
	built.RoomQueryDeadline = boot.RoomQueryDeadline
	built.StoreDeliveryLimit = boot.StoreDeliveryLimit
	built.EditNoticeQuiet = boot.EditNoticeQuiet
	built.MaxDocConnections = boot.MaxDocConnections
	built.OpenDocumentsLimit = boot.OpenDocumentsLimit
	documentTestHooks(boot, &built)
	built.Origins = text.ServerOrigins(serverURL, boot.ServedOrigins, boot.FormerOrigins)
	return built
}

type bootClock interface {
	WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc)
}

func appContextOptions(boot bootConfig, built routes.AppContextOptions) routes.AppContextOptions {
	built.Decider = newDecider(boot.Decision)
	built.SignInRule = signInRule(boot)
	built.AgentTokens = boot.AgentTokens
	built.Admins = boot.Admins
	built.AccessAccounts = boot.AccessAccounts
	built.PrivacyStores = boot.PrivacyStores
	built.PrivateSwitch = boot.PrivateSwitch
	built.NewIssueLabel = boot.NewIssueLabel
	built.NewIssueSession = boot.NewIssueSession
	built.ServedOrigins = boot.ServedOrigins
	built.FormerOrigins = boot.FormerOrigins
	built.PushPublicKey = boot.Push.publicKey
	built.PushEndpointOrigins = boot.Push.endpointOrigins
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
	built.GitHubLink = boot.GitHubLink
	if built.GitHubLink.ClientID == "" && built.App != nil {
		built.GitHubLink.ClientID = built.App.ClientID
	}
	built.AgentSecretsURL = boot.AgentSecretsURL
	built.AgentSecretsTokenFile = boot.AgentSecretsTokenFile
	built.InvocationsDeclared = boot.InvocationsDeclared
	built.ConversationTreeOff = boot.ConversationTreeOff
	built.IssueCreateScope = boot.IssueCreateScope
	built.AllowOmittedArchitectSession = !boot.RequireOutsideTaskSession
	built.OutageIssueProjects = boot.OutageIssueProjects
	built.ForwardMergeManualResults = boot.ForwardMergeManualResults
	built.DeployRecorderRows = boot.DeployRecorderRows
	built.DeployRecorderOrigin = boot.DeployRecorderOrigin
	built.ProjectRepositoryReaders = boot.ProjectRepositoryReaders
	built.SessionMoveConsumers = boot.SessionMoveConsumers
	built.SessionMoveLegacy = boot.SessionMoveLegacy
	built.ExclusionRosterReaders = boot.ExclusionRosterReaders
	if boot.MeaningVectorArms {
		built.MeaningVectorArms = core.MeaningVectorArmsOn
	}
	built.MeaningSlots = boot.MeaningSlots
	built.IssueStreamBound = boot.IssueStreamBound
	built.SearchAddedIssues = boot.SearchAddedIssues
	built.SearchReranking = boot.Reranker
	built.SearchOneKeywordList = boot.SearchOneKeywordList
	built.SearchOneListRestricted = boot.SearchOneListRestricted
	built.SearchLiveMean = boot.SearchLiveMean
	built.SearchItemsWorkerRuns = true
	appTestHooks(boot, &built)
	built.RouteRosterTTL = boot.RouteRosterTTL
	built.CredentialCheck = boot.CredentialCheck
	built.ListenerTakeoverWindow = boot.ListenerTakeoverWindow
	built.DefineBound = boot.DefineBound
	built.GoingRunEvents = going.NewGoingRunEventSignal()
	built.HorizonStallAfter = boot.HorizonStallAfter
	built.HorizonWarnEvery = boot.HorizonWarnEvery
	built.DevSignIn = boot.DevSignIn
	built.RUM = boot.RUM
	built.LargeFileStorage = boot.LargeFileStorage
	built.Telemetry = telemetry.NewReader(boot.ClickHouse)
	built.DispatchChecks = dispatchChecks(boot)
	return built
}

func dispatchChecks(boot bootConfig) cievents.DispatchChecks {
	return cievents.DispatchChecks{VerdictAppID: boot.VerdictAppID}
}

// postsDeps is what the API needs to send comments and messages, and to take the replies to them. A process
// without the worker role has no role sender, and still takes the replies to what the role service sent.
func (state *startupState) postsDeps() conversations.PostsDepsInput {
	return conversations.PostsDepsInput{
		AgentPublisher: state.agentPublisher, SessionCopyForm: state.boot.SessionCopyForm,
		RoleSender: state.roleSender, RolesAtService: state.boot.RoleDelivery == roleDeliveryService,
	}
}

func newBroker(recipientsByLookup bool) *events.Broker {
	if recipientsByLookup {
		return events.NewBroker().LeaveRecipients()
	}
	return events.NewBroker()
}
