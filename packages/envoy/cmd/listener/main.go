package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/envconf"
	"github.com/sjawhar/envoy/internal/ghrename"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/listener/answer"
	"github.com/sjawhar/envoy/internal/listener/callers"
	"github.com/sjawhar/envoy/internal/listener/checkwait"
	"github.com/sjawhar/envoy/internal/listener/cirun"
	"github.com/sjawhar/envoy/internal/listener/legionregistry"
	"github.com/sjawhar/envoy/internal/listener/startup"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/mergestate"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/programcalls"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/webhook"
	"github.com/sjawhar/envoy/listenerconn"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenfd"
	"github.com/sjawhar/envoy/topology"
)

var processStart = time.Now()

const startTimeMetric = "envoy_listener_start_time_seconds"

type listenerDeps struct {
	client            *bus.Client
	clock             clock.Clock
	ciStore           *cistore.Store
	caches            []listenerCache
	legionAgents      *legionregistry.Registry
	legionKeyPolicy   callers.LegionKeyPolicy
	checkWaitShutdown context.Context
	programCalls      *programcalls.Front
}

func (d *listenerDeps) clk() clock.Clock {
	if d.clock == nil {
		return clock.Real()
	}
	return d.clock
}

var storeRequestWaitBuild string

func storeRequestWait() time.Duration {
	if storeRequestWaitBuild == "" {
		return 0
	}
	wait, err := time.ParseDuration(storeRequestWaitBuild)
	if err != nil || wait <= 0 {
		panic("main.storeRequestWaitBuild is " + strconv.Quote(storeRequestWaitBuild) + ", which is no positive duration")
	}
	return wait
}

func storeRequestWaitOr(bound time.Duration) time.Duration {
	if wait := storeRequestWait(); wait > 0 {
		return wait
	}
	return bound
}

type webhookRoute struct {
	path    string
	handler func(webhook.Publisher, webhook.CILane, *cistore.Store, webhook.MergeStateObserver, func(context.Context, string) (bool, error), *webhook.RepeatGuard, ...webhook.GitHubOption) http.Handler
}

const webhookBodyRefusedMetric = "envoy_webhook_body_refused_total"

func webhookRoutes(cfg *webhook.WebhookConfig, refused, ciLane *metrics.Counter, copySizes *metrics.Histogram, opts ...webhook.HandlerOption) []webhookRoute {
	bodies := bodybudget.NewBodyBudget(cfg.BodyBudget, refused)
	var routes []webhookRoute
	if github := cfg.GitHub; github != nil {
		routes = append(routes, webhookRoute{"/webhook/github", func(publisher webhook.Publisher, lane webhook.CILane, ciStore *cistore.Store, mergeState webhook.MergeStateObserver, followers func(context.Context, string) (bool, error), guard *webhook.RepeatGuard, copyOpts ...webhook.GitHubOption) http.Handler {
			return webhook.GitHubHandler(github.Secret, github.MentionTrigger, github.VerdictAppID, publisher, ciStore, bodies,
				append([]webhook.GitHubOption{
					webhook.WithCILane(lane, ciLane), webhook.WithStatusApp(github.MergeWindowAppID),
					webhook.WithMergeState(mergeState), webhook.WithCISessionFollowers(followers),
					webhook.WithGitHubRepeatGuard(guard),
					webhook.WithBodies(github.Bodies), webhook.WithRepositoryCache(github.RepositoryCache), webhook.WithCICopySizeHistogram(copySizes),
				}, copyOpts...)...)
		}})
	}
	if slack := cfg.Slack; slack != nil {
		routes = append(routes, webhookRoute{"/webhook/slack", func(publisher webhook.Publisher, _ webhook.CILane, _ *cistore.Store, _ webhook.MergeStateObserver, _ func(context.Context, string) (bool, error), guard *webhook.RepeatGuard, _ ...webhook.GitHubOption) http.Handler {
			return webhook.SlackHandler(slack.Secret, publisher, bodies, append(slices.Clip(opts), webhook.WithSlackRepeatGuard(guard))...)
		}})
	}
	return routes
}

