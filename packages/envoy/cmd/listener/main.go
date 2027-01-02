package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"sync"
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
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dedupe"
	"github.com/sjawhar/envoy/internal/envconf"
	"github.com/sjawhar/envoy/internal/ghrename"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/mergestate"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/sessionpath"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/webhook"
	"github.com/sjawhar/envoy/listenerconn"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenfd"
	"github.com/sjawhar/envoy/topology"
)

type listenerDeps struct {
	sides             *roleSides
	lists             *roleLists
	roleSendsTooLarge *metrics.Counter

	client                       *bus.Client
	registry                     *store.Registry
	sessions                     *session.SessionRegistry
	checkCounters                productionCheckCounters
	clock                        clock.Clock
	known                        *session.KnownSessions
	legionAgents                 *legionAgentRegistry
	handoff                      *legionHandoff
	keepRoleWithoutSourceSession bool
	finishedBodyLimit            bool
	finishedBodyRefused          *metrics.Counter
	legionKeyPolicy              legionKeyPolicy
	ciStore                      *cistore.Store
	checkWaitShutdown            context.Context
	checkWaitLimits              *checkWaitLimits
	roleLane                     *bus.Client
	consumers                    *sessionDelivery
	caches                       []listenerCache
	receiver                     *durableReceiver
	wakes                        *wakeReporter
	streamName                   string
	streamInfo                   streamInfoLookup
	repositoryWarnings           *repositoryWarningCache
	delivery                     *listenerDeliveryHandlerConfig
	confirmed                    *dedupe.Cache[bus.MsgKey]
	sendsToUnresponsive          *metrics.Counter
	registrationRefusals         *registrationRefusals
	records                      *censusRecords
	wakesWithoutProject          *metrics.Counter
	senderLimit                  *senderLimit
	dispatchPrincipal            string
	legacyDispatchPrincipal      string
	relaySockets                 *relaySockets
	repositories                 *edgeRepositories
	privateProjects              *privateProjects
	presence                     *presenceWriter
	registrationBudget           time.Duration
	afterRegistrationUnlock      func(sessionID string)
	beforeUnsubscribeAnswer      func(sessionID string)
	probeRequest                 coreRequest
	lookupLaneWarnings           *lookupLaneWarnings
	taskReplicas                 int
	taskMachine                  string

	// aroundTaskMessageSend, when a test sets it, runs in place of the send of a task as a message and
	// decides whether and how to call the real send.
	aroundTaskMessageSend func(w http.ResponseWriter, r *http.Request, send http.Handler)
	// beforeTaskHold, when a test sets it, runs just before a task sent as a message is held, so that the
	// test can move the clock to a call that reaches the hold late.
	beforeTaskHold func()
}

func (d *listenerDeps) registrationBudgetOr() time.Duration {
	if d.registrationBudget == 0 {
		return listenerSendRequestBudget
	}
	return d.registrationBudget
}

func (d *listenerDeps) clk() clock.Clock {
	if d.clock == nil {
		return clock.Real()
	}
	return d.clock
}

type routesTimeouts struct{ d *listenerDeps }

func (c routesTimeouts) WithTimeout(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	return c.d.clk().WithTimeout(ctx, timeout)
}

type kvCache interface {
	Rewatch(context.Context, *nats.Conn) error
	WatchErr() error
	NeedsRead() bool
	Disconnected()
	Ping() error
	ReadErr() error
	StopWatch()
	EndWatch(context.Context)
}

type listenerCache struct {
	name               string
	cache              kvCache
	buckets            []string
	missing            *missingBuckets
	readsReportedApart bool
}

func (c listenerCache) bucketMissing() bool {
	return c.missing.holdsAnyOf(c.buckets)
}

func (c listenerCache) readsAnyOf(buckets []string) bool {
	return anyOf(c.buckets, buckets)
}

func listenerCaches(registry *store.Registry, sessions *session.SessionRegistry, ciStore *cistore.Store, missing *missingBuckets) []listenerCache {
	caches := []listenerCache{
		{name: "interest", cache: registry.InterestCache(), buckets: []string{bus.InterestBucket}, missing: missing},
		{name: "role claim", cache: registry.RoleClaimCache(), buckets: []string{bus.RoleClaimBucket}, missing: missing, readsReportedApart: true},
		{name: "session", cache: sessions, buckets: []string{bus.SessionBucket}, missing: missing},
	}
	if ciStore != nil {
		caches = append(caches, listenerCache{name: "CI", cache: ciStore, buckets: []string{bus.CIStateBucket}, missing: missing})
	}
	return caches
}

func sessionMayBeLive(clk clock.Timeouts, sessions *session.SessionRegistry, sessionID string) (bool, error) {
	_, _, err := liveSessionEntry(context.Background(), clk, sessions, sessionID, roleHolderReadBound(), notGone, sessions.RefreshFromLeader)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return false, nil
	}
	return true, err
}

func sessionLastHeartbeat(ctx context.Context, sessions *session.SessionRegistry) func(string) int64 {
	return func(id string) int64 {
		entry, _ := sessions.Get(id)
		return lastSeenOf(ctx, sessions, nil, id, entry)
	}
}

func knownTouchSessions(sessions *session.SessionRegistry, machineID string) session.KnownSessionTouches {
	return session.KnownSessionTouches{
		Sessions: func() []session.ListEntry {
			entries, _ := sessions.List(session.IncludeUnresponsive())
			return slices.DeleteFunc(entries, func(entry session.ListEntry) bool { return entry.MachineID != machineID })
		},
		Ready: sessions.WaitForCompleteRead,
	}
}

func roleHolderMayBeLive(logger *logging.Logger, clk clock.Timeouts, sessions *session.SessionRegistry, sessionID string) bool {
	live, err := sessionMayBeLive(clk, sessions, sessionID)
	if err != nil {
		logger.Warn("role claim reaper kept a claim whose holder's session it could not read", slog.String("session_id", sessionID), slog.String("error", err.Error()))
	}
	return live
}

const defaultSessionReapInterval = time.Minute

const defaultRoleClaimReapInterval = 5 * time.Minute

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

var sessionPullExpiresBuild string

func sessionPullExpiresOptions() []bus.ConnectOption {
	if sessionPullExpiresBuild == "" {
		return nil
	}
	expires, err := time.ParseDuration(sessionPullExpiresBuild)
	if err != nil || expires <= 0 {
		panic("main.sessionPullExpiresBuild is " + strconv.Quote(sessionPullExpiresBuild) + ", which is no positive duration")
	}
	return []bus.ConnectOption{bus.WithPullExpires(expires)}
}

func warnIgnoredEnv(logger *logging.Logger, name string, reason string) {
	value, set := os.LookupEnv(name)
	if !set {
		return
	}
	logger.Warn(name+" is set and ignored: "+reason+"; remove it from the deployment",
		slog.String("value", value))
}

func rewatchListenerKVWatchers(ctx context.Context, conn *nats.Conn, caches []listenerCache) error {
	var errs []error
	for _, c := range caches {
		if c.bucketMissing() {
			continue
		}
		if err := c.cache.Rewatch(ctx, conn); err != nil {
			errs = append(errs, fmt.Errorf("rewatch %s cache: %w", c.name, err))
		}
	}
	return errors.Join(errs...)
}

func endListenerKVWatchers(ctx context.Context, caches []listenerCache) {
	var ended sync.WaitGroup
	for _, c := range caches {
		ended.Go(func() { c.cache.EndWatch(ctx) })
	}
	ended.Wait()
}

func hookListenerKVWatchers(client *bus.Client, caches []listenerCache) {
	client.AddDisconnectHook(func() {
		for _, c := range caches {
			c.cache.Disconnected()
		}
	})
	client.AddReconnectHook(func(ctx context.Context, conn *nats.Conn) error {
		return rewatchListenerKVWatchers(ctx, conn, caches)
	})
	client.AddDrainHook(func(ctx context.Context) {
		endListenerKVWatchers(ctx, caches)
	})
}

func knownSessionMoveHook(known *session.KnownSessions, logger *logging.Logger) func(context.Context, *nats.Conn) error {
	return func(ctx context.Context, conn *nats.Conn) error {
		if err := known.Rewatch(ctx, conn); err != nil && !bus.RunEnded(ctx, conn) {
			logger.Warn("the known-session cache did not move to the recovered connection; the store retries the move on its own backoff",
				slog.String("bucket", bus.KnownSessionBucket), slog.String("error", err.Error()))
		}
		return nil
	}
}

func rebuildCannotRepair(err error) bool {
	var missing *bucketsMissingError
	return errors.Is(err, errRoleLaneInactive) || errors.As(err, &missing)
}

func isUnrecoverableSelfHealthFailure(err error, client *bus.Client, caches []listenerCache) bool {
	if err == nil || rebuildCannotRepair(err) || !client.Connected() {
		return false
	}
	if errors.Is(err, nats.ErrConsumerNotFound) || errors.Is(err, errDurableUnbound) ||
		errors.Is(err, nats.ErrConnectionClosed) || errors.Is(err, nats.ErrStreamNotFound) {
		return true
	}
	for _, c := range caches {
		if c.bucketMissing() {
			continue
		}
		if c.cache.WatchErr() != nil || c.cache.NeedsRead() {
			return true
		}
	}
	return false
}

func rebuildListenerDependencies(
	ctx context.Context,
	client *bus.Client,
	caches []listenerCache,
	durableProbe func() error,
	resubscribe func(context.Context) error,
) error {
	if !client.Connected() {
		return nats.ErrConnectionClosed
	}
	err := rewatchListenerKVWatchers(ctx, client.Connection(), caches)
	if durableProbe == nil {
		return err
	}
	probeErr := durableProbe()
	if !errors.Is(probeErr, nats.ErrConsumerNotFound) && !errors.Is(probeErr, errDurableUnbound) {
		return err
	}
	if durableErr := resubscribe(ctx); durableErr != nil {
		return errors.Join(err, fmt.Errorf("resubscribe the durable consumer: %w", durableErr))
	}
	return err
}

