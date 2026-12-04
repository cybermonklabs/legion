package main

import (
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
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/redact"
)

func (startup *startupState) prepareServices() {
	boot, ctx, dataDir := startup.boot, startup.ctx, startup.dataDir
	database, serverURL := startup.database, startup.serverURL
	renamePairs, renamesErr := startup.renamePairs, startup.renamesErr
	// INFRA-555: neither issuer is read at boot. The sign-in issuer's code flow and the
	// service-account token verifier each discover their issuer in the background from here, and
	// until then what needs one answers 503 (SIGNIN_UNAVAILABLE, OIDC_ISSUER_UNAVAILABLE) while
	// everything else serves; /healthz reports each as `signin` and `service_tokens`.
	signIn := signInFlow(boot)
	if signIn != nil {
		signInRule(boot).BootLog(boot.SignInIssuer, boot.SignInClientID)
		go signIn.Run(ctx)
	}

	people, signingKey, err := openPeople(boot, dataDir, database.Pool, signIn)
	if err != nil {
		slog.Error("dispatch: load signing key", "error", err)
		os.Exit(1)
	}
	retirePlainRefreshTokens(ctx, people, clock.Real(), plainRefreshTokenRetireTimeout)
	sessions := store.NewPgSessionStore(database.Pool)

	if boot.IdentityHeader != "" {
		slog.Warn("dispatch: using test/local header identity", "header", boot.IdentityHeader)
	}
	if boot.IAPAudience != "" {
		slog.Info("dispatch: naming people from Identity-Aware Proxy's signed assertion", "audience", boot.IAPAudience, "keys", boot.IAPKeySetURL, "domain", boot.SignInDomain)
	}
	requestIdentity := requestIdentityFor(boot, signingKey, people, sessions, signIn)

	broker := events.NewBroker()
	documentService, documentOrigins := newDocumentService(boot, serverURL, docs.Deps{
		Store:       database,
		Events:      broker,
		Identity:    requestIdentity,
		BuildCommit: buildCommit,
	})
	// The restoration below schedules settlements, whose version writes carry approvals, before
	// the API is built: the form of The Spec is built first, and sets its gate on the service, so
	// no carry passes it (api.NewSpecForm). The form reads links against the service's own list of
	// origins. The API judges with this same form.
	specForm, err := api.NewSpecForm(boot.SpecRoots, documentOrigins, documentService)
	if err != nil {
		slog.Error("dispatch: read the roots of The Spec", "error", err)
		os.Exit(1)
	}
	publishRoomFigures(documentService)
	restoreDecidedWordings(ctx, documentService, decidedWordingRestoreTimeout)
	fillReviewContentHashes(ctx, database.Pool, reviewContentHashFillTimeout)
	renameRepositories(ctx, database.Pool, renamePairs, renamesErr, repoRenamePassTimeout)

	serviceTokens := serviceTokenVerifier(boot)
	if serviceTokens != nil {
		logServiceTokens(boot)
		go serviceTokens.Run(ctx)
	}
	startup.signIn = signIn
	startup.people = people
	startup.signingKey = signingKey
	startup.sessions = sessions
	startup.requestIdentity = requestIdentity
	startup.broker = broker
	startup.documentService = documentService
	startup.specForm = specForm
	startup.serviceTokens = serviceTokens
}

func (startup *startupState) configureRuntime() {
	boot, ctx := startup.boot, startup.ctx
	signingKey, webDistDir := startup.signingKey, startup.webDistDir
	dashboardBuild, people, sessions := startup.dashboardBuild, startup.people, startup.sessions
	requestIdentity, signIn := startup.requestIdentity, startup.signIn
	database, serverURL, documentService := startup.database, startup.serverURL, startup.documentService
	specForm, broker, renames := startup.specForm, startup.broker, startup.renames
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

	// answerer is nil where the deployment configured no model, which newAnswerer logs: the
	// server boots and says it cannot answer. A shape it could not build from is a refusal to
	// boot, as the embedder's is, since the deployment asked for a model and got none.
	answerer, err := newAnswerer(boot.Answerer)
	if err != nil {
		slog.Error("dispatch: build the answerer", "error", err)
		os.Exit(1)
	}
	// The process's one count of its own calls to GitHub, by installation, counter and caller
	// kind, which the two GitHub clients of the process that call with an installation token
	// count on, and the rate reading reports (runRateReading): the API's, which the architecture
	// importer and the delivery intakes and reconcile share, and the CI reconcile's. The webhook
	// redelivery sweep's client calls with the App's JWT alone, which GitHub charges to no
	// installation, so it counts on nothing.
	gitHubCalls := githubrate.NewCounter()

	// The answers reads this process serves, each timed from the moment it enters the route's
	// handler chain, as its access-log line times it: the API records them, and the keyword fill
	// (textversions.Run, below) pauses on them, so the two share this one Latency.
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
		SignIn:         signIn,
		Store:          database,
		ServerURL:      serverURL,
		Docs:           documentService,
		SpecForm:       &specForm,
		Embedder:       embedder,
		Events:         broker,
		Renames:        renames,
		App:            appCfg,
		GitHubRate:     gitHubCalls,
		AgentStream:    agentStream,
		AgentPublisher: agentPublisher,
		Files:          fileStore,
		Lifetime:       ctx,
		AnswersLatency: answersLatency,
	}
	// The API's Attributor owes the merge window the reads this process's does (mergeWindow).
	built.MergeWindowRepos = mergeWindow
	// Set only when configured: a nil *oidc.LazyVerifier in the interface field would read as a
	// configured verifier, and every JWT-shaped bearer would be sent to it.
	if serviceTokens != nil {
		built.OIDC = serviceTokens
	}
	// Set only when configured, for the reason above: a nil *going.Answerer in the interface
	// field would read as a model configured, and the capability route would say so.
	if answerer != nil {
		built.Answerer = answerer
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
	built.Metrics = met
	if brokerTokens != nil {
		slog.Info("dispatch: deciding access tokens the secrets broker issued", "broker", redact.URL(boot.AgentSecretsURL))
	}
	startup.embedder = embedder
	startup.gitHubCalls = gitHubCalls
	startup.answersLatency = answersLatency
	startup.built = built
	startup.met = met
}