func ciCopiesLine(github *webhook.GitHubWebhook) (string, []slog.Attr) {
	if !github.CICopies {
		return webhook.CICopiesEnvVar + " unset: no copy of a CI delivery is published on GitHub's lane", nil
	}
	line := webhook.CICopiesEnvVar + "=on: a copy of each CI delivery, the fields Dispatch reads, is also published on GitHub's lane, notifications.github.<owner>.<repo>.ci.<event>.<action>"
	if app := github.MergeWindowAppID; app != "" {
		return line + "; a status only when the merge window's App, status_app_id, delivered it", []slog.Attr{slog.String("status_app_id", app)}
	}
	return line + "; no status, since " + webhook.MergeWindowAppEnvVar + " is unset", nil
}

func newHTTPServer(handler http.Handler, readTimeout time.Duration) *http.Server {
	return &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: storeRequestWaitOr(listenerconn.FirstRequestLimit),
		ReadTimeout:       readTimeout,
		WriteTimeout:      storeRequestWaitOr(10 * time.Second),
		IdleTimeout:       listenerIdleTimeout,
	}
}

const listenerIdleTimeout = 650 * time.Second

func openWebhooks(gate *startup.Gate, hooks []webhookRoute, publisher webhook.Publisher, lane webhook.CILane, ciStore *cistore.Store, mergeState webhook.MergeStateObserver, followers func(context.Context, string) (bool, error), guard *webhook.RepeatGuard, copyOpts ...webhook.GitHubOption) {
	routes := answer.Routes{Mux: http.NewServeMux()}
	for _, hook := range hooks {
		routes.Handle(hook.path, hook.handler(publisher, lane, ciStore, mergeState, followers, guard, copyOpts...))
	}
	gate.Open(routes.Mux)
}

func openV1Routes(gate *startup.Gate, ready *listenerDeps, served *atomic.Pointer[listenerDeps], logger *logging.Logger, listeningAt time.Time) {
	routes := http.NewServeMux()
	registerV1Routes(routes, ready, logger)
	gate.Open(routes)
	served.Store(ready)
	logger.Info("envoy-listener /v1 open", slog.Int64("since_listening_ms", time.Since(listeningAt).Milliseconds()))
}

func v1API(auth callers.Auth, gate *startup.Gate, old *oldPrograms) http.Handler {
	return answer.CheckRefusalCodes(old.ahead(programcalls.RecordRefusals(auth.Logger, gate.Ahead(callers.Admit(auth, gate)))))
}

func registerV1Routes(mux *http.ServeMux, d *listenerDeps, logger *logging.Logger) {
	v1 := answer.Routes{Mux: mux}
	if d.programCalls != nil {
		d.programCalls.Register(v1)
	}
	d.legionAgents.Register(v1, d.legionKeyPolicy, logger)
	v1.HandleFunc("GET "+listenerwire.CheckWaitPath, checkwait.New(checkwait.Config{Client: d.client, Logger: logger, Stopping: d.checkWaitShutdown}))
	for _, pattern := range []string{"/v1", "/v1/"} {
		v1.HandleFunc(pattern, func(w http.ResponseWriter, _ *http.Request) {
			answer.Error(w, http.StatusNotFound, "not found")
		})
	}
}

func listenerInstance() (string, error) {
	if instance := os.Getenv("ENVOY_INSTANCE_ID"); instance != "" {
		return instance, nil
	}
	hostname, err := os.Hostname()
	if err != nil {
		return "", fmt.Errorf("instance: ENVOY_INSTANCE_ID is unset and the host name is unreadable: %w", err)
	}
	if hostname == "" {
		return "", errors.New("instance: ENVOY_INSTANCE_ID is unset and the host name is empty")
	}
	return hostname, nil
}

func listenerConnectOptions(cfg config.Service, instance string) []bus.ConnectOption {
	options := []bus.ConnectOption{
		bus.WithName("envoy-listener " + instance),
		bus.WithReplicas(cfg.NATSReplicas),
		bus.WithStreamMaxBytes(cfg.StreamMaxBytes),
		bus.WithStreamMessageTTL(cfg.NotificationsAllowMsgTTL),
		bus.WithInterestRetention(cfg.InterestRetention),
		bus.WithKeptBuckets(bus.ListenerBuckets()...),
		bus.WithKeptSearchesInTurn(),
		bus.WithStreamMessageReads(),
		bus.WithCopiedBucketNoGrantBackoff(listenerCopiedBucketNoGrantBackoff),
		bus.WithSilentCutDetection(),
		bus.WithSourceCheck(cfg.SourceCheck),
	}
	if listenerSilentCutPingInterval > 0 {
		options = append(options, bus.WithSilentCutPingInterval(listenerSilentCutPingInterval))
	}
	for _, option := range listenerRedialOptions() {
		options = append(options, option)
	}
	return options
}