func runSelfHealthMonitor(
	ctx context.Context,
	clk clock.Clock,
	logger *logging.Logger,
	probe func() error,
	isUnrecoverable func(error) bool,
	connected func() bool,
	rebuild func() error,
	terminate func(),
	interval time.Duration,
	threshold int,
) {
	ticks := clock.NewTicker(clk, interval, false)
	logger.Info("self-health monitor started")
	defer ticks.Stop()
	failures := 0
	terminalFailures := 0
	readsDisconnected := func() bool { return connected != nil && !connected() }
	for ; ; ticks.Next() {
		select {
		case <-ctx.Done():
			return
		case <-ticks.C():
		}
		if ctx.Err() != nil {
			return
		}
		ticks.Took()
		err := probe()
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			failures++
			logger.Warn("self-health probe failed", slog.Int("consecutive", failures), slog.Int("threshold", threshold), slog.String("error", err.Error()))
			if readsDisconnected() || isUnrecoverable == nil || !isUnrecoverable(err) {
				terminalFailures = 0
				continue
			}
			terminalFailures++
			if rebuild != nil {
				rebuildErr := rebuild()
				if ctx.Err() != nil {
					return
				}
				if rebuildErr != nil {
					logger.Error("self-health rebuild failed", slog.Int("consecutive", terminalFailures), slog.String("error", rebuildErr.Error()))
				} else {
					logger.Info("self-health rebuild started", slog.Int("consecutive", terminalFailures))
					err = probe()
					if ctx.Err() != nil {
						return
					}
					if err != nil {
						logger.Warn("self-health probe after rebuild failed", slog.Int("consecutive", terminalFailures), slog.String("error", err.Error()))
						if readsDisconnected() || rebuildCannotRepair(err) {
							terminalFailures = 0
						}
					}
				}
			}
		}
		if err == nil {
			if failures > 0 {
				logger.Info("self-health recovered", slog.Int("prior_consecutive_failures", failures))
			}
			failures = 0
			terminalFailures = 0
			continue
		}
		if terminalFailures < threshold {
			continue
		}
		logger.Error("self-health terminal failure threshold exceeded; terminating for restart",
			slog.String("error", err.Error()),
		)
		if terminate != nil {
			terminate()
		}
		return
	}
}

var errCacheNeedsRead = errors.New("the cache does not follow its bucket and no read of it is under way")

var errRoleLaneInactive = errors.New("role lane subscription inactive")

func roleLaneInactive(lane *bus.Client) bool {
	return lane != nil && (!lane.Connected() || !lane.CoreSubOK(contracts.RoleTopicPrefix+">"))
}

func checkRoleLane(lane *bus.Client) error {
	if !roleLaneInactive(lane) {
		return nil
	}
	if err := lane.ResendRefusedCore(); err != nil {
		return fmt.Errorf("%w: sending it again failed: %w", errRoleLaneInactive, err)
	}
	return errRoleLaneInactive
}

func checkSelfHealth(caches []listenerCache, roleLane *bus.Client, durable func() error, reread func()) error {
	roleLaneErr := checkRoleLane(roleLane)
	for _, c := range caches {
		if c.bucketMissing() {
			continue
		}
		if err := c.cache.Ping(); err != nil {
			if reread != nil && errors.Is(err, nats.ErrStreamNotFound) {
				reread()
				if c.bucketMissing() {
					continue
				}
			}
			return fmt.Errorf("%s kv: %w", c.name, err)
		}
		if c.cache.NeedsRead() {
			return fmt.Errorf("%s kv: %w", c.name, errCacheNeedsRead)
		}
	}
	if durable != nil {
		if err := durable(); err != nil {
			return fmt.Errorf("durable consumer: %w", err)
		}
	}
	return roleLaneErr
}

func probeSelfHealth(ctx context.Context, logger *logging.Logger, js nats.JetStreamContext, copied []string, known *session.KnownSessions, missing *missingBuckets, caches []listenerCache, roleLane *bus.Client, durable func() error) error {
	checkMonitoredBuckets(ctx, logger, js, copied, known, missing)
	if err := checkSelfHealth(caches, roleLane, durable, func() {
		checkMonitoredBuckets(ctx, logger, js, copied, known, missing)
	}); err != nil {
		return err
	}
	return missing.err()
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
		WriteTimeout:      max(storeRequestWaitOr(10*time.Second), sendRequestBound(10*time.Second)),
		IdleTimeout:       listenerIdleTimeout,
	}
}

const listenerIdleTimeout = 650 * time.Second

// openWebhooks opens each webhook route behind checkRefusalCodes, which judges every 503 the route
// writes, however it writes it.
func openWebhooks(gate *startingGate, hooks []webhookRoute, publisher webhook.Publisher, lane webhook.CILane, ciStore *cistore.Store, mergeState webhook.MergeStateObserver, followers func(context.Context, string) (bool, error), guard *webhook.RepeatGuard, copyOpts ...webhook.GitHubOption) {
	routes := refusalCheckedRoutes{http.NewServeMux()}
	for _, hook := range hooks {
		routes.Handle(hook.path, hook.handler(publisher, lane, ciStore, mergeState, followers, guard, copyOpts...))
	}
	gate.open(routes.mux)
}