var silentCutPingIntervalBuild string

const (
	listenerRedialMax    = 500 * time.Millisecond
	listenerShortRedials = 12
)

func listenerRedialOptions() []bus.DialOption {
	return []bus.DialOption{bus.WithPromptReconnect(), bus.WithRedialWait(listenerRedialWait)}
}

func listenerRedialWait(pass int, wait time.Duration) time.Duration {
	if pass > listenerShortRedials {
		return wait
	}
	return min(wait, listenerRedialMax)
}

var listenerSilentCutPingInterval = listenerBuildDuration("silentCutPingIntervalBuild", silentCutPingIntervalBuild, 0)

var copiedBucketNoGrantBackoffBuild string

var listenerCopiedBucketNoGrantBackoff = listenerBuildDuration("copiedBucketNoGrantBackoffBuild", copiedBucketNoGrantBackoffBuild, bus.CopiedBucketNoGrantBackoff)

var selfHealthIntervalBuild string

var listenerSelfHealthInterval = listenerBuildDuration("selfHealthIntervalBuild", selfHealthIntervalBuild, 30*time.Second)

const ciSummaryTick = time.Second

var ciSummaryTickBuild string

var listenerCISummaryTick = listenerBuildDuration("ciSummaryTickBuild", ciSummaryTickBuild, ciSummaryTick)

var (
	discoveryRetrySpacingBuild string
	discoveryRetryFirstBuild   string
)

var identityGiveUpBuild string

func listenerIdentityWaitArm(value string) oidc.WaitArm {
	if value == "" {
		return nil
	}
	giveUp, err := clock.ParseDeadline(value)
	if err != nil {
		panic("main.identityGiveUpBuild: " + err.Error())
	}
	return func(ctx context.Context, bound time.Duration) (context.Context, context.CancelFunc) {
		return giveUp.WithTimeout(clock.Real(), ctx, bound)
	}
}

var listenerDiscoveryOptions = func() []oidc.LazyOption {
	options := []oidc.LazyOption{
		oidc.WithDiscoveryRetrySpacing(listenerBuildDuration("discoveryRetrySpacingBuild", discoveryRetrySpacingBuild, 0)),
		oidc.WithDiscoveryRetryFirst(listenerBuildDuration("discoveryRetryFirstBuild", discoveryRetryFirstBuild, 0)),
	}
	if arm := listenerIdentityWaitArm(identityGiveUpBuild); arm != nil {
		options = append(options, oidc.WithWaitArm(arm))
	}
	return options
}()

var brokerTokenGiveUpBuild string

func listenerDeadlineWaitArm(name, value string) func(context.Context, time.Duration) (context.Context, context.CancelFunc) {
	if value == "" {
		return nil
	}
	giveUp, err := clock.ParseDeadline(value)
	if err != nil {
		panic("main." + name + ": " + err.Error())
	}
	return func(ctx context.Context, bound time.Duration) (context.Context, context.CancelFunc) {
		return giveUp.WithTimeout(clock.Real(), ctx, bound)
	}
}

func listenerBuildDuration(name, value string, fallback time.Duration) time.Duration {
	if value == "" {
		return fallback
	}
	d, err := time.ParseDuration(value)
	if err != nil || d <= 0 {
		panic("main." + name + " is " + strconv.Quote(value) + ", which is no positive duration")
	}
	return d
}

var retiredSettings = []string{"ENVOY_EDGE_PROJECTS", bus.ListenerRoleEnvVar}

func refuseRetiredSettings(getenv func(string) string) error {
	for _, name := range retiredSettings {
		if getenv(name) != "" {
			return fmt.Errorf("%s is set, and this release has no listener of that kind: run none there, or take the setting out", name)
		}
	}
	return nil
}

func main() {
	log.SetOutput(logging.MaskText(os.Stderr))
	instance, err := listenerInstance()
	if err != nil {
		log.Fatal(err)
	}
	eventline.Start(eventline.Listener, instance)
	if err := refuseRetiredSettings(os.Getenv); err != nil {
		fatalListener(err)
	}
	cfg, err := config.Load(9020)
	if err != nil {
		fatalListener(err)
	}
	logger := logging.New(cfg.MachineID, logging.WithInstance(instance))
	legionKeys, err := callers.LegionKeyPolicyFrom(os.Getenv)
	if err != nil {
		fatalListener(err)
	}
	logger.Info("listener legion key policy", slog.String("legion_key_policy", string(legionKeys)))
	dispatchEndpointsOn, err := dispatchEndpointsSetting(os.LookupEnv)
	if err != nil {
		fatalListener(err)
	}
	auth, err := callers.ReadAuth(os.Getenv, cfg, callers.Options{
		Discovery: listenerDiscoveryOptions, BrokerWait: listenerDeadlineWaitArm("brokerTokenGiveUpBuild", brokerTokenGiveUpBuild),
	}, logger)
	if err != nil {
		fatalListener(err)
	}
	besideDispatch, err := bus.ParseNoSessionConsumerGrant(os.Getenv(bus.NoSessionConsumerGrantEnvVar))
	if err != nil {
		fatalListener(err)
	}
	if besideDispatch && auth.Brokers != nil {
		fatalListener(fmt.Sprintf("%s=true with %s set: the listener holds no broker token to the private projects, so it may take none",
			bus.NoSessionConsumerGrantEnvVar, callers.EnvBrokerURL))
	}
	webhooks, err := webhook.LoadWebhookConfig()
	if err != nil {
		fatalListener(err)
	}
	intake, err := readIntakeSettings(os.LookupEnv)
	if err != nil {
		fatalListener(err)
	}
	if intake.enabled() && webhooks.GitHub == nil && webhooks.Slack == nil {
		fatalListener("cloud intake requires an enabled webhook route")
	}
	logger.Info(webhook.DescribeBodyBudget(webhooks.BodyBudget))
	renames, err := repositoryRenames(webhooks, os.Getenv)
	if err != nil {
		fatalListener(err)
	}
	if !renames.IsZero() {
		logger.Info("github repository renames: every envelope of the current repository is published a second time under the former name",
			slog.String("renames", renames.String()))
	}

	ln, proxyListener, err := listenSockets(cfg, logger)
	if err != nil {
		fatalListener(err)
	}
	profileServer, err := startProfileServer(cfg.ProfileAddress, logger)
	if err != nil {
		fatalListener(err)
	}

	var deps, v1Deps atomic.Pointer[listenerDeps]
	met := metrics.New()
	startSample := []metrics.GaugeSample{{Labels: [][2]string{{"machine", cfg.MachineID}}, Value: processStart.Unix()}}
	met.NewGaugeSetFunc(startTimeMetric, "When this listener process started, in Unix seconds, under its machine: every counter on this page counts from that moment", func() []metrics.GaugeSample { return startSample })
	auth.Brokers.RegisterMetrics(met)
	missing := &missingBuckets{}
	met.NewGaugeFunc("envoy_kv_buckets_missing", "Operator-managed KV buckets the listener last found missing", func() int64 { return int64(missing.count()) })
	auth.RegisterMetrics(met)
	endpointSeries := newDispatchEndpointSeries(met)

	unreadableSubjects := bus.RegisterUnreadableSubjects(met)
	start := startup.New(startup.Config{
		Logger: logger, Replicas: cfg.NATSReplicas, CredentialWait: listenerCredentialWait, RequestWait: storeRequestWait(),
		Options:   append(listenerConnectOptions(cfg, instance), bus.WithUnreadableSubjects(unreadableSubjects, "listener")),
		LookupEnv: os.LookupEnv, Clock: clock.Real(), Exit: exitListener, Fatal: fatalListener,
	})

	mux := http.NewServeMux()
	mux.Handle("/metrics", met.Handler())
	var endpoints atomic.Pointer[dispatchEndpoints]
	registerProbeRoutes(mux, &deps, missing, start, func(health *listenerwire.Health) {
		callers.IssuerHealth(auth, health)
		if dispatchEndpointsOn {
			serves := endpoints.Load().serves()
			health.DispatchEndpoints = &serves
		}
	})
	webhookGate, v1Gate := startup.NewGate("webhook", logger), startup.NewGate("v1", logger)
	hooks := webhookRoutes(webhooks,
		met.NewCounter(webhookBodyRefusedMetric, "Webhook deliveries answered 503 because their body found no room in the listener's webhook body budget within the route's room wait, by route path"),
		met.NewCounter(cirun.LaneMetric, "GitHub workflow_job and workflow_run deliveries the webhook route took with ENVOY_CI_LANE on, by event, action and result: stored, duplicate or marker (stored on ENVOY_CI_EVENTS, answered 2xx), refused (a delivery id that is no GUID, answered 422), in_process (an earlier publish of the delivery stores it, answered 503) or failed (the stream confirmed no copy, answered 503; after a lost acknowledgement it may hold one)"),
		met.NewHistogram("envoy_github_ci_copy_stored_bytes", "File-store size in bytes of newly acknowledged CI copies and oversize markers, by family and kind.", []float64{512, 1024, 2048, 4096, 8192, 16384, 32768, 65536, 131072, 262144, 524288, 1048576}))
	for _, hook := range hooks {
		mux.Handle(hook.path, answer.CheckRefusalCodes(webhookGate))
	}
	auth.Route = v1Gate.Route
	v1Handler := v1API(auth, v1Gate, newOldPrograms(met, logger))
	mux.Handle("/v1", v1Handler)
	mux.Handle("/v1/", v1Handler)
	mux.HandleFunc("/readyz", readyzHandler(v1Gate, &v1Deps))

	server := newHTTPServer(mux, storeRequestWaitOr(10*time.Second))
	fatal := make(chan error, 2)
	serve := func(listener net.Listener) {
		if err := server.Serve(listener); err != http.ErrServerClosed {
			fatal <- err
		}
	}
	go serve(ln)
	listeningAt := time.Now()
	logger.Info("envoy-listener listening", slog.String("addr", ln.Addr().String()))
	if proxyListener != nil {
		go serve(proxyListener)
		logger.Info("envoy-listener PROXY listening", slog.String("addr", proxyListener.Addr().String()))
	}

	stopping, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	startEnded := context.AfterFunc(stopping, func() {
		logger.Info("received signal, shutting down", slog.String("signal", context.Cause(stopping).Error()), slog.String("phase", "startup"))
		exitListener(1)
	})
	starting := context.Background()
	client := startup.Run(start.ConnectStep(), func() (*bus.Client, error) {
		return bus.ConnectOwningStream(cfg.NATSURLs, start.ConnectOptions()...)
	})
	proofsConn := start.OpenSpentProofs(client, func(conn *nats.Conn) error {
		return auth.OpenSpentProofs(starting, conn, cfg.NATSReplicas, storeRequestWait())
	})
	copied := listenerCopiedBuckets(webhooks.GitHub != nil)
	awaitBuckets := func() error { return awaitCopiedBuckets(starting, logger, client.JS, copied, missing) }
	if err := awaitBuckets(); err != nil {
		fatalListener(fmt.Sprintf("await the copied KV buckets: %v", err))
	}
	if !besideDispatch {
		_ = client.EnsureClickHouseDurable(starting)
		client.HoldRetention()
	}

	publisher := ghrename.Publishing(client, renames, logger)
	programs, stopPrograms := context.WithCancel(context.Background())
	listFollowers := store.OpenListFollowers(programs, client, clock.Real(), logger.Slog(), store.WithAllListTopics())
	follows := &follows{renames: renames, lists: listFollowers, logger: logger.Slog()}
	programCalls, err := programcalls.New(programs, programcalls.Config{
		Client: client, Clock: clock.Real(), Logger: logger, MachineID: cfg.MachineID,
		Caller: programCaller, Followers: listFollowers, LegionKeyPolicy: string(legionKeys),
		Metrics: met, DispatchAlone: besideDispatch,
	})
	if err != nil {
		fatalListener(err)
	}
	passes, stopPasses := context.WithCancel(context.Background())
	pushes, stopPushes := context.WithCancel(context.Background())
	var repeats *webhook.RepeatGuard
	if intake.enabled() {
		repeats = openIntakeRepeatGuard(starting, client, cfg.NATSReplicas, logger.Slog())
	}
	var loops []<-chan struct{}
	var ciStore *cistore.Store
	if github := webhooks.GitHub; github != nil {
		describeGitHubWebhook(github, logger)
		ciStore = openCIStore(starting, start, client, github, cfg.NATSReplicas, awaitBuckets, logger)
		mergeState := newMergeStateReadiness(intake.enabled())
		var copies []webhook.GitHubOption
		var followers func(context.Context, string) (bool, error)
		if github.CICopies {
			stale := met.NewCounter(cirun.StaleEpochMetric, "Reads of the ENVOY_CI_COPIES epoch answered with the epoch of a stream that a newer one had replaced before the read was sent (a server that still holds the deleted stream answered as its leader); see the deploy README, Recreating ENVOY_CI_COPIES")
			stale.Declare()
			epoch := cirun.OpenCopyEpoch(starting, cirun.CopyEpochConfig{Start: start, Client: client, Logger: logger, Stale: stale, RequestWait: storeRequestWait()})
			copies, followers = append(copies, webhook.WithCICopies(true, epoch.Load, epoch.Read)), follows.Followed
		}
		openWebhooks(webhookGate, hooks, publisher, openCILane(starting, client, github, logger), ciStore, mergeState, followers, repeats, copies...)
		loops = append(loops,
			cirun.StartRepairs(passes, client, ciStore, github.VerdictAppID, logger.Slog()),
			cistore.StartSummaryLoop(passes, ciStore, publisher, envconf.Duration(logger.Slog(), os.LookupEnv, "ENVOY_CI_DEBOUNCE", 5*time.Second), listenerCISummaryTick,
				met.NewGauge("envoy_ci_legacy_records_held", "CI records a head-gated listener left unsettled that the summary loop's last pass held back"), logger),
		)
		loops = append(loops, startMergeState(passes, pushes, mergeState, mergeStateListener(client, follows, publisher, github, logger), cfg.NATSReplicas, logger)...)
	} else {
		openWebhooks(webhookGate, hooks, publisher, nil, nil, nil, nil, repeats)
		logger.Info("CI store not opened: no GitHub webhook route, so this listener records and settles no checks")
	}
	logger.Info("envoy-listener webhooks open (NATS connected)")

	moves, stopMoves := context.WithCancel(context.Background())
	client.AddDrainHook(func(context.Context) { stopMoves() })
	agentsConn := client.Connection()
	legionAgents := legionregistry.Open(agentsConn, logger, legionagents.WithReplicas(cfg.NATSReplicas), legionagents.WithLogger(logger.Slog()),
		legionagents.WithOpenWait(storeRequestWait()), legionagents.WithReadWait(storeRequestWait()))
	startup.FollowOpenedStore(moves, client, logger, "legion agent registry", agentsConn, legionAgents.Reconnect)
	client.AddDrainHook(legionAgents.Close)
	if auth.Brokers != nil {
		startup.FollowOpenedStore(moves, client, logger, "spent-proof bucket", proofsConn, auth.Brokers.Reconnect)
	}

	caches := listenerCaches(ciStore, missing)
	hookListenerKVWatchers(client, caches)
	checkWaits, stopCheckWaits := context.WithCancel(context.Background())
	ready := &listenerDeps{
		client:            client,
		ciStore:           ciStore,
		caches:            caches,
		legionAgents:      legionAgents,
		legionKeyPolicy:   legionKeys,
		checkWaitShutdown: checkWaits,
		programCalls:      programCalls,
	}
	parts := listenerParts{
		server:         server,
		profile:        profileServer,
		client:         client,
		caches:         caches,
		stopCheckWaits: stopCheckWaits,
		stopPasses:     stopPasses,
		stopPushes:     stopPushes,
		stopPrograms:   stopPrograms,
		loops:          loops,
	}
	if !startEnded() {
		exitListener(1)
	}
	if err := parts.startIntakeReader(stopping, intake, webhookGate, webhooks, met, logger.Slog()); err != nil {
		fatalListener(err)
	}
	awaitFirstReads(stopping, clock.Real(), programCalls, logger)
	openV1Routes(v1Gate, ready, &v1Deps, logger, listeningAt)
	if dispatchEndpointsOn {
		if parts.endpoints, err = newDispatchEndpoints(programCalls, client, clock.Real(), cfg.MachineID, endpointSeries, logger); err != nil {
			fatalListener(err)
		}
		parts.endpoints.start()
		endpoints.Store(parts.endpoints)
	}
	deps.Store(ready)
	logger.Info("envoy-listener ready (NATS connected)")

	monitor, stopMonitor := context.WithCancel(context.Background())
	parts.stopMonitor, parts.monitorDone = stopMonitor, startSelfHealthMonitor(monitor, logger, client, copied, missing, caches)

	select {
	case err := <-fatal:
		logger.Error("fatal error", slog.String("error", err.Error()))
	case <-stopping.Done():
		logger.Info("received signal, shutting down", slog.String("signal", context.Cause(stopping).Error()))
	}
	shutdownListener(logger, parts)
}