func openV1Routes(gate *startingGate, ready *listenerDeps, served *atomic.Pointer[listenerDeps], machineID string, logger *logging.Logger, listeningAt time.Time) {
	routes := http.NewServeMux()
	registerV1Routes(routes, ready, machineID, logger)
	gate.open(routes)
	served.Store(ready)
	logger.Info("envoy-listener /v1 open", slog.Int64("since_listening_ms", time.Since(listeningAt).Milliseconds()))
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

func listenerStreamOptions(cfg config.Service) []bus.ConnectOption {
	return []bus.ConnectOption{
		bus.WithReplicas(cfg.NATSReplicas),
		bus.WithStreamMaxBytes(cfg.StreamMaxBytes),
		bus.WithStreamMessageTTL(cfg.NotificationsAllowMsgTTL),
		bus.WithInterestRetention(cfg.InterestRetention),
		bus.WithKeptBuckets(bus.ListenerBuckets()...),
		bus.WithKeptSearchesInTurn(),
		bus.WithCopiedBucketNoGrantBackoff(listenerCopiedBucketNoGrantBackoff),
		bus.WithSilentCutDetection(),
		bus.WithConsumerNames(cfg.ConsumerNames),
		bus.WithSourceCheck(cfg.SourceCheck),
	}
}

var (
	publishBusCallLinesBuild   string
	silentCutPingIntervalBuild string
)

func listenerDialOptions() []bus.ConnectOption {
	options := listenerBuildDialOptions()
	for _, option := range listenerRedialOptions() {
		options = append(options, option)
	}
	return options
}

// listenerRedialMax bounds the first listenerShortRedials waits between two redials of a listener's
// connection, which would otherwise grow to 2 s (natsconn.PromptRedialWait). A link that is back
// 2 s after its loss is then in use again before the delivery lease's validity and leaseReceiveLost
// end. These waits last longer than the lease can be kept, and later ones save it no more.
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

func listenerBuildDialOptions() []bus.ConnectOption {
	var options []bus.ConnectOption
	if listenerSilentCutPingInterval > 0 {
		options = append(options, bus.WithSilentCutPingInterval(listenerSilentCutPingInterval))
	}
	return append(options, listenerRequestWaitOptions()...)
}

func reportsPublishBusCalls() bool { return publishBusCallLinesBuild == "1" }

var listenerSilentCutPingInterval = listenerBuildDuration("silentCutPingIntervalBuild", silentCutPingIntervalBuild, 0)

var copiedBucketNoGrantBackoffBuild string

var listenerCopiedBucketNoGrantBackoff = listenerBuildDuration("copiedBucketNoGrantBackoffBuild", copiedBucketNoGrantBackoffBuild, bus.CopiedBucketNoGrantBackoff)

var selfHealthIntervalBuild string

var listenerSelfHealthInterval = listenerBuildDuration("selfHealthIntervalBuild", selfHealthIntervalBuild, 30*time.Second)

var (
	sessionScanIdleBuild    string
	sessionRereadDelayBuild string
	listStaleBoundBuild     string
	interestScanIdleBuild   string
)

var (
	listenerSessionScanIdle    = listenerBuildDuration("sessionScanIdleBuild", sessionScanIdleBuild, 0)
	listenerSessionRereadDelay = listenerBuildDuration("sessionRereadDelayBuild", sessionRereadDelayBuild, 0)
	listenerListStaleBound     = listenerBuildDuration("listStaleBoundBuild", listStaleBoundBuild, 0)
	listenerInterestScanIdle   = listenerBuildDuration("interestScanIdleBuild", interestScanIdleBuild, 0)
)

const ciSummaryTick = time.Second

var ciSummaryTickBuild string

var listenerCISummaryTick = listenerBuildDuration("ciSummaryTickBuild", ciSummaryTickBuild, ciSummaryTick)

var eventMarkIntervalBuild string

var eventQueueLengthBuild string

func listenerEventLineOptions() []eventline.Option {
	options := []eventline.Option{eventline.AwaitRolesHeld()}
	if interval := listenerBuildDuration("eventMarkIntervalBuild", eventMarkIntervalBuild, 0); interval > 0 {
		options = append(options, eventline.MarkEvery(interval))
	}
	if eventQueueLengthBuild != "" {
		entries, err := strconv.Atoi(eventQueueLengthBuild)
		if err != nil || entries <= 0 {
			panic("main.eventQueueLengthBuild is " + strconv.Quote(eventQueueLengthBuild) + ", which is no positive count")
		}
		options = append(options, eventline.QueueLength(entries))
	}
	return options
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

func registerListGauges(met *metrics.Registry, served *atomic.Pointer[listenerDeps]) {
	met.NewOptionalGaugeFunc("envoy_active_sessions", "Number of active sessions", func() (int64, bool) {
		d := served.Load()
		if d == nil {
			return 0, false
		}
		count, err := listedSessionCount(d.registry, d.sessions)
		if err != nil {
			return 0, false
		}
		return int64(count), true
	})
	interestGauge := func(name, help string, stopped bool) {
		met.NewOptionalGaugeFunc(name, help, func() (int64, bool) {
			d := served.Load()
			if d == nil {
				return 0, false
			}
			count, err := d.registry.CountInterests(stopped)
			return int64(count), err == nil
		})
	}
	interestGauge("envoy_active_interests", "Number of active interest subscriptions", false)
	interestGauge("envoy_stopped_interests", "Number of stopped interest subscriptions", true)
	roleClaimRepairGauge := func(name, help string, value func(store.RoleClaimRepairReport) int64) {
		met.NewOptionalGaugeFunc(name, help, func() (int64, bool) {
			d := served.Load()
			if d == nil {
				return 0, false
			}
			report := d.registry.RoleClaimRepair()
			if report.Completed == 0 {
				return 0, false
			}
			return value(report), true
		})
	}
	roleClaimRepairGauge("envoy_role_claim_repair_completed_timestamp_seconds",
		"Unix time the last whole read of the role claims completed, which repairs the listener's copy of them",
		func(report store.RoleClaimRepairReport) int64 { return report.CompletedAt.Unix() })
	roleClaimRepairGauge("envoy_role_claim_repair_put_back",
		"Role claims the last whole read of the role claims put back into the listener's copy",
		func(report store.RoleClaimRepairReport) int64 { return int64(report.PutBack) })
	roleClaimRepairGauge("envoy_role_claim_repair_took_out",
		"Role claims the last whole read of the role claims took out of the listener's copy",
		func(report store.RoleClaimRepairReport) int64 { return int64(report.TookOut) })
}

func inactiveThresholdFor(sessions *session.SessionRegistry, reapInterval, sweepInterval time.Duration) time.Duration {
	_, goneHorizon := sessions.Windows()
	return bus.InactiveThresholdFor(max(goneHorizon, sessions.TTL()), reapInterval, sweepInterval)
}

var processStart = time.Now()

func main() {
	log.SetOutput(logging.MaskText(os.Stderr))
	if len(os.Args) > 1 && os.Args[1] == historicalMailInventoryCommand {
		exitListener(runHistoricalMailInventory(os.Args[2:], os.Stdout, log.Writer()))
	}
	instance, err := listenerInstance()
	if err != nil {
		log.Fatal(err)
	}
	lines := eventline.Start(eventline.Listener, instance, listenerEventLineOptions()...)
	observeEventLogStart(os.LookupEnv)
	if len(os.Args) > 1 && os.Args[1] == raiseHolderEpochsCommand {
		exitListener(runRaiseHolderEpochs(os.Args[2:], os.Stdout, log.Writer()))
	}

	dialOptions := slices.Clip(listenerDialOptions())

	cfg, err := config.Load(9020)
	if err != nil {
		fatalListener(err)
	}
	var controllerDeliveryGate bool
	switch value := os.Getenv(bus.ControllerDeliveryGateEnvVar); value {
	case "", "off":
	case "on":
		controllerDeliveryGate = true
	default:
		log.Fatalf("%s=%q (expected on or off)", bus.ControllerDeliveryGateEnvVar, value)
	}
	if err := validateEdgeMode(cfg.EdgeProjects, os.Environ()); err != nil {
		fatalListener(err)
	}
	logger := logging.New(cfg.MachineID, logging.WithInstance(instance))
	process := metrics.NewProcessIdentity()
	records := newCensusRecords(logger, lines.LifetimeID(), lines.LifetimeStart(), instance, listenerCensusProcessRecordInterval())
	warnIgnoredEnv(logger, "ENVOY_HOST_BRIDGE", "the listener no longer pushes a message to a session's serve port, so it opens no connection this would address")
	warnIgnoredEnv(logger, "ENVOY_SUBSCRIBE_ALL_TOPICS", "the listener no longer holds a live topics subscription, so there is no such subscription to turn on")
	streamsOperatorMade := slog.Any("streams_operator_made", nil)
	if value, set := os.LookupEnv("ENVOY_STREAMS_OPERATOR_MADE"); set {
		streamsOperatorMade = slog.String("streams_operator_made", value)
	}
	logger.Info("session consumer naming mode", slog.String("consumer_names", string(cfg.ConsumerNames)), streamsOperatorMade)
	if err := startObservation(os.LookupEnv, logger); err != nil {
		fatalListener(err)
	}
	keepRoleWithoutSourceSession := os.Getenv("ENVOY_KEEP_ROLE_WITHOUT_SOURCE_SESSION") == "1"
	logger.Info("listener role publish compatibility", slog.Bool("keep_role_without_source_session", keepRoleWithoutSourceSession))
	finishedBodyLimit := os.Getenv("ENVOY_LISTENER_FINISHED_BODY_LIMIT") == "1"
	logger.Info("listener size limit", slog.Bool("finished_body_limit", finishedBodyLimit))
	legionKeys, err := legionKeyPolicyFrom(os.Getenv)
	if err != nil {
		fatalListener(err)
	}
	logger.Info("listener legion key policy", slog.String("legion_key_policy", string(legionKeys)))
	apiToken := os.Getenv("ENVOY_API_TOKEN")
	oidcIssuer, oidcAudience, err := resolveListenerOIDCConfig(os.Getenv)
	if err != nil {
		fatalListener(err)
	}
	oidcAccounts, err := resolveListenerOIDCAccounts(os.Getenv, oidcIssuer)
	if err != nil {
		fatalListener(err)
	}
	googleAudience, googleAccounts, err := resolveListenerGoogleConfig(os.Getenv)
	if err != nil {
		fatalListener(err)
	}
	dispatchPrincipal, err := resolveListenerDispatchPrincipal(os.Getenv, oidcIssuer, oidcAccounts, googleAccounts)
	if err != nil {
		fatalListener(err)
	}
	legacyDispatchPrincipal, err := resolveDispatchPrincipal(legacyDispatchPrincipalSetting, os.Getenv, oidcIssuer, oidcAccounts, googleAccounts)
	if err != nil {
		log.Fatal(err)
	}
	if err := validateDispatchWriterFloor(dispatchPrincipal, legacyDispatchPrincipal, controllerDeliveryGate); err != nil {
		log.Fatal(err)
	}
	var apiVerifier *oidc.LazyVerifier
	if oidcIssuer != "" {
		apiVerifier = oidc.NewLazyVerifier(oidcIssuer, oidcAudience, listenerDiscoveryOptions...)
		go apiVerifier.Run(context.Background())
	}
	var googleCallers *googleIdentities
	if googleAudience != "" {
		googleVerifier := oidc.NewLazyVerifier(oidc.GoogleIssuer, googleAudience, listenerDiscoveryOptions...)
		go googleVerifier.Run(context.Background())
		googleCallers = &googleIdentities{audience: googleAudience, verifier: googleVerifier, accounts: googleAccounts}
	}
	brokerConfig, err := resolveListenerBrokerConfig(os.Getenv)
	if err != nil {
		fatalListener(err)
	}
	if err := validateNoSessionConsumerGrant(cfg, brokerConfig); err != nil {
		fatalListener(err)
	}
	brokerTokenAuth := newBrokerTokens(brokerConfig)
	if brokerTokenAuth != nil {
		brokerTokenAuth.logger = logger.Slog()
	}
	trustedProxies, err := parseTrustedProxyRanges(os.Getenv(trustedProxyRangesEnvVar))
	if err != nil {
		fatalListener(err)
	}
	allowUnauthenticated := os.Getenv("ENVOY_API_ALLOW_UNAUTHENTICATED")
	apiAuthConfig := listenerAPIAuth{
		token:          apiToken,
		verifier:       apiVerifier,
		accounts:       oidcAccounts,
		wakeAccount:    strings.TrimSpace(os.Getenv("ENVOY_OIDC_BROKER_WAKE_ACCOUNT")),
		google:         googleCallers,
		brokers:        brokerTokenAuth,
		edgeProjects:   cfg.EdgeProjects,
		trustedProxies: trustedProxies,
		allowedHosts:   cfg.AllowedHosts,
		logger:         logger,
	}
	apiAuthConfig.brokerRequired = listenerRequiresBrokerToken(cfg, apiAuthConfig, allowUnauthenticated)
	if err := validateListenerAPIAuth(cfg, apiAuthConfig, allowUnauthenticated); err != nil {
		fatalListener(err)
	}
	logger.Info("listener API auth: " + describeListenerAPIAuth(apiAuthConfig, oidcIssuer))
	logger.Info("listener API hosts: " + describeListenerAPIHosts(apiAuthConfig))
	logger.Info("listener API forwarding proxies: " + describeForwardingProxies(apiAuthConfig))
	if legacyDispatchPrincipal == "" {
		logger.Info("listener role marks: " + describeListenerDispatchPrincipal(dispatchPrincipal))
	} else {
		logger.Info("listener admits a below-floor Dispatch writer while controller delivery reservations are off",
			slog.String("legacy_principal", legacyDispatchPrincipal), slog.String("classified_principal", dispatchPrincipal))
	}
	senderMessageLimit, err := parseSenderLimit(os.Getenv)
	if err != nil {
		fatalListener(err)
	}
	logger.Info(describeSenderLimit(senderMessageLimit))

	webhookCfg, err := webhook.LoadWebhookConfig()
	if err != nil {
		fatalListener(err)
	}
	intakeCfg, err := readIntakeSettings(os.LookupEnv)
	if err != nil {
		fatalListener(err)
	}
	if intakeCfg.enabled() && webhookCfg.GitHub == nil && webhookCfg.Slack == nil {
		fatalListener("cloud intake requires an enabled webhook route")
	}
	logger.Info(webhook.DescribeBodyBudget(webhookCfg.BodyBudget))
	if github := webhookCfg.GitHub; github != nil && !github.RepositoryRenames.IsZero() {
		logger.Info("github repository renames: every envelope of the current repository is published a second time under the former name",
			slog.String("renames", github.RepositoryRenames.String()))
	}

	var ln net.Listener
	if cfg.ListenSocket != nil {
		ln, err = listenfd.Adopt(*cfg.ListenSocket)
	} else {
		ln, err = net.Listen("tcp", cfg.ListenAddress())
	}
	if err != nil {
		fatalListener(err)
	}
	var proxyListener net.Listener
	if port, set := os.LookupEnv("ENVOY_PROXY_PORT"); set {
		proxyListener, err = listenProxyHTTP(ln.(*net.TCPListener), port, logger)
		if err != nil {
			fatalListener(err)
		}
	}
	profileServer, err := startProfileServer(cfg.ProfileAddress, logger)
	if err != nil {
		fatalListener(err)
	}

	var deps, v1Deps atomic.Pointer[listenerDeps]

	met := metrics.New()
	var edge *edgeGrant
	if len(cfg.EdgeProjects) > 0 {
		grant, err := newEdgeGrant(cfg.MachineID, cfg.EdgeProjects, met)
		if err != nil {
			logger.Error("edge listener grant refused", slog.String("error", err.Error()))
			exitListener(1)
		}
		edge = grant
	}
	messagesReceived := met.NewCounter("envoy_messages_received_total", "Total messages received by the listener")
	messagesDelivered := met.NewCounter(listenerDurableOutcomesMetric, "Outcomes for each recipient of the machine durable's deliveries and of role sends, by delivery_status; not receipts: a role forward counts delivered once the stream stored it, and a session's receipts count in envoy_session_delivery_outcomes_total")
	messagesNAKed := met.NewCounter("envoy_messages_naked_total", "Total messages NAK'd for retry")
	sessionsReaped := met.NewCounter("envoy_sessions_reaped_total", "Session records deleted at the gone horizon with no clean stop")
	sessionStoredAfterLastSeen := met.NewCounter("envoy_session_messages_stored_after_last_seen_total", "Messages the stream held for a reaped session, stored after its last registration; not a count of unread messages, since the listener keeps no read receipt")
	sendsToUnresponsive := met.NewCounter("envoy_sends_unresponsive_total", "Sends accepted and stored for a recipient past the live window")
	deliverySeries := newListenerDeliverySeries(met)
	registrationRefusals := deliverySeries.refusals
	finishedBodyRefused := newFinishedBodyRefusedCounter(met)
	legacySubjects := met.NewCounter(legacySubjectsMetric, "Names a caller gave in their old form, without the project the rename put into them, by kind: an interest a registration named, a role a claim named, a role a publish, the role lane or a holder lookup named (role_read)")
	checkCounters := newProductionCheckCounters(met)
	presenceWrites := newPresenceWrites(met)
	startSample := []metrics.GaugeSample{{Labels: [][2]string{{"machine", cfg.MachineID}}, Value: processStart.Unix()}}
	met.NewGaugeSetFunc(startTimeMetric, "When this listener process started, in Unix seconds, under its machine: every counter on this page counts from that moment", func() []metrics.GaugeSample { return startSample })
	fanoutUnresponsiveSkips := met.NewCounter("envoy_fanout_unresponsive_skipped_total", "Topic fan-outs skipped for a session past the live window; the message is stored for the session either way")
	wakesWithoutProject := newWakesWithoutProjectCounter(met)
	roleKeptExpired := met.NewCounter("envoy_role_kept_expired_total", "Kept role copies a walk dropped at the end of their keep window, whether or not a session held the role, by who kept them (kept_by: listener, Dispatch's delivery of a post through the publish route and a Legion daemon's copy kept for its keep time among them, dispatch_outbox, or dispatch_keep_for for a copy Dispatch asked a keep time for) and whether the keep window had ended more than an hour before the drop with no walk's claim on the copy (stale)")
	roleKeptExpiredUnaccounted := met.NewCounter("envoy_role_kept_expired_unaccounted_total", "Kept role copies with no sender session and no notice to Dispatch, each logged at ERROR when the walk drops it at the end of its hour, for a refused delivery mode, at a terminal key conflict, or because its forward does not fit the server's max payload")
	roleDeadLetters := met.NewCounter("envoy_role_dead_letters_total", "Dead letters sent to the sender session of a kept role copy a walk dropped, by result: stored, or refused for good and not sent again")
	roleReceipts := met.NewCounter("envoy_role_receipts_total", "Terminal outcomes of a Legion project's take receipts, for the forwards of a role message sent under the proved daemon's own session and for the first live forward of its kept anonymous role message with a reserved outbox key: stored after the stream acknowledges the publish, refused for good, or not_stored when storage is unconfirmed and the relay gives up: at the frame's twentieth delivery, for a claim with no frame, or for a message that is acknowledged, or that an ack floor or the stream's removal passed, at the result; retryable failures count nothing")
	roleKeptExpiryNotices := met.NewCounter("envoy_role_kept_expiry_notices_total", "Expiry notices sent to Dispatch for a kept role copy Dispatch answers for (an outbox copy, a copy of its delivery of a post, or a copy kept for a time Dispatch asked; never a Legion daemon's copy) that a walk dropped at the end of its keep window, for a refused delivery mode, at a terminal key conflict, or because its forward does not fit the server's max payload; by result: stored, or refused for good and not sent again")
	roleKeptUndecodable := met.NewCounter("envoy_role_kept_undecodable_total", "Kept role copies a walk ended because no read can decode them")
	handoversPending := newHandoversPending(met)
	roleKeptSweepWalked := met.NewCounter("envoy_role_kept_sweep_walked_total", "Kept role copies the kept-role sweep's walks read, one stream read each, from where the last completed pass left off through the newest kept copy at walk start")
	roleKeptSweepPasses := met.NewCounter("envoy_role_kept_sweep_passes_total", "Completed passes of the kept-role sweep: one for each pass whose bounded walk read to its end, whose messages the next start rests on the stream still held after the lane heads, and whose context did not end, the passes that move where the next walk starts and set envoy_role_kept_sweep_hold_age_seconds. A pass whose walk failed or whose context ended counts none, though the copies its walk read count on envoy_role_kept_sweep_walked_total, so a completed pass can be told from a walk that only read copies")
	laneRefused := newLaneRefusedCounter(met)
	sourceRefused := newSourceRefusedCounter(met)
	originCopiesTooLarge, originsDropped := newOriginCopiesTooLargeCounter(met), newOriginsDroppedCounter(met)
	roleKeptSweepHoldAge := met.NewGauge("envoy_role_kept_sweep_hold_age_seconds", "Age in seconds, by the listener's clock, of the kept role copy the kept-role sweep's next walk starts at because a role's lane holds it unfinished (copies past its cursor, or a head read that did not answer); 0 when no copy holds the walk. Set by each completed pass")
	deliveryDuration := met.NewHistogram("envoy_delivery_duration_seconds", "Duration of message delivery attempts", metrics.DefaultBuckets)
	var ciLegacyHeld *metrics.Gauge
	if webhookCfg.GitHub != nil {
		ciLegacyHeld = met.NewGauge("envoy_ci_legacy_records_held", "CI records a head-gated listener left unsettled that the summary loop's last pass held back")
	}
	registerListGauges(met, &v1Deps)
	brokerTokenAuth.registerMetrics(met)
	missing := &missingBuckets{}
	met.NewGaugeFunc("envoy_kv_buckets_missing", "Operator-managed KV buckets the listener last found missing", func() int64 { return int64(missing.count()) })

	mux := http.NewServeMux()

	mux.Handle("/metrics", met.Handler())

	var startingClient atomic.Pointer[startingListener]
	start := newNATSStart(listenerCredentialWait)
	unreadableSubjects := bus.RegisterUnreadableSubjects(met)
	dialOptions = append(slices.Clip(dialOptions), bus.WithUnreadableSubjects(unreadableSubjects, "listener"))
	start.extra = dialOptions
	endpointsOn, endpointsErr := dispatchEndpointsSetting(os.LookupEnv)
	if endpointsErr != nil {
		log.Fatal(endpointsErr)
	}
	endpointSeries := newDispatchEndpointSeries(met)
	var endpoints atomic.Pointer[dispatchEndpoints]
	registerProbeRoutes(mux, &deps, missing, &startingClient, start, func(health *listenerwire.Health) {
		issuerHealthFields(apiAuthConfig, health)
		if endpointsOn {
			served := endpoints.Load().serves()
			health.DispatchEndpoints = &served
		}
	})

	webhookGate, v1Gate := newStartingGate("webhook", logger), newStartingGate("v1", logger)
	hooks := webhookRoutes(webhookCfg,
		met.NewCounter(webhookBodyRefusedMetric, "Webhook deliveries answered 503 because their body found no room in the listener's webhook body budget within the route's room wait, by route path"),
		met.NewCounter(webhookCILaneMetric, "GitHub workflow_job and workflow_run deliveries the webhook route took with ENVOY_CI_LANE on, by event, action and result: stored, duplicate or marker (stored on ENVOY_CI_EVENTS, answered 2xx), refused (a delivery id that is no GUID, answered 422), in_process (an earlier publish of the delivery stores it, answered 503) or failed (the stream confirmed no copy, answered 503; after a lost acknowledgement it may hold one)"),
		met.NewHistogram("envoy_github_ci_copy_stored_bytes", "File-store size in bytes of newly acknowledged CI copies and oversize markers, by family and kind.", []float64{512, 1024, 2048, 4096, 8192, 16384, 32768, 65536, 131072, 262144, 524288, 1048576}))
	copyStaleAnswers := met.NewCounter(ciCopyStaleEpochMetric, "Reads of the ENVOY_CI_COPIES epoch answered with the epoch of a stream that a newer one had replaced before the read was sent (a server that still holds the deleted stream answered as its leader); see the deploy README, Recreating ENVOY_CI_COPIES")
	copyStaleAnswers.Declare()
	for _, hook := range hooks {
		mux.Handle(hook.path, checkRefusalCodes(webhookGate))
	}
	apiAuthConfig.requests = newListenerRequests(met)
	rolePassStands, roleQuestionStands := newRolePassGauge(met), newRoleQuestionGauge(met)
	apiAuthConfig.proxyRefusals = newProxyRefusals(met)
	apiAuthConfig.directRefusals = newDirectRefusals(met)
	registerIssuerGauge(met, apiAuthConfig)
	apiAuthConfig.route = v1Gate.route
	v1Gate.refusals, apiAuthConfig.refusals = registrationRefusals, registrationRefusals
	v1Handler := v1API(apiAuthConfig, v1Gate)
	mux.Handle("/v1", v1Handler)
	mux.Handle("/v1/", v1Handler)
	mux.HandleFunc("/readyz", readyzHandler(v1Gate, &v1Deps))
	observeV1Socket(ln)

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

	client := connectListener(cfg, edge, instance, logger, start)
	startingClient.Store(&startingListener{client: client, consumerNames: cfg.ConsumerNames})
	starting := context.Background()
	openSpentProofBucket(starting, client, logger, grantName(edge), brokerTokenAuth, cfg.NATSReplicas, len(trustedProxies) > 0)
	consumer := bus.ListenerDurable(cfg.MachineID)
	if _, err := listenerDurable(starting, client, consumer); errors.Is(err, errListenerDurableRefused) {
		logger.Error(durableRefusedLine, slog.String("error", err.Error()))
		client.Connection().Close()
		exitListener(1)
	} else if err != nil {
		logger.Warn("durable consumer check failed; the receive loop retries it", slog.String("consumer", consumer), slog.String("error", err.Error()))
	}
	var deliveryLease *lease
	var leaseOpen *leaseBucketOpen
	if edge == nil {
		deliveryLease, leaseOpen = openDeliveryLease(starting, cfg.NATSURLs, cfg.NATSReplicas, cfg.MachineID, instance, logger, start)
	} else {
		logger.Info("delivery lease not opened: an edge listener's grant holds no listener state bucket; delivering without a lease",
			slog.String("bucket", bus.ListenerStateBucket))
	}
	var podLease atomic.Pointer[lease]
	if deliveryLease != nil {
		podLease.Store(deliveryLease)
		client.KeepBucket(bus.ListenerStateBucket)
	}
	copied := listenerCopiedBuckets(webhookCfg.GitHub != nil)
	awaitBuckets := func() error {
		return awaitCopiedBuckets(starting, logger, client.JS, copied, missing)
	}
	if err := awaitBuckets(); err != nil {
		fatalListener(fmt.Sprintf("await the copied KV buckets: %v", err))
	}
	relayLog := newRelayLog(cfg.RelayLog, logger, process)
	bindings := &bindEvidenceHolder{log: relayLog}
	bindings.started(runStartStep(serverTimeStep(logger, grantName(edge)), func() (time.Time, error) {
		return client.StreamInfoTime(bus.Stream)
	}))
	var ciStore *cistore.Store
	var ciLane webhook.CILane
	var renames ghrename.Renames
	if webhookCfg.GitHub == nil {
		configured, err := ghrename.Parse(os.Getenv("ENVOY_GITHUB_REPOSITORY_RENAMES"))
		if err != nil {
			fatalListener(fmt.Errorf("ENVOY_GITHUB_REPOSITORY_RENAMES: %w", err))
		}
		renames = configured
	}
	if webhookCfg.GitHub != nil {
		renames = webhookCfg.GitHub.RepositoryRenames
		verify, verifyErr := ciVerifySetting(os.Getenv(ciVerifyEnv))
		if verifyErr != nil {
			fatalListener(verifyErr)
		}
		logger.Info("listener CI settlement guard on", slog.Bool("verify_via_dispatch", verify))
		mergeWindowApp := webhookCfg.GitHub.MergeWindowAppID
		if mergeWindowApp != "" {
			logger.Info(webhook.MergeWindowAppEnvVar+" set: a merge-window check run of this App is the merge window's own, and takes no claim away from a head", slog.String("app_id", mergeWindowApp))
		} else {
			logger.Info(webhook.MergeWindowAppEnvVar + " unset: a merge-window check run re-arms a head's CI record as any other run does")
		}
		mergeBotApp := webhookCfg.GitHub.MergeBotAppID
		if mergeBotApp != "" {
			logger.Info(webhook.MergeBotAppEnvVar+" set: a merge-bot check run of this App is the merge bot's own, and re-arms no settlement of its head", slog.String("app_id", mergeBotApp))
		} else {
			logger.Info(webhook.MergeBotAppEnvVar + " unset: a merge-bot check run re-arms a head's CI record as any other run does")
		}
		ciStore = openStartStore(client, logger, grantName(edge), "CI store", []string{bus.CIStateBucket}, cfg.NATSReplicas, func(conn *nats.Conn) (*cistore.Store, error) {
			return openExisting(awaitBuckets, func() (*cistore.Store, error) {
				return cistore.Open(starting, conn, logger, cistore.WithReplicas(cfg.NATSReplicas), cistore.WithTTL(bus.CIStateBucketMaxAge),
					cistore.WithVerify(verify), cistore.WithMergeWindowApp(mergeWindowApp), cistore.WithMergeBotApp(mergeBotApp),
					cistore.WithVerdictApp(webhookCfg.GitHub.VerdictAppID))
			})
		})
		if webhookCfg.GitHub.CILane {
			row, declared := ciLaneRow()
			if !declared {
				logger.Error(webhook.CILaneEnvVar+"=on: the topology table declares no "+topology.CIEventsStream+" stream", slog.String("stream", topology.CIEventsStream))
				client.Connection().Close()
				exitListener(1)
			}
			if err := openCIEventsStream(starting, client.APIRequester(), client.StreamsOperatorMade(), row, logger); err != nil {
				logger.Error(webhook.CILaneEnvVar+"=on: the CI events stream cannot be read or made: "+err.Error(), slog.String("error", err.Error()))
				client.Connection().Close()
				exitListener(1)
			}
			ciLane = client
			logger.Info(webhook.CILaneEnvVar+"=on: each workflow_job and workflow_run delivery is stored on "+topology.CIEventsStream, slog.String("stream", topology.CIEventsStream))
		} else {
			logger.Info(webhook.CILaneEnvVar + " unset: workflow_job is stored nowhere, and workflow_run only on the GitHub lane")
		}
		line, attributes := ciCopiesLine(webhookCfg.GitHub)
		logger.Info(line, attributes...)
		if webhookCfg.GitHub.Bodies {
			logger.Info(webhook.BodiesEnvVar + "=on: pull request, review, push, issue, comment and sub-issue envelopes carry a GitHub body projection (github_body), or a marker (github_body_omitted) if it does not fit or lacks a field its readers need")
		} else {
			logger.Info(webhook.BodiesEnvVar + " unset: GitHub body projections are disabled")
		}
		if webhookCfg.GitHub.RepositoryCache {
			logger.Info(webhook.RepositoryCacheEnvVar + "=on: a branch push, and a repository's rename, transfer or change of default branch, is published on " + listenerwire.GitHubRepositoryCacheSubject)
		} else {
			logger.Info(webhook.RepositoryCacheEnvVar + " unset: nothing is published on " + listenerwire.GitHubRepositoryCacheSubject)
		}
		if webhookCfg.GitHub.MergeStateForm {
			logger.Info(webhook.MergeStateFormEnvVar + "=on: each merge-state copy is stored on its session's merge-state form, notifications.github._._.merge_state.<session>.<owner>.<repo>.<number>")
		} else {
			logger.Info(webhook.MergeStateFormEnvVar + " unset: each merge-state copy is stored on its session's agent subject")
		}
	} else {
		logger.Info("CI store not opened: no GitHub webhook route, so this listener records and settles no checks")
	}
	publisher := ghrename.Publishing(client, renames, logger)
	var mergeState *mergestate.Listener
	mergeStateSubs := &mergeStateSubscribers{renames: renames}
	var mergeStateObserver webhook.MergeStateObserver
	var mergeStateReady *mergeStateReadiness
	if ciStore != nil {
		mergeState = &mergestate.Listener{
			Bucket:      &mergestate.Bound{Client: client, Log: logger.Slog()},
			Subscribers: mergeStateSubs,
			Publisher:   publisher,
			Client:      client,
			Log:         logger.Slog(),
		}
		if github := webhookCfg.GitHub; github != nil && github.MergeStateForm {
			mergeState.Forms = client
		}
		mergeStateReady = newMergeStateReadiness(intakeCfg.enabled())
		mergeStateObserver = mergeStateReady
	}
	var sides *roleSides
	if readsRoleKeys(os.LookupEnv) {
		refused := func(err error) {
			logger.Error("listener may not read who serves a role: its auth service does not grant it, so the listener ends", slog.String("error", err.Error()))
			exitListener(1)
		}
		var err error
		if sides, err = newRoleSides(client, cfg.MachineID, cfg.EdgeProjects, met, logger, refused); err != nil {
			fatalListener(fmt.Sprintf("build the caller of the role service: %v", err))
		}
		if err := sides.start(starting); err != nil {
			refused(err)
		}
		if err := sides.service.granted(starting, client); err != nil {
			fatalListener(err)
		}
	} else {
		sides.registerSeries(met)
	}
	var webhookRepeats *webhook.RepeatGuard
	if intakeCfg.enabled() {
		webhookRepeats = openIntakeRepeatGuard(starting, client, cfg.NATSReplicas, logger.Slog())
	}
	copiesEnabled := webhookCfg.GitHub != nil && webhookCfg.GitHub.CICopies
	if !copiesEnabled {
		openWebhooks(webhookGate, hooks, publisher, ciLane, ciStore, mergeStateObserver, nil, webhookRepeats)
		logger.Info("envoy-listener webhooks open (NATS connected)")
	}

	registryOptions := []store.OpenOption{store.WithReplicas(cfg.NATSReplicas), store.WithLogger(logger.Slog()), store.WithLegacySubjectCounter(legacySubjects),
		store.WithRequestWait(storeRequestWait()),
		store.WithReaperCounters(checkCounters.reaper()),
		store.WithInterestStaleBound(listenerListStaleBound),
		store.WithUnreadableSubjects(unreadableSubjects),
		store.WithInterestScanIdleTimeout(listenerInterestScanIdle),
		store.WithServiceSince(func() time.Time {
			if l := podLease.Load(); l != nil {
				return l.Status().ServiceSince
			}
			return time.Time{}
		})}
	if controllerDeliveryGate {
		registryOptions = append(registryOptions, store.WithControllerDeliveryClaims(client))
		if edge != nil {
			registryOptions = append(registryOptions, store.WithEdgeControllerClaimAuthority(cfg.MachineID))
		}
	}
	if deliveryLease != nil {
		registryOptions = append(registryOptions, store.WithSharedRenewalFailures(consumer))
	}
	registry := openStartStore(client, logger, grantName(edge), "interest registry", []string{bus.InterestBucket, bus.RoleClaimBucket}, cfg.NATSReplicas, func(conn *nats.Conn) (*store.Registry, error) {
		return openExisting(awaitBuckets, func() (*store.Registry, error) {
			return store.Open(starting, conn, registryOptions...)
		})
	})
	var lists *roleLists
	if sides != nil {
		registry.GuardRoles(sides.serves, sides.namesHolder)
		lists = &roleLists{registry: registry, sides: sides, dispatch: dispatchPrincipal}
	}
	mergeStateSubs.set(registry)

	cacheReadyCtx, cacheReadyCancel := context.WithTimeout(context.Background(), 30*time.Second)
	if err := registry.WaitForCacheReady(cacheReadyCtx); err != nil {
		logger.Warn("interest or role claim cache warm-up did not complete; serving with possibly empty cache",
			slog.String("error", err.Error()))
	}
	cacheReadyCancel()
	eventline.RegisterRolesHeld(registry.RolesHeld)
	if copiesEnabled {
		epoch := openCICopyEpoch(starting, client, logger, copyStaleAnswers)
		openWebhooks(webhookGate, hooks, publisher, ciLane, ciStore, mergeStateObserver, func(ctx context.Context, subject string) (bool, error) {
			return registry.CaughtUpInterest(ctx, subject, renames.FormerTopic(subject))
		}, webhookRepeats, webhook.WithCICopies(true, epoch.Load, epoch.Read))
		logger.Info("envoy-listener webhooks open (NATS connected)")
	}

	sessionLiveWindow, sessionGoneHorizon, err := envconf.SessionWindows(logger.Slog(), os.LookupEnv)
	if err != nil {
		fatalListener(err)
	}
	sessionReapInterval, err := envconf.PositiveDuration(logger.Slog(), os.LookupEnv, "ENVOY_SESSION_REAP_INTERVAL", defaultSessionReapInterval)
	if err != nil {
		fatalListener(err)
	}
	roleClaimReapInterval, err := envconf.PositiveDuration(logger.Slog(), os.LookupEnv, "ENVOY_ROLE_CLAIM_REAP_INTERVAL", defaultRoleClaimReapInterval)
	if err != nil {
		fatalListener(err)
	}
	sessionConsumerSweepInterval, err := envconf.PositiveDuration(logger.Slog(), os.LookupEnv, "ENVOY_SESSION_CONSUMER_SWEEP_INTERVAL", defaultSessionConsumerSweepInterval)
	if err != nil {
		fatalListener(err)
	}
	sessionOptions := []session.SessionRegistryOption{
		session.WithSessionReplicas(cfg.NATSReplicas),
		session.WithSessionLogger(logger.Slog()),
		session.WithSessionMaxAge(cfg.SessionMaxAge),
		session.WithSessionLiveWindow(sessionLiveWindow),
		session.WithSessionGoneHorizon(sessionGoneHorizon),
		session.WithSessionRequestWait(storeRequestWait()),
		session.WithSessionScanIdleTimeout(listenerSessionScanIdle),
		session.WithSessionRereadDelay(listenerSessionRereadDelay),
		session.WithSessionStaleBound(listenerListStaleBound),
	}
	sessions := openStartStore(client, logger, grantName(edge), "session registry", []string{bus.SessionBucket}, cfg.NATSReplicas, func(conn *nats.Conn) (*session.SessionRegistry, error) {
		return openExisting(awaitBuckets, func() (*session.SessionRegistry, error) {
			return session.OpenSessionRegistry(starting, conn, sessionOptions...)
		})
	})
	if sides != nil {
		sides.sessions = sessions
	}
	if controllerDeliveryGate && edge == nil {
		authorityCtx, stopAuthority := context.WithCancel(starting)
		defer stopAuthority()
		subscription, err := serveEdgeControllerClaims(authorityCtx, client, registry, sessions, logger.Slog())
		if err != nil {
			fatalListener(fmt.Errorf("serve edge controller claims: %w", err))
		}
		defer subscription.Unsubscribe()
	}

	logger.Info("session record lifetime resolved; a session record is dropped this long after its last write",
		slog.String("ttl", sessions.TTL().String()),
		slog.String("live_window", sessionLiveWindow.String()),
		slog.String("gone_horizon", sessionGoneHorizon.String()),
		slog.String("reap_interval", sessionReapInterval.String()),
		slog.String("role_claim_reap_interval", roleClaimReapInterval.String()))

	if maxAge := sessions.TTL(); maxAge <= sessionGoneHorizon {
		logger.Warn("session store keeps a record no longer than the gone horizon; a stalled session's record ends before it reads gone; "+bucketAgeAdvice(cfg.HostListener),
			slog.String("session_max_age", maxAge.String()),
			slog.String("session_gone_horizon", sessionGoneHorizon.String()))
	}

	lastSeenCtx, stopLastSeen := context.WithCancel(context.Background())
	var lastSeenTried <-chan struct{}
	if edge == nil {
		lastSeenTried = startLastSeenBucket(lastSeenCtx, client, cfg.NATSReplicas, sessions, logger)
	} else {
		logger.Info(lastSeenNotOpenedLine, slog.String("bucket", bus.LastSeenBucket))
	}

	sessionCacheReadyCtx, sessionCacheReadyCancel := context.WithTimeout(context.Background(), 30*time.Second)
	if err := sessions.WaitForCacheReady(sessionCacheReadyCtx); err != nil {
		logger.Warn("session cache warm-up timed out; serving with possibly empty cache",
			slog.String("error", err.Error()))
	}
	sessionCacheReadyCancel()

	agentsConn := client.Connection()
	legionAgents := openLegionAgentRegistry(agentsConn, logger, legionagents.WithReplicas(cfg.NATSReplicas), legionagents.WithLogger(logger.Slog()),
		legionagents.WithOpenWait(storeRequestWait()), legionagents.WithReadWait(storeRequestWait()))

	knownConn := client.Connection()
	known, knownErr := session.OpenKnownSessions(
		starting,
		knownConn,
		session.WithKnownSessionReplicas(cfg.NATSReplicas),
		session.WithKnownSessionLogger(logger.Slog()),
		session.WithKnownSessionOpenWait(storeRequestWait()),
		session.WithKnownSessionServeWait(storeRequestWait()),
		session.WithKnownSessionTouches(knownTouchSessions(sessions, cfg.MachineID)),
		session.WithKnownSessionCounters(checkCounters.knownSessions()),
	)
	if knownErr != nil {
		logger.Error("the known-session store was not built; no session's 30-day record is written or read for the life of this listener",
			slog.String("bucket", bus.KnownSessionBucket), slog.String("error", knownErr.Error()))
	}
	if known.BucketMissing() {
		missing.foundMissingAtStart()
	}

	knownCacheReadyCtx, knownCacheReadyCancel := context.WithTimeout(context.Background(), 30*time.Second)
	if err := known.WaitForCacheReady(knownCacheReadyCtx); err != nil {
		logger.Warn("known-session cache warm-up did not complete; until it does a send to a session with no live entry and a list that includes the unresponsive sessions can answer 503, and a publish carries no recipient counts",
			slog.String("bucket", bus.KnownSessionBucket), slog.String("error", err.Error()))
	}
	knownCacheReadyCancel()

	caches := listenerCaches(registry, sessions, ciStore, missing)
	hookListenerKVWatchers(client, caches)
	movesCtx, stopMoves := context.WithCancel(context.Background())
	client.AddDrainHook(func(context.Context) { stopMoves() })
	hookOpenedStore(movesCtx, client, logger, "legion agent registry", agentsConn, legionAgents.reconnect)
	client.AddDrainHook(legionAgents.close)
	client.AddDisconnectHook(known.Disconnected)
	hookOpenedStore(movesCtx, client, logger, "known-session store", knownConn, knownSessionMoveHook(known, logger))
	client.AddDrainHook(known.EndWatch)

	ledger, joining := newDeliveryLedger(deliveryLease, cfg.MachineID, deliveryHandlingLimit)

	unplaceableRetryWindow := envconf.Duration(logger.Slog(), os.LookupEnv, "ENVOY_UNPLACEABLE_RETRY_WINDOW", defaultUnplaceableRetryWindow)

	reports := newReportKeeper(clock.Real(), newReportsDroppedCounter(met))
	stopping, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	leaveOnSignal := sync.OnceFunc(func() {
		logger.Info("received signal, shutting down", slog.String("signal", context.Cause(stopping).Error()), slog.String("phase", "startup"))
		reports.leave(1)
	})
	handOver := context.AfterFunc(stopping, leaveOnSignal)
	start.exit = reports.leave
	passesCtx, stopPasses := context.WithCancel(context.Background())
	pushesCtx, stopPushes := context.WithCancel(context.Background())
	var wakes *wakeReporter
	if edge == nil {
		wakes = newWakeReporter(reports, client)
	}

	var handoff *legionHandoff
	if edge == nil {
		handoff = &legionHandoff{client: client, registry: registry, sessions: sessions, agents: legionAgents, logger: logger}
	}
	private := privateProjectsFor(cfg, endpointsOn, client, logger, os.LookupEnv)
	copiesRead := &firstReadiness{}
	var leaseNow func() *lease
	if edge == nil {
		leaseNow = podLease.Load
	}
	deliveryConfig := listenerDeliveryHandlerConfig{
		client:                 client,
		controllerDeliveryGate: controllerDeliveryGate,
		edge:                   edge,
		private:                private,
		besideDispatch:         cfg.NoSessionConsumerGrant,
		repositoryRenames:      renames,
		forwardRole:            startRoleForward(client, clock.Real(), sides.serves),
		registry:               registry,
		sessions:               sessions,
		known:                  known,
		machineID:              cfg.MachineID,
		ledger:                 ledger,
		ledgerReconnected:      ledgerConnected(leaseNow),
		logger:                 logger,
		messagesReceived:       messagesReceived,
		messagesDelivered:      messagesDelivered,
		messagesNAKed:          messagesNAKed,
		deliveryDuration:       deliveryDuration,
		roleKeptExpired:        roleKeptExpired,
		outcomes:               deliverySeries.outcomes,
		roleDeadLetters:        roleDeadLetters,
		roleReceipts:           roleReceipts,
		roleKeptExpiryNotices:  roleKeptExpiryNotices,
		roleKeptUndecodable:    roleKeptUndecodable,
		handoversPending:       handoversPending,
		roleKeptSweepWalked:    roleKeptSweepWalked,
		roleKeptSweepPasses:    roleKeptSweepPasses,
		roleKeptSweepHoldAge:   roleKeptSweepHoldAge,
		publishDeadLetter:      client.PublishOwnNotice,
		publishExpiryNotice:    client.PublishKeptCopyExpiry,
		keepPublish:            client.PublishStoredAckKeptFor,
		sides:                  sides,
		roleLaneElsewhere: met.NewCounter("envoy_listener_role_lane_messages_elsewhere_total",
			"Messages that a program wrote straight into the stream for a role that this listener does not serve, by side: each is kept for its hour and handed to nobody"),
		laneRefused:          laneRefused,
		sourceRefused:        sourceRefused,
		originCopiesTooLarge: originCopiesTooLarge,
		originsDropped:       originsDropped,

		roleKeptExpiredUnaccounted: roleKeptExpiredUnaccounted,

		fanoutUnresponsiveSkips: fanoutUnresponsiveSkips,
		wakesWithoutProject:     wakesWithoutProject,
		wakesSharedOnly:         cfg.HostListener,

		unplaceableRetryWindow: unplaceableRetryWindow,
		consumerHold:           consumerCopyHold,
		deferredUnplaceable:    newUnplaceableDeferrals(max(unplaceableRetryWindow, consumerCopyHold)),
		roleKeepDrains:         newRoleKeepGuards(),
		privateProjects:        walkedPrivateProjects(cfg, private),
		followedWakes:          &followedWakeMemo{},
		undecided:              newUndecidedMessages(copiesRead),
		reports:                reports,
		handoff:                handoff,
		handoffGiveUpWindow:    legionHandoffWindow(),
		now:                    time.Now,
		consumerGrant:          &consumerGrantAnswer{},
	}
	if wakes != nil {
		wakes.store = deliveryConfig.wakeStore()
	}
	deliveryConfig = wireRoleForwarder(deliveryConfig)
	roleForwards := deliveryConfig.roleForwards

	inactiveThreshold := inactiveThresholdFor(sessions, sessionReapInterval, sessionConsumerSweepInterval)
	var delivery *sessionDelivery
	rewrites := newSessionRewrites(sessions, clock.Real(), checkCounters.SessionConsumerRepairRewrites, logger)
	interestRowHeld := newInterestRowHeldCounter(met)
	relays := openStartConnection(logger, start, "session consumer connection failed; retrying",
		"session consumer connection failed: every session is delivered through a consumer of its own", relayRepliesRefusedLine,
		func() (*sessionRelays, error) {
			var err error
			if delivery, err = startSessionDelivery(cfg, inactiveThreshold, client, logger, edge, start); err != nil {
				return nil, err
			}
			delivery.checkCounters = checkCounters
			delivery.rewrites = rewrites
			delivery.sessions = sessions
			delivery.registrationCallBudget = storeRequestWait()
			delivery.interestRowHeld = interestRowHeld
			delivery.consumerCounts = deliverySeries.consumers
			delivery.outcomes = deliverySeries.outcomes
			if !cfg.HostListener {
				delivery.followRecords(passesCtx, sessionpath.New(sessionpath.Options{API: readTransfers(client, edge != nil), Clock: clock.Real(), Logger: logger.Slog()}))
			}
			relays, err := startSessionRelays(delivery, deliveryConfig, bindings)
			if err != nil {
				delivery.close()
				return nil, err
			}
			delivery.followMarks()
			relays.setLog(relayLog)
			return relays, nil
		})
	deliveryConfig.recipients = &nativeRecipients{client: client, clock: clock.Real(), delivery: delivery, logger: logger}
	observeSessionConsumers(delivery.consumers)
	serveInterestRowsHeld(met, delivery)
	serveSessionMoves(met, delivery.paths)
	deliveryConfig.consumerGrant.set(delivery.holdsConsumerGrant)
	deliveryConfig.consumerGrant.setRefused(delivery.grantRefused)
	if !cfg.HostListener {
		recordFreedRoles(registry, deliveryConfig)
	}
	relays.restartWait = func() time.Duration { return relayRestartWait(podLease.Load()) }
	converted := func(err error) {
		logger.Error("session consumer naming stops the listener: "+err.Error(), slog.String("error", err.Error()))
		reports.leave(1)
	}
	if err := startConsumerNaming(cfg, delivery.consumers, newFinishedDeletes(passesCtx, delivery, sessions), client, met, logger, converted); err != nil {
		logger.Error("session consumer naming refuses the start: "+err.Error(), slog.String("error", err.Error()))
		delivery.close()
		client.Connection().Close()
		reports.leave(1)
	}
	asked, unread := ensureClickHouseDurable(context.Background(), logger.Slog(), edge, cfg.HostListener, delivery.holdsConsumerGrant, client)
	if asked || unread {
		client.HoldRetention()
	}
	if edge == nil && !cfg.HostListener && !cfg.NoSessionConsumerGrant && brokerTokenAuth != nil {
		if _, err := serveControllerFeedIntake(passesCtx, client, brokerTokenAuth.feedVerifier, registry, sessions); err != nil {
			logger.Error("controller feed intake subscription failed", slog.Any("error", err))
			relays.stop(context.Background())
			delivery.close()
			client.Connection().Close()
			exitListener(1)
		}
	}
	var sockets *relaySockets
	if edge != nil {
		socketsClient := openStartConnection(logger, start, "relay socket connection failed; retrying", "relay socket connection failed", relaySocketsRefusedLine, func() (*bus.Client, error) {
			return connectRelaySockets(cfg, edge, start)
		})
		sockets = newRelaySockets(socketsClient, brokerTokenAuth, logger)
		sockets.records, sockets.delivery = records, delivery
	}
	var repositories *edgeRepositories
	if len(cfg.EdgeProjects) > 0 {
		repositories = newEdgeRepositories(brokerConfig.BrokerURL, brokerConfig.account(), cfg.EdgeProjects, newEdgeWithheldCounter(met), logger)
		repositories.renames = renames
		relays.repositories = repositories
		sockets.repositories, sockets.entries, sockets.laneRefused = repositories, relays.entries, laneRefused
		repositories.refresh(context.Background())
	}

	lane := startRoleLane(cfg, edge, coreNATSDeliveryHandler(deliveryConfig), roleForwards, met, logger, start)
	met.NewGaugeFunc("envoy_role_forwards_outstanding", "Role forwards queued behind their holder or waiting for their outcome", func() int64 {
		return int64(roleForwards.outstanding())
	})

	var stopPrivate func()
	var privateDone chan struct{}
	if private != nil {
		private.refresh(context.Background())
		var privateCtx context.Context
		privateCtx, stopPrivate = context.WithCancel(context.Background())
		privateDone = make(chan struct{})
		go func() {
			defer close(privateDone)
			ticker := time.NewTicker(privateProjectsRefresh)
			defer ticker.Stop()
			private.run(privateCtx, ticker.C)
		}()
		relays.private, relays.privateWithheld = private, newPrivateWithheldCounter(met)
		met.NewGaugeFunc("envoy_private_projects_unknown",
			"1 while the listener holds no list of private projects it may act on - no read has answered since its start or for longer than 30 s, its NATS grant refuses the reads, the bucket is missing or unfinished after this listener read a finished list or, with ENVOY_STREAMS_OPERATOR_MADE=1 or ENVOY_DISPATCH_ENDPOINTS=on, at any read, or a read failed after one that found the bucket missing or unfinished before the first finished list - so it answers 503 private_projects_unknown to a broker token's act for a project the token does not name and holds frames that need the list; 0 while it holds one, as while envoy_private_projects_absent reads 1",
			private.unknown)
		met.NewGaugeFunc("envoy_private_projects_absent",
			"1 while the listener's last read, no more than 30 s ago, found the private projects' bucket missing or not finished by Dispatch's writer and this listener has never read a finished list, so it reads no project as private, as before the private projects, and holds Slack messages for every session; 0 otherwise, and always with ENVOY_STREAMS_OPERATOR_MADE=1 or ENVOY_DISPATCH_ENDPOINTS=on: a failed read after such a reading leaves no list, and envoy_private_projects_unknown reads 1",
			private.absent)
	}
	checkWaitShutdown, stopCIWaits := context.WithCancel(context.Background())
	defer stopCIWaits()
	parts := listenerParts{
		server:       server,
		profile:      profileServer,
		client:       client,
		lane:         lane,
		delivery:     delivery,
		relays:       relays,
		sockets:      sockets,
		caches:       caches,
		known:        known,
		stopPasses:   stopPasses,
		stopPushes:   stopPushes,
		stopLastSeen: stopLastSeen,
		reports:      reports,
		records:      records,
		rewrites:     rewrites,
		handovers:    deliveryConfig.roleKeepDrains,
		stopCIWaits:  stopCIWaits,
		stopPrivate:  stopPrivate,
		privateDone:  privateDone,
	}

	if !handOver() {
		leaveOnSignal()
	}
	observationStopsWith(stopping)

	sessionLive, _ := sessions.Windows()

	ciDebounce := envconf.Duration(logger.Slog(), os.LookupEnv, "ENVOY_CI_DEBOUNCE", 5*time.Second)
	receiver := newDurableReceiver(durableReceiverOptions{
		client:    client,
		consumer:  consumer,
		undecided: deliveryConfig.undecided,
		unreadCopies: func() error {
			return copiesRead.unreadCopies(registry, sessions)
		},
		handle: jetStreamDeliveryHandler(deliveryConfig),
		relays: relays,
		consumerHolds: func(since time.Time) []uint64 {
			return deliveryConfig.deferredUnplaceable.consumerHoldsWaiting(since, deliveryConfig.copyHold())
		},
		refused: func(err error) {
			logger.Error(durableRefusedLine, slog.String("error", err.Error()))
			_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
		},
		logger:   logger,
		timing:   productionReceiveConfig(),
		bindings: bindings,
	}, deliveryLease)
	brokerTokenAuth.follow(movesCtx, client, logger)

	ready := &listenerDeps{
		sides:             sides,
		lists:             lists,
		roleSendsTooLarge: newRoleSendsTooLarge(met),

		client:        client,
		roleLane:      lane.client,
		consumers:     delivery,
		registry:      registry,
		sessions:      sessions,
		known:         known,
		checkCounters: checkCounters,
		legionAgents:  legionAgents,
		handoff:       handoff,
		ciStore:       ciStore,
		caches:        caches,
		receiver:      receiver,
		streamName:    bus.Stream,
		wakes:         wakes,
		delivery:      &deliveryConfig,
		confirmed:     dedupe.New[bus.MsgKey](10 * time.Minute),

		sendsToUnresponsive:     sendsToUnresponsive,
		registrationRefusals:    registrationRefusals,
		records:                 records,
		wakesWithoutProject:     wakesWithoutProject,
		senderLimit:             senderMessageLimit,
		dispatchPrincipal:       dispatchPrincipal,
		legacyDispatchPrincipal: legacyDispatchPrincipal,
		relaySockets:            sockets,
		repositories:            repositories,
		privateProjects:         private,
		presence:                &presenceWriter{client: client, clock: clock.Real(), logger: logger, writes: presenceWrites},
		repositoryWarnings:      &repositoryWarningCache{},
		lookupLaneWarnings:      &lookupLaneWarnings{},
		registrationBudget:      storeRequestWait(),
		checkWaitShutdown:       checkWaitShutdown,
		taskReplicas:            cfg.NATSReplicas,
		taskMachine:             cfg.MachineID,

		keepRoleWithoutSourceSession: keepRoleWithoutSourceSession,
		finishedBodyLimit:            finishedBodyLimit,
		finishedBodyRefused:          finishedBodyRefused,
		legionKeyPolicy:              legionKeys,
	}
	loops := &holderLoops{
		deps:                         ready,
		sweep:                        newSessionConsumerSweep(edge, delivery, sessions, ready, relays, logger),
		relays:                       relays,
		logger:                       logger,
		machineID:                    cfg.MachineID,
		sessionLive:                  sessionLive,
		sessionReapInterval:          sessionReapInterval,
		roleClaimReapInterval:        roleClaimReapInterval,
		sessionConsumerSweepInterval: sessionConsumerSweepInterval,
		sessionsReaped:               sessionsReaped,
		storedAfterLastSeen:          sessionStoredAfterLastSeen,
		publisher:                    publisher,
		ciDebounce:                   ciDebounce,
		ciLegacyHeld:                 ciLegacyHeld,
	}
	walksDelivery := deliveryConfig
	walksDelivery.clock = keptWalksClock()
	kvLoopsDone := []<-chan struct{}{startKeptRoleWalks(passesCtx, walksDelivery, roleWakeInterval,
		sweepPhase(sweepPhaseSeed("kept role sweep"), roleWakeInterval))}
	if sides != nil {
		kvLoopsDone = append(kvLoopsDone, sides.follow(passesCtx))
	}
	if ciStore != nil {
		kvLoopsDone = append(kvLoopsDone, startCIRepairs(passesCtx, client, ciStore, webhookCfg.GitHub.VerdictAppID, logger.Slog()))
	}
	if controllerDeliveryGate && edge == nil {
		kvLoopsDone = append(kvLoopsDone, startControllerClaimRecovery(passesCtx, registry, logger.Slog()))
	}
	kvLoopsDone = append(kvLoopsDone, startSweep(passesCtx, clock.Real(), interestRowRecheckInterval,
		sweepPhase(sweepPhaseSeed("interest row recheck"), interestRowRecheckInterval),
		func(ctx context.Context) { delivery.recheckHeldRows(ctx, registry, sessions) }))
	kvLoopsDone = append(kvLoopsDone, startEndedSessionPrune(passesCtx, clock.Real(), delivery, loops.sessionConsumerSweepInterval,
		sweepPhase(sweepPhaseSeed("ended session prune"), loops.sessionConsumerSweepInterval)))
	if mergeStateReady != nil {
		done := make(chan struct{})
		go func() {
			defer close(done)
			mergeStateReady.open(passesCtx, mergeState, func(ctx context.Context) error {
				return mergestate.Open(ctx, client, cfg.NATSReplicas)
			}, logger.Slog())
		}()
		kvLoopsDone = append(kvLoopsDone, done, mergeStateReady.startPushes(pushesCtx, client))
		loops.mergeState = mergeStateReady
	}
	if lastSeenTried != nil {
		<-lastSeenTried
	}
	if err := parts.startIntakeReader(stopping, intakeCfg, webhookGate, webhookCfg, met, logger.Slog()); err != nil {
		fatalListener(err)
	}
	openV1Routes(v1Gate, ready, &v1Deps, cfg.MachineID, logger, listeningAt)
	if endpointsOn {
		served, err := newDispatchEndpoints(ready, cfg.MachineID, endpointSeries, logger)
		if err != nil {
			logger.Error("the endpoints for Dispatch cannot be served", slog.String("error", err.Error()))
			shutdownListener(logger, parts, listenerLoops{receiver: receiver, kvLoopsDone: kvLoopsDone})
		}
		served.start()
		endpoints.Store(served)
		parts.endpoints = served
	}
	parts.rolePass = startRolePass(ready, os.LookupEnv, rolePassStands, apiAuthConfig.requests, logger)
	parts.roleQuestion = startRoleQuestion(ready, os.LookupEnv, roleQuestionStands, apiAuthConfig.requests, logger)

	if deliveryLease != nil {
		deliveryLease.heldBetween = bindings.heldBetween
		deliveryLease.Start(context.Background(), receiver.receiveUp)
	}
	receiver.observeSessionConsumerEnds = loops.observeSessionConsumerEnds
	receiver.Start(loops.start)
	if joining != nil && leaseOpen != nil {
		startLeaseJoin(receiver, leaseOpen, client, &podLease, joining, cfg.NATSReplicas, cfg.MachineID, instance, logger)
	}
	deps.Store(ready)
	logger.Info("envoy-listener ready (NATS connected)")

	if edge == nil {
		startListenerReadyReports(passesCtx, wakes, logger, listenerReadyInterval)
	}

	kvLoopsDone = append(kvLoopsDone, delivery.startFollowingPaths(passesCtx))
	startLegacySubjectsLog(passesCtx, logger, met, legacySubjectsLogInterval)

	kvLoopsDone = append(kvLoopsDone, startPresenceObserver(passesCtx, relays, streamPresenceReads{consumers: delivery.consumers, client: client}, presenceClock(), listenerPresenceInterval, logger))
	kvLoopsDone = append(kvLoopsDone, startListenersRecord(passesCtx, cfg, client, clock.Real(), logger))

	monitorCtx, monitorCancel := context.WithCancel(context.Background())
	var durableErr error
	probeDurable := func() error {
		durableErr = receiver.probe(monitorCtx)
		return durableErr
	}
	monitorDone := make(chan struct{})
	go func() {
		defer close(monitorDone)
		runSelfHealthMonitor(
			monitorCtx,
			clock.Real(),
			logger,
			func() error {
				observeBeforeHealthCheck(stopping)
				return probeSelfHealth(monitorCtx, logger, client.JS(), copied, known, missing, caches, lane.client, probeDurable)
			},
			func(err error) bool {
				return isUnrecoverableSelfHealthFailure(err, client, caches)
			},
			client.Connected,
			func() error {
				return rebuildListenerDependencies(monitorCtx, client, caches, probeDurable, func(ctx context.Context) error {
					err := receiver.resubscribe(ctx)
					if err == nil {
						durableErr = nil
					} else if grantRefused(err) {
						select {
						case receiver.reconnects <- struct{}{}:
						default:
						}
					}
					return err
				})
			},
			func() {
				receiver.terminate(durableErr, func() {
					_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
				})
			},
			listenerSelfHealthInterval,
			3,
		)
	}()

	select {
	case err := <-fatal:
		logger.Error("fatal error", slog.String("error", err.Error()))
	case <-stopping.Done():
		logger.Info("received signal, shutting down", slog.String("signal", context.Cause(stopping).Error()))
	}
	shutdownListener(logger, parts, listenerLoops{
		stop:        monitorCancel,
		monitorDone: monitorDone,
		receiver:    receiver,
		kvLoopsDone: kvLoopsDone,
	})
}

func startSweep(ctx context.Context, clk clock.Clock, interval, phase time.Duration, pass func(context.Context)) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			wait := clk.NewTimer(untilPhase(clk.Now(), interval, phase))
			select {
			case <-ctx.Done():
				wait.Stop()
				return
			case <-wait.C():
			}
			pass(ctx)
		}
	}()
	return done
}