const listenerCredentialWait = 180 * time.Second

const firstReadsWait = 30 * time.Second

func awaitFirstReads(ctx context.Context, clk clock.Clock, calls interface {
	AwaitFirstReads(ctx context.Context) error
}, logger *logging.Logger) {
	ctx, cancel := clock.WithShownTimeout(clk, ctx, firstReadsWait)
	defer cancel()
	if err := calls.AwaitFirstReads(ctx); err != nil {
		logger.Warn("listener opens the /v1 routes before its first reads have ended, so it refuses what needs them until then",
			slog.String("error", err.Error()))
	}
}

func repositoryRenames(webhooks *webhook.WebhookConfig, getenv func(string) string) (ghrename.Renames, error) {
	if webhooks.GitHub != nil {
		return webhooks.GitHub.RepositoryRenames, nil
	}
	renames, err := ghrename.Parse(getenv("ENVOY_GITHUB_REPOSITORY_RENAMES"))
	if err != nil {
		return ghrename.Renames{}, fmt.Errorf("ENVOY_GITHUB_REPOSITORY_RENAMES: %w", err)
	}
	return renames, nil
}

func listenSockets(cfg config.Service, logger *logging.Logger) (primary, proxied net.Listener, err error) {
	if cfg.ListenSocket != nil {
		primary, err = listenfd.Adopt(*cfg.ListenSocket)
	} else {
		primary, err = net.Listen("tcp", cfg.ListenAddress())
	}
	if err != nil {
		return nil, nil, err
	}
	if port, set := os.LookupEnv("ENVOY_PROXY_PORT"); set {
		if proxied, err = listenProxyHTTP(primary.(*net.TCPListener), port, logger); err != nil {
			return nil, nil, err
		}
	}
	return primary, proxied, nil
}