func untilPhase(now time.Time, interval, phase time.Duration) time.Duration {
	wait := phase - time.Duration(now.UnixNano()%int64(interval))
	if wait <= 0 {
		wait += interval
	}
	return wait
}

func sweepPhase(seed string, interval time.Duration) time.Duration {
	hash := fnv.New64a()
	_, _ = hash.Write([]byte(seed))
	return time.Duration(hash.Sum64() % uint64(interval))
}

func sweepPhaseSeed(sweep string) string {
	host, err := os.Hostname()
	if err != nil || host == "" {
		host = id.New()
	}
	return host + " " + sweep
}

type listenerLoops struct {
	stop              func()
	monitorDone       <-chan struct{}
	receiver          *durableReceiver
	kvLoopsDone       []<-chan struct{}
	beforeKVLoopsWait func()
}

type listenerParts struct {
	server       *http.Server
	profile      *http.Server
	client       *bus.Client
	lane         roleLane
	rolePass     *rolePass
	roleQuestion *rolePass
	delivery     *sessionDelivery
	relays       *sessionRelays
	sockets      *relaySockets
	caches       []listenerCache
	known        *session.KnownSessions
	stopPasses   func()
	stopPushes   func()
	stopLastSeen func()
	stopIntake   context.CancelFunc
	intakeDone   <-chan struct{}
	reports      *reportKeeper
	records      *censusRecords
	rewrites     *sessionRewrites
	handovers    *roleKeepGuards
	stopCIWaits  context.CancelFunc
	stopPrivate  func()
	privateDone  <-chan struct{}
	clock        clock.Clock
	endpoints    *dispatchEndpoints
}