func describeGitHubWebhook(github *webhook.GitHubWebhook, logger *logging.Logger) {
	if app := github.MergeWindowAppID; app != "" {
		logger.Info(webhook.MergeWindowAppEnvVar+" set: a merge-window check run of this App is the merge window's own, and takes no claim away from a head", slog.String("app_id", app))
	} else {
		logger.Info(webhook.MergeWindowAppEnvVar + " unset: a merge-window check run re-arms a head's CI record as any other run does")
	}
	if app := github.MergeBotAppID; app != "" {
		logger.Info(webhook.MergeBotAppEnvVar+" set: a merge-bot check run of this App is the merge bot's own, and re-arms no settlement of its head", slog.String("app_id", app))
	} else {
		logger.Info(webhook.MergeBotAppEnvVar + " unset: a merge-bot check run re-arms a head's CI record as any other run does")
	}
	line, attributes := ciCopiesLine(github)
	logger.Info(line, attributes...)
	if github.Bodies {
		logger.Info(webhook.BodiesEnvVar + "=on: pull request, review, push, issue, comment and sub-issue envelopes carry a GitHub body projection (github_body), or a marker (github_body_omitted) if it does not fit or lacks a field its readers need")
	} else {
		logger.Info(webhook.BodiesEnvVar + " unset: GitHub body projections are disabled")
	}
	if github.RepositoryCache {
		logger.Info(webhook.RepositoryCacheEnvVar + "=on: a branch push, and a repository's rename, transfer or change of default branch, is published on " + listenerwire.GitHubRepositoryCacheSubject)
	} else {
		logger.Info(webhook.RepositoryCacheEnvVar + " unset: nothing is published on " + listenerwire.GitHubRepositoryCacheSubject)
	}
	if github.MergeStateForm {
		logger.Info(webhook.MergeStateFormEnvVar + "=on: each merge-state copy is stored on its session's merge-state form, notifications.github._._.merge_state.<session>.<owner>.<repo>.<number>")
	} else {
		logger.Info(webhook.MergeStateFormEnvVar + " unset: each merge-state copy is stored on its session's agent subject")
	}
}

func openCIStore(ctx context.Context, start *startup.Start, client *bus.Client, github *webhook.GitHubWebhook, replicas int, awaitBuckets func() error, logger *logging.Logger) *cistore.Store {
	verify, err := ciVerifySetting(os.Getenv(ciVerifyEnv))
	if err != nil {
		fatalListener(err)
	}
	logger.Info("listener CI settlement guard on", slog.Bool("verify_via_dispatch", verify))
	return startup.OpenStore(start, client, "CI store", []string{bus.CIStateBucket}, func(conn *nats.Conn) (*cistore.Store, error) {
		return openExisting(awaitBuckets, func() (*cistore.Store, error) {
			return cistore.Open(ctx, conn, logger, cistore.WithReplicas(replicas), cistore.WithTTL(bus.CIStateBucketMaxAge),
				cistore.WithVerify(verify), cistore.WithMergeWindowApp(github.MergeWindowAppID), cistore.WithMergeBotApp(github.MergeBotAppID),
				cistore.WithVerdictApp(github.VerdictAppID))
		})
	})
}

func openCILane(ctx context.Context, client *bus.Client, github *webhook.GitHubWebhook, logger *logging.Logger) webhook.CILane {
	if !github.CILane {
		logger.Info(webhook.CILaneEnvVar + " unset: workflow_job is stored nowhere, and workflow_run only on the GitHub lane")
		return nil
	}
	failed := func(why string, err error) {
		logger.Error(webhook.CILaneEnvVar+"=on: "+why+": "+err.Error(), slog.String("stream", topology.CIEventsStream), slog.String("error", err.Error()))
		client.Connection().Close()
		exitListener(1)
	}
	row, declared := cirun.LaneRow()
	if !declared {
		failed("the CI events stream has no settings", errors.New("the topology table declares no "+topology.CIEventsStream+" stream"))
	}
	if err := cirun.OpenEventsStream(ctx, client.APIRequester(), client.StreamsOperatorMade(), row, logger); err != nil {
		failed("the CI events stream cannot be read or made", err)
	}
	logger.Info(webhook.CILaneEnvVar+"=on: each workflow_job and workflow_run delivery is stored on "+topology.CIEventsStream, slog.String("stream", topology.CIEventsStream))
	return client
}

func mergeStateListener(client *bus.Client, follows mergestate.Subscribers, publisher mergestate.Publisher, github *webhook.GitHubWebhook, logger *logging.Logger) *mergestate.Listener {
	listener := &mergestate.Listener{
		Bucket:      &mergestate.Bound{Client: client, Log: logger.Slog()},
		Subscribers: follows,
		Publisher:   publisher,
		Client:      client,
		Log:         logger.Slog(),
	}
	if github.MergeStateForm {
		listener.Forms = client
	}
	return listener
}

func startMergeState(passes, pushes context.Context, state *mergeStateReadiness, listener *mergestate.Listener, replicas int, logger *logging.Logger) []<-chan struct{} {
	run := func(work func()) <-chan struct{} {
		done := make(chan struct{})
		go func() {
			defer close(done)
			work()
		}()
		return done
	}
	return []<-chan struct{}{
		run(func() {
			state.open(passes, listener, func(ctx context.Context) error { return mergestate.Open(ctx, listener.Client, replicas) }, logger.Slog())
		}),
		state.startPushes(pushes, listener.Client),
		run(func() { state.run(passes, logger.Slog()) }),
	}
}