const (
	stopHTTPGrace       = 10 * time.Second
	stopLaneDrain       = 3 * time.Second
	stopLaneGrace       = stopLaneDrain + roleForwardTimeout
	stopClientDrain     = 13 * time.Second
	stopBudget          = stopHTTPGrace + stopLaneGrace + stopClientDrain
	listenerGraceMargin = 7 * time.Second
)

var stopHTTPGraceBuild string

func listenerStopHTTPGrace() time.Duration {
	return listenerBuildDuration("stopHTTPGraceBuild", stopHTTPGraceBuild, stopHTTPGrace)
}

func listenerStopBudget() time.Duration {
	return listenerStopHTTPGrace() + stopLaneDrain + listenerLaneForwardTimeout + stopClientDrain
}

func shutdownListener(logger *logging.Logger, parts listenerParts, loops listenerLoops) {
	deadline := time.Now().Add(listenerStopBudget())
	stopListener(logger, parts, loops)
	parts.records.testHooks().exiting()
	parts.reports.seal()
	eventline.StopBy(deadline)
	exitListener(1)
}

func exitListener(code int) {
	os.Exit(code)
}

func fatalListener(v ...any) {
	_ = log.Output(2, fmt.Sprint(v...))
	exitListener(1)
}

func stopListener(logger *logging.Logger, parts listenerParts, loops listenerLoops) {
	if parts.stopCIWaits != nil {
		parts.stopCIWaits()
	}
	if parts.stopIntake != nil {
		parts.stopIntake()
	}
	if loops.stop != nil {
		loops.stop()
	}
	parts.rolePass.drain()
	parts.roleQuestion.drain()
	parts.rewrites.stopping()
	if parts.stopPasses != nil {
		parts.stopPasses()
	}
	if parts.stopLastSeen != nil {
		parts.stopLastSeen()
	}
	if parts.stopPrivate != nil {
		parts.stopPrivate()
	}
	parts.handovers.end()

	clk := cmp.Or(parts.clock, clock.Real())
	shutdownCtx, cancel := clock.WithShownTimeout(clk, context.Background(), listenerStopHTTPGrace())
	defer cancel()
	handBackCtx, endHandBack := clock.WithShownTimeout(clk, context.Background(), handBackMax)
	defer endHandBack()
	loops.receiver.Stop(shutdownCtx)

	parts.relays.stop(shutdownCtx)
	parts.sockets.stop()
	if parts.profile != nil {
		_ = parts.profile.Close()
	}
	shutdownErr := parts.server.Shutdown(shutdownCtx)
	if shutdownErr != nil {
		logger.Warn("http shutdown error", slog.String("error", shutdownErr.Error()))
	}
	parts.endpoints.stop(shutdownCtx)
	if !parts.rolePass.await(shutdownCtx) {
		logger.Warn("role sends handed over still running at shutdown")
	}
	if !parts.roleQuestion.await(shutdownCtx) {
		logger.Warn("questions who holds a role still running at shutdown")
	}
	parts.delivery.awaitDeletes(shutdownCtx)
	parts.delivery.drain(shutdownCtx)

	if loops.monitorDone != nil && !closedWithin(shutdownCtx, loops.monitorDone) {
		logger.Warn("self-health monitor still running at shutdown")
	}
	observeBeforeKVLoopsWait()
	if loops.beforeKVLoopsWait != nil {
		loops.beforeKVLoopsWait()
	}
	if parts.intakeDone != nil && !closedWithin(shutdownCtx, parts.intakeDone) {
		logger.Warn("intake reader still running at shutdown")
	}
	if parts.stopPushes != nil {
		parts.stopPushes()
	}
	for _, done := range loops.kvLoopsDone {
		if !closedWithin(shutdownCtx, done) {
			logger.Warn("a background loop still running at shutdown")
		}
	}
	if parts.privateDone != nil && !closedWithin(shutdownCtx, parts.privateDone) {
		logger.Warn("a read of the private projects still running at shutdown")
	}
	if !parts.handovers.await(shutdownCtx) {
		logger.Warn("role handovers still running at shutdown")
	}
	parts.rewrites.close()
	parts.rewrites.await(shutdownCtx)
	parts.lane.drain(logger, stopLaneDrain)
	parts.reports.stop(shutdownCtx)
	for _, c := range parts.caches {
		c.cache.StopWatch()
	}
	parts.known.StopWatch()
	if !loops.receiver.awaitStopped(handBackCtx) {
		logger.Warn("the receive stop's hand-back still running at its bound; the lease's close and the main client's drain end it")
	}
	observeBeforeDrain()
	clientCtx, endClient := clock.WithShownTimeout(clk, context.Background(), stopClientDrain)
	defer endClient()
	var leaseClosed <-chan struct{}
	l := loops.receiver.lease.Load()
	if l == nil {
		l = loops.receiver.joined.Load()
	}
	if l != nil {
		leaseClosed = l.Disconnect()
	}
	if err := parts.client.Drain(stopClientDrain); err != nil {
		logger.Warn("nats drain error", slog.String("error", err.Error()))
	}
	handedOver := parts.handovers.await(clientCtx)
	if !parts.reports.await(clientCtx, parts.lane.forwards) || !handedOver {
		logger.Warn("a delivery, a request or a report of one still running at shutdown")
	}
	if leaseClosed != nil && !closedWithin(clientCtx, leaseClosed) {
		logger.Warn("the lease's connection still closing at shutdown")
	}

	parts.records.stopping(shutdownErr, parts.sockets)
	logger.Info("envoy-listener shutdown complete")
}

func bucketAgeAdvice(hostListener bool) string {
	if hostListener {
		return "a host's listener may not change the bucket: set ENVOY_SESSION_MAX_AGE on a listener with a NATS user of its own"
	}
	return "raise ENVOY_SESSION_MAX_AGE"
}
