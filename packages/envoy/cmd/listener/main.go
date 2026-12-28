package main

import (
	"context"
	"encoding/json"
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
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/census"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/config"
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
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/webhook"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenfd"
	"github.com/sjawhar/envoy/topology"
)

type listenerDeps struct {
	client                       *bus.Client
	registry                     *store.Registry
	sessions                     *session.SessionRegistry
	checkCounters                productionCheckCounters
	clock                        clock.Clock
	known                        *session.KnownSessions
	legionAgents                 *legionAgentRegistry
	handoff                      *legionHandoff
	keepRoleWithoutSourceSession bool
	legionKeyPolicy              legionKeyPolicy
	ciStore                      *cistore.Store
	roleLane                     *bus.Client
	consumers                    *sessionDelivery
	caches                       []listenerCache
	wakes                        *wakeReporter
	consumer                     string
	streamName                   string
	streamInfo                   streamInfoLookup
	repositoryWarnings           *repositoryWarningCache
	delivery                     *listenerDeliveryHandlerConfig
	confirmed                    *dedupe.Cache[bus.MsgKey]
	sendsToUnresponsive          *metrics.Counter
	registrationRefusals         *registrationRefusals
	wakesWithoutProject          *metrics.Counter
	senderLimit                  *senderLimit
	dispatchPrincipal            string
	relaySockets                 *relaySockets
	repositories                 *edgeRepositories
	privateProjects              *privateProjects
	registrationBudget           time.Duration
	afterRegistrationUnlock      func(sessionID string)
	beforeUnsubscribeAnswer      func(sessionID string)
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

func sessionLastHeartbeat(sessions *session.SessionRegistry) func(string) int64 {
	return func(id string) int64 {
		entry, _ := sessions.Get(id)
		return lastSeenOf(sessions, id, entry)
	}
}

func knownTouchSessions(sessions *session.SessionRegistry, machineID string) session.KnownSessionTouches {
	return session.KnownSessionTouches{
		Sessions: func() []session.ListedSession {
			entries, _ := sessions.List(session.IncludeUnresponsive())
			var listed []session.ListedSession
			for _, entry := range entries {
				if entry.MachineID == machineID {
					listed = append(listed, session.ListedSession{SessionID: entry.SessionID, UpdatedAt: entry.UpdatedAt})
				}
			}
			return listed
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
	consumer string,
	handler nats.MsgHandler,
	rebound func(),
	bindings *bindEvidenceHolder,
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
	observeBeforeBind(ctx)
	acquisition := bindings.acquire()
	if durableErr := startListenerSubscriptionWithin(ctx, client, consumer, handler, acquisition); durableErr != nil {
		return errors.Join(err, fmt.Errorf("recreate durable consumer: %w", durableErr))
	}
	if boundErr := awaitDurableBound(ctx, clock.Real(), client, consumer, durableRebindInterval, durableRebindDeadline); boundErr != nil {
		return errors.Join(err, fmt.Errorf("rebind durable consumer: %w", boundErr))
	}
	acquisition.bound(client.SubSubject())
	if rebound != nil {
		rebound()
	}
	return err
}

const disconnectedFailureThreshold = 20

const attemptCacheTTL = 5 * time.Minute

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
	disconnectedFailures := 0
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
			disconnected := readsDisconnected()
			bound := threshold
			if disconnected {
				bound = disconnectedFailureThreshold
			}
			logger.Warn("self-health probe failed", slog.Int("consecutive", failures), slog.Int("threshold", bound), slog.String("error", err.Error()))
			if disconnected {
				disconnectedFailures++
				terminalFailures = 0
				if disconnectedFailures >= disconnectedFailureThreshold {
					logger.Error("self-health disconnected failure threshold exceeded; terminating for restart",
						slog.Int("consecutive", disconnectedFailures),
						slog.String("error", err.Error()),
					)
					if terminate != nil {
						terminate()
					}
					return
				}
				continue
			}
			disconnectedFailures = 0
			if isUnrecoverable == nil || !isUnrecoverable(err) {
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
						if readsDisconnected() {
							disconnectedFailures = 1
						} else if rebuildCannotRepair(err) {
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
			disconnectedFailures = 0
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
	return lane != nil && (!lane.Connected() || !lane.CoreSubOK())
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

func sessionHealthFields(sessions *session.SessionRegistry) *listenerwire.SessionCache {
	watchError := ""
	if err := sessions.WatchErr(); err != nil {
		watchError = err.Error()
	}
	_, goneHorizon := sessions.Windows()
	return &listenerwire.SessionCache{
		SessionCacheReady:  sessions.CacheReady(),
		SessionCacheSize:   sessions.CacheSize(),
		SessionWatchError:  watchError,
		SessionMaxAge:      sessions.TTL().String(),
		SessionGoneHorizon: goneHorizon.String(),
	}
}

type healthAnswer struct {
	code int
	body listenerwire.Health
}

func healthzHandler(deps *atomic.Pointer[listenerDeps], missing *missingBuckets, starting *atomic.Pointer[bus.Client], issuers func(*listenerwire.Health)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if d := deps.Load(); d != nil {
			writeHealth(w, listenerHealth(r.Context(), d, missing), issuers)
			return
		}
		if names := missing.required(); len(names) > 0 {
			writeHealth(w, waitingForBuckets(names), issuers)
			return
		}
		if starting != nil {
			ctx, cancel := context.WithTimeout(r.Context(), healthzBudget)
			defer cancel()
			if body := startingSelectionHealth(ctx, starting.Load()); body != nil {
				writeHealth(w, healthAnswer{http.StatusServiceUnavailable, *body}, issuers)
				return
			}
		}
		writeHealth(w, healthAnswer{http.StatusOK, listenerwire.Health{Status: listenerwire.HealthStarting}}, issuers)
	}
}

func sessionSelectionHealth(ctx context.Context, d *listenerDeps) error {
	if d.consumers == nil || d.consumers.consumers == nil {
		return nil
	}
	return d.consumers.consumers.SelectionHealth(ctx)
}

func listenerHealth(ctx context.Context, d *listenerDeps, missing *missingBuckets) healthAnswer {
	unhealthy := func(body listenerwire.Health) healthAnswer {
		body.Status = listenerwire.HealthUnhealthy
		return healthAnswer{http.StatusServiceUnavailable, body}
	}
	ctx, cancel := clock.WithShownTimeout(d.clk(), ctx, storeRequestWaitOr(healthzBudget))
	defer cancel()
	if err := busAnswers(ctx, d); err != nil {
		return unhealthy(listenerwire.Health{Error: "nats unavailable"})
	}
	if !d.client.SubOK() {
		return unhealthy(listenerwire.Health{Error: "subscription inactive"})
	}
	if roleLaneInactive(d.roleLane) {
		return unhealthy(listenerwire.Health{Error: errRoleLaneInactive.Error()})
	}
	held := missing.list()
	for _, c := range d.caches {
		if c.readsAnyOf(held) {
			continue
		}
		if err := c.cache.WatchErr(); err != nil {
			if len(c.buckets) > 0 {
				if gone := readBuckets(ctx, d.client.JS(), c.buckets).missing; len(gone) > 0 {
					held = append(held, gone...)
					continue
				}
			}
			return dependencyHealth(c.name+" KV watcher", err, true)
		}
	}
	for _, c := range d.caches {
		if c.readsAnyOf(held) {
			continue
		}
		if answered, err := healthzPing(ctx, d.client.Connection(), c.cache); err != nil {
			if answered && errors.Is(err, nats.ErrStreamNotFound) && len(c.buckets) > 0 {
				if gone := readBuckets(ctx, d.client.JS(), c.buckets).missing; len(gone) > 0 {
					held = append(held, gone...)
					continue
				}
			}
			return dependencyHealth(c.name+" KV", err, !answered || c.cache.WatchErr() != nil ||
				errors.Is(err, nats.ErrConnectionClosed) || errors.Is(err, bus.ErrRequestLostWithConnection))
		}
	}
	consumerInfo, err := durableInfo(ctx, d.client, d.consumer)
	if err != nil {
		return dependencyHealthWith("durable consumer", err, ctx.Err() != nil || errors.Is(err, nats.ErrConsumerNotFound) ||
			errors.Is(err, bus.ErrRequestLostWithConnection), listenerwire.Health{
			ConsumerNames: "UNKNOWN",
			ConsumerNamesUnknown: fmt.Sprintf("the durable consumer's read failed, so the %s naming mode this process runs is unconfirmed on the server: %v",
				d.client.ConsumerNames(), err),
		})
	}
	if durableUnbound(consumerInfo, d.client) {
		return dependencyHealth("durable consumer", errDurableUnbound, true)
	}
	if len(held) > 0 {
		slices.Sort(held)
		return missingBucketHealth(held)
	}
	if stall, hookErr := d.client.HookStall(); stall >= bus.RepairGrace {
		dependency, stalled, extra := hookStallHealth(stall, hookErr)
		return dependencyHealthWith(dependency, stalled, false, extra)
	}
	response := listenerwire.Health{
		Status:        listenerwire.HealthHealthy,
		ConsumerNames: string(d.client.ConsumerNames()),
		SessionCache:  sessionHealthFields(d.sessions),
		DurableLag:    &listenerwire.DurableLag{NumAckPending: consumerInfo.NumAckPending, NumPending: consumerInfo.NumPending},
	}
	if d.ciStore == nil {
		response.CICache = "not_applicable"
	}
	for _, c := range d.caches {
		if c.readsReportedApart {
			continue
		}
		if err := c.cache.ReadErr(); err != nil {
			carryReport(&response, c.name+" KV read", err)
		}
	}
	if err := d.known.ReadErr(); err != nil {
		carryReport(&response, "known session KV read", err)
	}
	viewErr := d.registry.RoleViewErr()
	repair := d.registry.RoleClaimRepair()
	response.RoleClaimRepair = roleClaimRepairHealthOf(repair)
	if viewErr != nil {
		carryReport(&response, "role claim view", viewErr)
	} else if err := repair.Err(); err != nil {
		carryReport(&response, "role claim repair", err)
	} else if err := sessionSelectionHealth(ctx, d); err != nil {
		carryReport(&response, "session consumer selection bucket "+consumernames.SessionBucket, err)
	}
	return healthAnswer{http.StatusOK, response}
}

func roleClaimRepairHealthOf(report store.RoleClaimRepairReport) *listenerwire.RoleClaimRepair {
	health := &listenerwire.RoleClaimRepair{
		BoundSeconds: store.RoleClaimRepairBound.Seconds(),
		PutBack:      report.PutBack,
		TookOut:      report.TookOut,
	}
	if report.Completed > 0 {
		completedAt := report.CompletedAt.UTC().Format(time.RFC3339Nano)
		age := report.Age.Round(time.Millisecond).Seconds()
		health.CompletedAt, health.AgeSeconds = &completedAt, &age
	}
	return health
}

const healthzBudget = 3 * time.Second

func busAnswers(ctx context.Context, d *listenerDeps) error {
	conn := d.client.Connection()
	_, _, err := bus.Bounded(ctx, nil, func() (struct{}, error) { return struct{}{}, conn.FlushWithContext(ctx) })
	return err
}

func healthzPing(ctx context.Context, conn *nats.Conn, cache kvCache) (answered bool, err error) {
	_, answered, err = bus.Bounded(ctx, conn, func() (struct{}, error) { return struct{}{}, cache.Ping() })
	return answered, err
}

func dependencyHealth(dependency string, err error, terminal bool) healthAnswer {
	return dependencyHealthWith(dependency, err, terminal, listenerwire.Health{})
}

func dependencyHealthWith(dependency string, err error, terminal bool, extra listenerwire.Health) healthAnswer {
	statusCode := http.StatusOK
	status := listenerwire.HealthDegraded
	if terminal {
		statusCode = http.StatusServiceUnavailable
		status = listenerwire.HealthUnhealthy
	}
	extra.Status, extra.Error = status, dependencyUnavailable(dependency, err)
	return healthAnswer{statusCode, extra}
}

func carryReport(response *listenerwire.Health, dependency string, err error) {
	reported := dependencyUnavailable(dependency, err)
	if response.Error != "" {
		reported = response.Error + "; " + reported
	}
	response.Status = listenerwire.HealthDegraded
	response.Error = reported
}

func writeHealth(w http.ResponseWriter, answer healthAnswer, issuers func(*listenerwire.Health)) {
	if issuers != nil {
		issuers(&answer.body)
	}
	w.WriteHeader(answer.code)
	_ = json.NewEncoder(w).Encode(answer.body)
}

func dependencyUnavailable(dependency string, err error) string {
	return dependency + " unavailable: " + err.Error()
}

type webhookRoute struct {
	path    string
	handler func(webhook.Publisher, webhook.CILane, *cistore.Store, webhook.MergeStateObserver, func(context.Context, string) (bool, error), ...webhook.GitHubOption) http.Handler
}

const webhookBodyRefusedMetric = "envoy_webhook_body_refused_total"

func webhookRoutes(cfg *webhook.WebhookConfig, refused, ciLane *metrics.Counter, copySizes *metrics.Histogram, opts ...webhook.HandlerOption) []webhookRoute {
	bodies := bodybudget.NewBodyBudget(cfg.BodyBudget, refused)
	var routes []webhookRoute
	if github := cfg.GitHub; github != nil {
		routes = append(routes, webhookRoute{"/webhook/github", func(publisher webhook.Publisher, lane webhook.CILane, ciStore *cistore.Store, mergeState webhook.MergeStateObserver, followers func(context.Context, string) (bool, error), copyOpts ...webhook.GitHubOption) http.Handler {
			return webhook.GitHubHandler(github.Secret, github.MentionTrigger, github.VerdictAppID, publisher, ciStore, bodies,
				append([]webhook.GitHubOption{
					webhook.WithCILane(lane, ciLane), webhook.WithStatusApp(github.MergeWindowAppID),
					webhook.WithMergeState(mergeState), webhook.WithCISessionFollowers(followers),
					webhook.WithBodies(github.Bodies), webhook.WithCICopySizeHistogram(copySizes),
				}, copyOpts...)...)
		}})
	}
	if slack := cfg.Slack; slack != nil {
		routes = append(routes, webhookRoute{"/webhook/slack", func(publisher webhook.Publisher, _ webhook.CILane, _ *cistore.Store, _ webhook.MergeStateObserver, _ func(context.Context, string) (bool, error), _ ...webhook.GitHubOption) http.Handler {
			return webhook.SlackHandler(slack.Secret, publisher, bodies, opts...)
		}})
	}
	return routes
}

func ciCopiesLine(github *webhook.GitHubWebhook) (string, []slog.Attr) {
	if !github.CICopies {
		return webhook.CICopiesEnvVar + " unset: no CI delivery is published whole on GitHub's lane", nil
	}
	line := webhook.CICopiesEnvVar + "=on: each CI delivery is also published whole on GitHub's lane, notifications.github.<owner>.<repo>.ci.<event>.<action>"
	if app := github.MergeWindowAppID; app != "" {
		return line + "; a status only when the merge window's App, status_app_id, delivered it", []slog.Attr{slog.String("status_app_id", app)}
	}
	return line + "; no status, since " + webhook.MergeWindowAppEnvVar + " is unset", nil
}

func newHTTPServer(handler http.Handler, readTimeout time.Duration) *http.Server {
	return &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: storeRequestWaitOr(10 * time.Second),
		ReadTimeout:       readTimeout,
		WriteTimeout:      max(storeRequestWaitOr(10*time.Second), sendRequestBound(10*time.Second)),
		IdleTimeout:       listenerIdleTimeout,
	}
}

const listenerIdleTimeout = 650 * time.Second

func openWebhooks(gate *startingGate, hooks []webhookRoute, publisher webhook.Publisher, lane webhook.CILane, ciStore *cistore.Store, mergeState webhook.MergeStateObserver, followers func(context.Context, string) (bool, error), copyOpts ...webhook.GitHubOption) {
	routes := http.NewServeMux()
	for _, hook := range hooks {
		routes.Handle(hook.path, hook.handler(publisher, lane, ciStore, mergeState, followers, copyOpts...))
	}
	gate.open(routes)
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
		bus.WithCopiedBucketNoGrantBackoff(listenerCopiedBucketNoGrantBackoff),
		bus.WithSilentCutDetection(),
		bus.WithConsumerNames(cfg.ConsumerNames),
	}
}

var (
	promptReconnectBuild       string
	silentCutPingIntervalBuild string
)

func listenerDialOptions() []bus.ConnectOption {
	var options []bus.ConnectOption
	switch promptReconnectBuild {
	case "":
	case "1":
		options = append(options, bus.WithPromptReconnect())
	default:
		panic("main.promptReconnectBuild is " + strconv.Quote(promptReconnectBuild) + ", want 1")
	}
	if listenerSilentCutPingInterval > 0 {
		options = append(options, bus.WithSilentCutPingInterval(listenerSilentCutPingInterval))
	}
	return append(options, listenerRequestWaitOptions()...)
}

func reportsPublishBusCalls() bool { return promptReconnectBuild == "1" }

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
	if len(os.Args) > 1 && os.Args[1] == raiseHolderEpochsCommand {
		os.Exit(runRaiseHolderEpochs(os.Args[2:], os.Stdout, os.Stderr))
	}
	instance, err := listenerInstance()
	if err != nil {
		log.Fatal(err)
	}

	dialOptions := listenerDialOptions()

	cfg, err := config.Load(9020)
	if err != nil {
		log.Fatal(err)
	}
	if err := validateEdgeMode(cfg.EdgeProjects, os.Environ()); err != nil {
		log.Fatal(err)
	}
	logger := logging.New(cfg.MachineID, logging.WithInstance(instance))
	process := metrics.NewProcessIdentity()
	warnIgnoredEnv(logger, "ENVOY_HOST_BRIDGE", "the listener no longer pushes a message to a session's serve port, so it opens no connection this would address")
	warnIgnoredEnv(logger, "ENVOY_SUBSCRIBE_ALL_TOPICS", "the listener no longer holds a live topics subscription, so there is no such subscription to turn on")
	streamsOperatorMade := slog.Any("streams_operator_made", nil)
	if value, set := os.LookupEnv("ENVOY_STREAMS_OPERATOR_MADE"); set {
		streamsOperatorMade = slog.String("streams_operator_made", value)
	}
	logger.Info("session consumer naming mode", slog.String("consumer_names", string(cfg.ConsumerNames)), streamsOperatorMade)
	if err := startObservation(os.LookupEnv, logger); err != nil {
		log.Fatal(err)
	}
	keepRoleWithoutSourceSession := os.Getenv("ENVOY_KEEP_ROLE_WITHOUT_SOURCE_SESSION") == "1"
	logger.Info("listener role publish compatibility", slog.Bool("keep_role_without_source_session", keepRoleWithoutSourceSession))
	legionKeys, err := legionKeyPolicyFrom(os.Getenv)
	if err != nil {
		log.Fatal(err)
	}
	logger.Info("listener legion key policy", slog.String("legion_key_policy", string(legionKeys)))
	apiToken := os.Getenv("ENVOY_API_TOKEN")
	oidcIssuer, oidcAudience, err := resolveListenerOIDCConfig(os.Getenv)
	if err != nil {
		log.Fatal(err)
	}
	oidcAccounts, err := resolveListenerOIDCAccounts(os.Getenv, oidcIssuer)
	if err != nil {
		log.Fatal(err)
	}
	googleAudience, googleAccounts, err := resolveListenerGoogleConfig(os.Getenv)
	if err != nil {
		log.Fatal(err)
	}
	dispatchPrincipal, err := resolveListenerDispatchPrincipal(os.Getenv, oidcIssuer, oidcAccounts, googleAccounts)
	if err != nil {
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
		log.Fatal(err)
	}
	brokerTokenAuth := newBrokerTokens(brokerConfig)
	if brokerTokenAuth != nil {
		brokerTokenAuth.logger = logger.Slog()
	}
	trustedProxies, err := parseTrustedProxyRanges(os.Getenv(trustedProxyRangesEnvVar))
	if err != nil {
		log.Fatal(err)
	}
	allowUnauthenticated := os.Getenv("ENVOY_API_ALLOW_UNAUTHENTICATED")
	apiAuthConfig := listenerAPIAuth{
		token:          apiToken,
		verifier:       apiVerifier,
		accounts:       oidcAccounts,
		google:         googleCallers,
		brokers:        brokerTokenAuth,
		edgeProjects:   cfg.EdgeProjects,
		trustedProxies: trustedProxies,
		allowedHosts:   cfg.AllowedHosts,
		logger:         logger,
	}
	apiAuthConfig.brokerRequired = listenerRequiresBrokerToken(cfg, apiAuthConfig, allowUnauthenticated)
	if err := validateListenerAPIAuth(cfg, apiAuthConfig, allowUnauthenticated); err != nil {
		log.Fatal(err)
	}
	logger.Info("listener API auth: " + describeListenerAPIAuth(apiAuthConfig, oidcIssuer))
	logger.Info("listener API hosts: " + describeListenerAPIHosts(apiAuthConfig))
	logger.Info("listener API forwarding proxies: " + describeForwardingProxies(apiAuthConfig))
	logger.Info("listener role marks: " + describeListenerDispatchPrincipal(dispatchPrincipal))
	senderMessageLimit, err := parseSenderLimit(os.Getenv)
	if err != nil {
		log.Fatal(err)
	}
	logger.Info(describeSenderLimit(senderMessageLimit))

	webhookCfg, err := webhook.LoadWebhookConfig()
	if err != nil {
		log.Fatal(err)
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
		log.Fatal(err)
	}
	var proxyListener net.Listener
	if port, set := os.LookupEnv("ENVOY_PROXY_PORT"); set {
		proxyListener, err = listenProxyHTTP(ln.(*net.TCPListener), port, logger)
		if err != nil {
			log.Fatal(err)
		}
	}
	profileServer, err := startProfileServer(cfg.ProfileAddress, logger)
	if err != nil {
		log.Fatal(err)
	}

	var deps, v1Deps atomic.Pointer[listenerDeps]

	met := metrics.New()
	censusConfig, err := absenceCensusSetting(os.Getenv(absenceCensusEnv))
	if err != nil {
		log.Fatal(err)
	}
	absence := census.New(met, logger.Slog(), censusConfig, absenceCensusTestOptions()...)
	logger.Info("listener absence census", slog.Bool("enabled", censusConfig.Enabled), slog.Any("machines", censusConfig.Machines))
	var edge *edgeGrant
	if len(cfg.EdgeProjects) > 0 {
		grant, err := newEdgeGrant(cfg.MachineID, cfg.EdgeProjects, met)
		if err != nil {
			logger.Error("edge listener grant refused", slog.String("error", err.Error()))
			os.Exit(1)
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
	legacySubjects := met.NewCounter(legacySubjectsMetric, "Names a caller gave in their old form, without the project the rename put into them, by kind: an interest a registration named, a role a claim named, a role a publish, the role lane or a holder lookup named (role_read)")
	checkCounters := newProductionCheckCounters(met)
	startSample := []metrics.GaugeSample{{Labels: [][2]string{{"machine", cfg.MachineID}}, Value: processStart.Unix()}}
	met.NewGaugeSetFunc(startTimeMetric, "When this listener process started, in Unix seconds, under its machine: every counter on this page counts from that moment", func() []metrics.GaugeSample { return startSample })
	fanoutUnresponsiveSkips := met.NewCounter("envoy_fanout_unresponsive_skipped_total", "Topic deliveries to a session past the live window that were not made: a push not sent, or an ad-hoc topic send's receipt not waited for; the message is stored for the session either way")
	wakesWithoutProject := newWakesWithoutProjectCounter(met)
	roleKeptExpired := met.NewCounter("envoy_role_kept_expired_total", "Kept role copies a walk dropped at the end of their keep window, whether or not a session held the role, by who kept them (kept_by: listener, Dispatch's delivery of a post through the publish route and a Legion daemon's copy kept for its keep time among them, dispatch_outbox, or dispatch_keep_for for a copy Dispatch asked a keep time for) and whether the keep window had ended more than an hour before the drop with no walk's claim on the copy (stale)")
	roleKeptExpiredUnaccounted := met.NewCounter("envoy_role_kept_expired_unaccounted_total", "Kept role copies with no sender session and no notice to Dispatch, each logged at ERROR when the walk drops it at the end of its hour, for a refused delivery mode, at a terminal key conflict, or because its forward does not fit with the Envoy-Origin-Subject header it may not lose")
	roleDeadLetters := met.NewCounter("envoy_role_dead_letters_total", "Dead letters sent to the sender session of a kept role copy a walk dropped, by result: stored, or refused for good and not sent again")
	roleReceipts := met.NewCounter("envoy_role_receipts_total", "Receipts sent to the sender session of a role message, a Legion daemon's under its own session, once the holder's session answered the frame done to its relay, by result: stored, refused for good and not sent again, or not_stored at the frame's twentieth delivery")
	roleKeptExpiryNotices := met.NewCounter("envoy_role_kept_expiry_notices_total", "Expiry notices sent to Dispatch for a kept role copy Dispatch answers for (an outbox copy, a copy of its delivery of a post, or a copy kept for a time Dispatch asked; never a Legion daemon's copy) that a walk dropped at the end of its keep window, for a refused delivery mode, at a terminal key conflict, or because its forward does not fit with the Envoy-Origin-Subject header it may not lose; by result: stored, or refused for good and not sent again")
	roleKeptUndecodable := met.NewCounter("envoy_role_kept_undecodable_total", "Kept role copies a walk ended because no read can decode them")
	handoversPending := newHandoversPending(met)
	roleKeptSweepWalked := met.NewCounter("envoy_role_kept_sweep_walked_total", "Kept role copies the kept-role sweep's passes read, one stream read each: from where the last completed pass read through to the last kept message, or, on a first pass with no recorded state, from each lane's cursor, or from the read floor when the cursor lies below it")
	roleKeptSweepPasses := met.NewCounter("envoy_role_kept_sweep_passes_total", "Completed passes of the kept-role sweep: one for each pass whose reads ended and whose context did not end, the passes that record the sweep's state and set envoy_role_kept_sweep_hold_age_seconds. A pass whose reads failed or whose context ended counts none, though the copies it read count on envoy_role_kept_sweep_walked_total, so a completed pass can be told from one that only read copies")
	roleKeptSweepRecordFailures := met.NewCounter("envoy_role_kept_sweep_record_failures_total", "Completed passes of the kept-role sweep whose state the listener could not record on notifications.envoy.kept.sweep: a publish that failed, or a state too large for the server's max_payload even with every lane's copies kept as one range and its unseen lanes left out to be listed again. A listener that starts after such a pass starts from an older record, or seeds from each lane's cursor")
	roleKeptSweepStretchReads := met.NewCounter("envoy_role_kept_sweep_stretch_reads_total", "Stored-message reads the kept-role sweep's passes made on the lanes' open stretches: a lane's last copy and cursor for a lane a pass with no record listed, and reads by subject of the copies no pass named yet, none from below the read floor (the stream's newest four hours, and its newest 300 MB by its mean message size). Each pass makes at most a bounded number, one at a time and spaced, ends them at its first read over one second, and leaves the rest for the next pass")
	roleKeptSweepFloorGaveUp := met.NewCounter("envoy_role_kept_sweep_floor_gave_up_total", "Stretches of a role's kept lane a drain gave up unread, each named in one notice on envoy.kept.notices.given-up.<role> of the kept-notices stream, stored before the drain moved the lane's cursor past it: a stretch a read by subject would start below the read floor in, one below the stream's first sequence or the sweep's coverage, or a copy the sweep named that the stream no longer holds (the notice's reason). A stretch may hold copies or none; one the sweep's coverage or a read shows holds no copy of the lane gets no notice and is not counted")
	roleKeptGivenUpCapped := newRoleKeptGivenUpCapped(met)
	laneRefused := newLaneRefusedCounter(met)
	originCopiesTooLarge, originsDropped := newOriginCopiesTooLargeCounter(met), newOriginsDroppedCounter(met)
	takeoverFloorGaveUp := met.NewCounter("envoy_listener_takeover_floor_gave_up_total", "Stretches of a replaced session's messages a takeover or handover pass gave up unread because a read by subject there would start below the read floor (the stream's newest four hours, and its newest 300 MB by its mean message size), each named in the takeover record by the same write that moved its next start past it. A stretch may hold role messages or none")
	roleKeptSweepHoldAge := met.NewGauge("envoy_role_kept_sweep_hold_age_seconds", "Age in seconds, by the listener's clock, of the oldest kept role copy the kept-role sweep holds because a role's lane holds it unfinished (copies past its cursor, or a head read that did not answer); 0 when the sweep holds no copy. Set by each completed pass")
	deliveryDuration := met.NewHistogram("envoy_delivery_duration_seconds", "Duration of message delivery attempts", metrics.DefaultBuckets)
	var ciLegacyHeld *metrics.Gauge
	if webhookCfg.GitHub != nil {
		ciLegacyHeld = met.NewGauge("envoy_ci_legacy_records_held", "CI records a head-gated listener left unsettled that the summary loop's last pass held back")
	}
	registerListGauges(met, &v1Deps)
	brokerTokenAuth.registerGauges(met)
	missing := &missingBuckets{}
	met.NewGaugeFunc("envoy_kv_buckets_missing", "Copied KV buckets the listener last found missing; no listener creates one", func() int64 { return int64(missing.count()) })

	mux := http.NewServeMux()

	mux.Handle("/metrics", met.Handler())

	var startingClient atomic.Pointer[bus.Client]
	start := newNATSStart(listenerCredentialWait)
	unreadableSubjects := bus.RegisterUnreadableSubjects(met)
	dialOptions = append(slices.Clip(dialOptions), bus.WithUnreadableSubjects(unreadableSubjects, "listener"))
	start.extra = dialOptions
	registerProbeRoutes(mux, &deps, missing, &startingClient, start, func(health *listenerwire.Health) { issuerHealthFields(apiAuthConfig, health) })

	webhookGate, v1Gate := newStartingGate("webhook", logger), newStartingGate("v1", logger)
	hooks := webhookRoutes(webhookCfg,
		met.NewCounter(webhookBodyRefusedMetric, "Webhook deliveries answered 503 because their body found no room in the listener's webhook body budget within the route's room wait, by route path"),
		met.NewCounter(webhookCILaneMetric, "GitHub workflow_job and workflow_run deliveries the webhook route took with ENVOY_CI_LANE on, by event, action and result: stored, duplicate or marker (stored on ENVOY_CI_EVENTS, answered 2xx), refused (a delivery id that is no GUID, answered 422), in_process (an earlier publish of the delivery stores it, answered 503) or failed (the stream confirmed no copy, answered 503; after a lost acknowledgement it may hold one)"),
		met.NewHistogram("envoy_github_ci_copy_stored_bytes", "File-store size in bytes of newly acknowledged CI copies and oversize markers, by family and kind.", []float64{512, 1024, 2048, 4096, 8192, 16384, 32768, 65536, 131072, 262144, 524288, 1048576}))
	for _, hook := range hooks {
		mux.Handle(hook.path, webhookGate)
	}
	apiAuthConfig.requests = newListenerRequests(met)
	apiAuthConfig.proxyRefusals = newProxyRefusals(met)
	apiAuthConfig.directRefusals = newDirectRefusals(met)
	registerIssuerGauge(met, apiAuthConfig)
	apiAuthConfig.route = v1Gate.route
	v1Gate.refusals, apiAuthConfig.refusals = registrationRefusals, registrationRefusals
	v1Handler := v1API(apiAuthConfig, v1Gate)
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

	client, _ := openListenerBus(cfg, edge, instance, start, log.Default(), os.LookupEnv, os.Exit)
	startingClient.Store(client)
	starting := context.Background()
	if err := brokerTokenAuth.open(starting, client.Conn, cfg.NATSReplicas, withSpentProofRequestWait(storeRequestWait()), withProofsGivenBack(len(trustedProxies) > 0)); err != nil {
		log.Fatalf("open the spent-proof bucket: %v", err)
	}
	consumer := bus.ListenerDurable(cfg.MachineID)
	if _, err := listenerDurable(starting, client, consumer, nil); durableRefused(err) {
		logger.Error(durableRefusedLine, slog.String("error", err.Error()))
		client.Conn.Close()
		os.Exit(1)
	} else if err != nil {
		logger.Warn("durable consumer check failed; the subscribe retries it", slog.String("consumer", consumer), slog.String("error", err.Error()))
	}
	copied := listenerCopiedBuckets(webhookCfg.GitHub != nil)
	awaitBuckets := func() error {
		return awaitCopiedBuckets(starting, logger, client.JS(), copied, missing)
	}
	if err := awaitBuckets(); err != nil {
		log.Fatalf("await the copied KV buckets: %v", err)
	}
	relayLog := newRelayLog(cfg.RelayLog, logger, process)
	bindings := &bindEvidenceHolder{log: relayLog}
	if at, err := client.StreamInfoTime(bus.Stream); err != nil {
		log.Fatalf("read the server's time at the listener's start: %v", err)
	} else {
		bindings.started(at)
	}
	var ciStore *cistore.Store
	var ciLane webhook.CILane
	var renames ghrename.Renames
	if webhookCfg.GitHub == nil {
		configured, err := ghrename.Parse(os.Getenv("ENVOY_GITHUB_REPOSITORY_RENAMES"))
		if err != nil {
			log.Fatalf("ENVOY_GITHUB_REPOSITORY_RENAMES: %v", err)
		}
		renames = configured
	}
	if webhookCfg.GitHub != nil {
		renames = webhookCfg.GitHub.RepositoryRenames
		verify, verifyErr := ciVerifySetting(os.Getenv(ciVerifyEnv))
		if verifyErr != nil {
			log.Fatal(verifyErr)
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
		ciStore, err = openExisting(awaitBuckets, func() (*cistore.Store, error) {
			return cistore.Open(starting, client.Conn, logger, cistore.WithReplicas(cfg.NATSReplicas), cistore.WithTTL(bus.CIStateBucketMaxAge),
				cistore.WithVerify(verify), cistore.WithMergeWindowApp(mergeWindowApp), cistore.WithMergeBotApp(mergeBotApp),
				cistore.WithVerdictApp(webhookCfg.GitHub.VerdictAppID))
		})
		if err != nil {
			log.Fatalf("open the CI store: %v", err)
		}
		if webhookCfg.GitHub.CILane {
			if err := ensureCIEventsStream(starting, client.APIRequester(), client.StartHangGuard(), logger); err != nil {
				logger.Error(webhook.CILaneEnvVar+"=on: the CI events stream cannot be read or made: "+err.Error(), slog.String("error", err.Error()))
				client.Conn.Close()
				os.Exit(1)
			}
			ciLane = client
			logger.Info(webhook.CILaneEnvVar+"=on: each workflow_job and workflow_run delivery is stored on "+topology.CIEventsStream, slog.String("stream", topology.CIEventsStream))
		} else {
			logger.Info(webhook.CILaneEnvVar + " unset: workflow_job is stored nowhere, and workflow_run only on the GitHub lane")
		}
		line, attributes := ciCopiesLine(webhookCfg.GitHub)
		logger.Info(line, attributes...)
		if webhookCfg.GitHub.Bodies {
			logger.Info(webhook.BodiesEnvVar + "=on: pull request, review and push envelopes carry a GitHub body projection (github_body), or a marker (github_body_omitted) if it does not fit")
		} else {
			logger.Info(webhook.BodiesEnvVar + " unset: GitHub body projections are disabled")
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
			Log:         logger.Slog(),
		}
		mergeStateReady = &mergeStateReadiness{}
		mergeStateObserver = mergeStateReady
	}
	copiesEnabled := webhookCfg.GitHub != nil && webhookCfg.GitHub.CICopies
	if !copiesEnabled {
		openWebhooks(webhookGate, hooks, publisher, ciLane, ciStore, mergeStateObserver, nil)
		logger.Info("envoy-listener webhooks open (NATS connected)")
	}

	registry, err := openExisting(awaitBuckets, func() (*store.Registry, error) {
		return store.Open(starting, client.Conn, store.WithReplicas(cfg.NATSReplicas), store.WithLogger(logger.Slog()), store.WithLegacySubjectCounter(legacySubjects), store.WithRequestWait(storeRequestWait()),
			store.WithReaperCounters(checkCounters.reaper()), store.WithInterestStaleBound(listenerListStaleBound), store.WithInterestScanIdleTimeout(listenerInterestScanIdle))
	})
	if err != nil {
		log.Fatal(err)
	}
	mergeStateSubs.set(registry)

	cacheReadyCtx, cacheReadyCancel := context.WithTimeout(context.Background(), 30*time.Second)
	if err := registry.WaitForCacheReady(cacheReadyCtx); err != nil {
		logger.Warn("interest or role claim cache warm-up did not complete; serving with possibly empty cache",
			slog.String("error", err.Error()))
	}
	cacheReadyCancel()
	if copiesEnabled {
		epoch := &ciCopyEpoch{logger: logger}
		if err := epoch.bind(starting, client.Conn); err != nil {
			log.Fatalf("open the CI copy stream identity: %v", err)
		}
		client.AddReconnectHook(epoch.bind)
		openWebhooks(webhookGate, hooks, publisher, ciLane, ciStore, mergeStateObserver, func(ctx context.Context, subject string) (bool, error) {
			return registry.CaughtUpInterest(ctx, subject, renames.FormerTopic(subject))
		}, webhook.WithCICopies(true, epoch.Load, epoch.Refresh))
		logger.Info("envoy-listener webhooks open (NATS connected)")
	}

	sessionLiveWindow, sessionGoneHorizon, err := envconf.SessionWindows(logger.Slog(), os.LookupEnv)
	if err != nil {
		log.Fatal(err)
	}
	sessionReapInterval, err := envconf.PositiveDuration(logger.Slog(), os.LookupEnv, "ENVOY_SESSION_REAP_INTERVAL", defaultSessionReapInterval)
	if err != nil {
		log.Fatal(err)
	}
	roleClaimReapInterval, err := envconf.PositiveDuration(logger.Slog(), os.LookupEnv, "ENVOY_ROLE_CLAIM_REAP_INTERVAL", defaultRoleClaimReapInterval)
	if err != nil {
		log.Fatal(err)
	}
	sessionConsumerSweepInterval, err := envconf.PositiveDuration(logger.Slog(), os.LookupEnv, "ENVOY_SESSION_CONSUMER_SWEEP_INTERVAL", defaultSessionConsumerSweepInterval)
	if err != nil {
		log.Fatal(err)
	}
	sessions, err := openExisting(awaitBuckets, func() (*session.SessionRegistry, error) {
		return session.OpenSessionRegistry(
			starting,
			client.Conn,
			session.WithSessionReplicas(cfg.NATSReplicas),
			session.WithSessionLogger(logger.Slog()),
			session.WithSessionMaxAge(cfg.SessionMaxAge),
			session.WithSessionLiveWindow(sessionLiveWindow),
			session.WithSessionGoneHorizon(sessionGoneHorizon),
			session.WithSessionRequestWait(storeRequestWait()),
			session.WithSessionScanIdleTimeout(listenerSessionScanIdle),
			session.WithSessionRereadDelay(listenerSessionRereadDelay),
			session.WithSessionStaleBound(listenerListStaleBound),
		)
	})
	if err != nil {
		log.Fatal(err)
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

	sessionCacheReadyCtx, sessionCacheReadyCancel := context.WithTimeout(context.Background(), 30*time.Second)
	if err := sessions.WaitForCacheReady(sessionCacheReadyCtx); err != nil {
		logger.Warn("session cache warm-up timed out; serving with possibly empty cache",
			slog.String("error", err.Error()))
	}
	sessionCacheReadyCancel()

	legionAgents := openLegionAgentRegistry(client.Conn, logger, legionagents.WithReplicas(cfg.NATSReplicas), legionagents.WithLogger(logger.Slog()),
		legionagents.WithOpenWait(storeRequestWait()), legionagents.WithReadWait(storeRequestWait()))

	known, knownErr := session.OpenKnownSessions(
		starting,
		client.Conn,
		session.WithKnownSessionReplicas(cfg.NATSReplicas),
		session.WithKnownSessionLogger(logger.Slog()),
		session.WithKnownSessionOpenWait(storeRequestWait()),
		session.WithKnownSessionServeWait(storeRequestWait()),
		session.WithKnownSessionTouches(knownTouchSessions(sessions, cfg.MachineID)),
		session.WithKnownSessionCounters(checkCounters.knownSessions()),
		session.WithKnownSessionCensusView(censusConfig.Enabled),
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
		logger.Warn("known-session cache warm-up did not complete; until it does a send to a session with no live entry answers 404 and a publish carries no recipient counts",
			slog.String("bucket", bus.KnownSessionBucket), slog.String("error", err.Error()))
	}
	knownCacheReadyCancel()

	caches := listenerCaches(registry, sessions, ciStore, missing)
	hookListenerKVWatchers(client, caches)
	client.AddReconnectHook(legionAgents.reconnect)
	client.AddDrainHook(legionAgents.close)
	client.AddDisconnectHook(known.Disconnected)
	client.AddReconnectHook(knownSessionMoveHook(known, logger))
	client.AddDrainHook(known.EndWatch)
	censusCtx, stopCensus := context.WithCancel(context.Background())
	go absence.Run(censusCtx, sessions, known)
	client.AddDrainHook(func(context.Context) { stopCensus() })

	dedupeCache := dedupe.New[bus.MsgKey](10 * time.Minute)

	attemptCache := dedupe.New[bus.MsgKey](attemptCacheTTL)

	unplaceableRetryWindow := envconf.Duration(logger.Slog(), os.LookupEnv, "ENVOY_UNPLACEABLE_RETRY_WINDOW", defaultUnplaceableRetryWindow)

	wakesCtx, stopWakeReports := context.WithCancel(context.Background())
	wakeStorage := wakeStore{sharedOnly: cfg.HostListener}
	var wakes *wakeReporter
	if edge == nil {
		wakes = newWakeReporter(wakesCtx, client)
		wakes.store = wakeStorage
	}

	var handoff *legionHandoff
	if edge == nil {
		handoff = &legionHandoff{client: client, registry: registry, sessions: sessions, agents: legionAgents, logger: logger}
	}
	deliveryConfig := listenerDeliveryHandlerConfig{
		client:                      client,
		edge:                        edge,
		repositoryRenames:           renames,
		forwardRole:                 startRoleForward(client, clock.Real()),
		registry:                    registry,
		sessions:                    sessions,
		known:                       known,
		machineID:                   cfg.MachineID,
		dedupeCache:                 dedupeCache,
		attemptCache:                attemptCache,
		logger:                      logger,
		messagesReceived:            messagesReceived,
		messagesDelivered:           messagesDelivered,
		messagesNAKed:               messagesNAKed,
		deliveryDuration:            deliveryDuration,
		roleKeptExpired:             roleKeptExpired,
		outcomes:                    deliverySeries.outcomes,
		roleDeadLetters:             roleDeadLetters,
		roleReceipts:                roleReceipts,
		roleKeptExpiryNotices:       roleKeptExpiryNotices,
		roleKeptUndecodable:         roleKeptUndecodable,
		handoversPending:            handoversPending,
		roleKeptSweepWalked:         roleKeptSweepWalked,
		roleKeptSweepPasses:         roleKeptSweepPasses,
		roleKeptSweepRecordFailures: roleKeptSweepRecordFailures,
		roleKeptSweepStretchReads:   roleKeptSweepStretchReads,
		roleKeptSweepFloorGaveUp:    roleKeptSweepFloorGaveUp,
		takeoverFloorGaveUp:         takeoverFloorGaveUp,
		roleKeptGivenUpCapped:       roleKeptGivenUpCapped,
		roleKeptNoticesUnavailable:  newRoleKeptNoticesUnavailable(met),
		keptGivenUp:                 newKeptGivenUpBudget(time.Now()),
		keptReads:                   newKeptReadPacer(roleKeepReadSpacing),
		roleKeptSweepHoldAge:        roleKeptSweepHoldAge,
		keptIndex:                   newKeptLaneIndex(),
		publishDeadLetter:           client.PublishStoredAs,
		publishExpiryNotice:         client.PublishKeptCopyExpiry,
		keepPublish:                 client.PublishStoredAckKeptFor,
		laneRefused:                 laneRefused,
		originCopiesTooLarge:        originCopiesTooLarge,
		originsDropped:              originsDropped,

		roleKeptExpiredUnaccounted: roleKeptExpiredUnaccounted,

		fanoutUnresponsiveSkips: fanoutUnresponsiveSkips,
		wakesWithoutProject:     wakesWithoutProject,
		wakeStore:               wakeStorage,

		unplaceableRetryWindow: unplaceableRetryWindow,
		consumerHold:           consumerCopyHold,
		deferredUnplaceable:    newUnplaceableDeferrals(max(unplaceableRetryWindow, consumerCopyHold)),
		roleKeepDrains:         newRoleKeepGuards(),
		followedWakes:          &followedWakeMemo{},
		handoff:                handoff,
		handoffGiveUpWindow:    legionHandoffWindow(),
		now:                    time.Now,
		consumerGrant:          &consumerGrantAnswer{},
	}
	deliveryConfig = wireRoleForwarder(deliveryConfig)
	roleForwards := deliveryConfig.roleForwards

	lane, err := startRoleLane(cfg, edge, coreNATSDeliveryHandler(deliveryConfig), roleForwards, met, logger, start)
	if err != nil {
		start.stepFailed(logger, "core role subscription failed", err, os.LookupEnv)
		client.Conn.Close()
		os.Exit(1)
	}
	met.NewGaugeFunc("envoy_role_forwards_outstanding", "Role forwards queued behind their holder or waiting for their outcome", func() int64 {
		return int64(roleForwards.outstanding())
	})

	inactiveThreshold := inactiveThresholdFor(sessions, sessionReapInterval, sessionConsumerSweepInterval)
	delivery, _ := openSessionDelivery(cfg, inactiveThreshold, client, logger, edge, start, os.LookupEnv, os.Exit)
	observeSessionConsumers(delivery.consumers)
	delivery.consumers.SetBelowFloorCounter(met.NewCounter("envoy_session_consumer_messages_below_floor_total",
		"Messages on a session's own agent subject that its new consumer, created with no resume record, leaves below the read floor (the stream's newest four hours, and its newest 300 MB by its mean message size) and so does not deliver, counted when none of the subject's messages lies at or above the floor; when some do, the ones below are not counted"))
	delivery.checkCounters = checkCounters
	rewrites := newSessionRewrites(sessions, clock.Real(), checkCounters.SessionConsumerRepairRewrites, logger)
	delivery.rewrites = rewrites
	delivery.registrationCallBudget = storeRequestWait()
	serveInterestRowHeld(met, delivery)
	delivery.consumerCounts = deliverySeries.consumers
	delivery.outcomes = deliverySeries.outcomes
	deliveryConfig.consumerGrant.set(delivery.holdsConsumerGrant)
	deliveryConfig.consumerGrant.setRefused(delivery.grantRefused)
	converted := func(err error) {
		logger.Error("session consumer naming stops the listener: "+err.Error(), slog.String("error", err.Error()))
		os.Exit(1)
	}
	if err := startConsumerNaming(cfg.HostListener, delivery.consumers, client, met, logger, converted); err != nil {
		logger.Error("session consumer naming refuses the start: "+err.Error(), slog.String("error", err.Error()))
		delivery.close()
		client.Conn.Close()
		os.Exit(1)
	}
	durableCtx, durableCancel := context.WithTimeout(context.Background(), bus.RequestTimeout)
	asked, unread := ensureClickHouseDurable(durableCtx, logger.Slog(), edge, cfg.HostListener, delivery.holdsConsumerGrant, client)
	durableCancel()
	if asked || unread {
		client.HoldRetention()
	}
	relays, err := startSessionRelays(delivery, deliveryConfig, bindings)
	if err != nil {
		logger.Error("session relay reply subscription failed: no relayed frame could be answered", slog.String("error", err.Error()))
		delivery.close()
		client.Conn.Close()
		os.Exit(1)
	}
	relays.setLog(relayLog)
	var sockets *relaySockets
	if edge != nil {
		options := append(edge.connectOptions(), bus.WithName("envoy-relay-sockets"), bus.WithSilentCutDetection())
		socketsClient, err := bus.Connect(cfg.NATSURLs, append(options, dialOptions...)...)
		if err != nil {
			logger.Error("relay socket connection failed: an edge listener serves its sessions' sockets on it", slog.String("error", err.Error()))
			relays.stop(context.Background())
			delivery.close()
			client.Conn.Close()
			os.Exit(1)
		}
		sockets = newRelaySockets(socketsClient, brokerTokenAuth, logger)
	}
	var repositories *edgeRepositories
	if len(cfg.EdgeProjects) > 0 {
		repositories = newEdgeRepositories(brokerConfig.BrokerURL, brokerConfig.account(), cfg.EdgeProjects, newEdgeWithheldCounter(met), logger)
		repositories.renames = renames
		relays.repositories = repositories
		sockets.repositories, sockets.laneRefused = repositories, laneRefused
		repositories.refresh(context.Background())
	}
	var private *privateProjects
	var stopPrivate func()
	var privateDone chan struct{}
	if len(cfg.EdgeProjects) == 0 {
		private = newPrivateProjects(client.Connection, logger)
		private.static = bus.ConnectsAsStaticUser(os.LookupEnv)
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
			"1 while the listener holds no list of private projects it may act on - none read yet from a bucket that exists, a bucket Dispatch's writer has not finished, a refused read, a bucket missing after it existed, or its last list older than 30 s - so it answers 503 private_projects_unknown to a broker token's act for a project the token does not name and holds frames that need the list; 0 while it holds one",
			private.unknown)
		met.NewGaugeFunc("envoy_private_projects_absent",
			"1 while the private projects' bucket does not exist and this listener has never seen it exist, so it reads no project as private, as before the private projects; 0 otherwise",
			private.absent)
	}
	parts := listenerParts{
		server:      server,
		profile:     profileServer,
		client:      client,
		lane:        lane,
		delivery:    delivery,
		relays:      relays,
		sockets:     sockets,
		caches:      caches,
		known:       known,
		stopWakes:   stopWakeReports,
		rewrites:    rewrites,
		handovers:   deliveryConfig.roleKeepDrains,
		stopPrivate: stopPrivate,
		privateDone: privateDone,
	}

	stopping, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	observationStopsWith(stopping)

	sessionLive, _ := sessions.Windows()
	ready := &listenerDeps{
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
		consumer:      consumer,
		streamName:    bus.Stream,
		wakes:         wakes,
		delivery:      &deliveryConfig,
		confirmed:     dedupe.New[bus.MsgKey](10 * time.Minute),

		sendsToUnresponsive:  sendsToUnresponsive,
		registrationRefusals: registrationRefusals,
		wakesWithoutProject:  wakesWithoutProject,
		senderLimit:          senderMessageLimit,
		dispatchPrincipal:    dispatchPrincipal,
		relaySockets:         sockets,
		repositories:         repositories,
		privateProjects:      private,
		repositoryWarnings:   &repositoryWarningCache{},
		registrationBudget:   storeRequestWait(),

		keepRoleWithoutSourceSession: keepRoleWithoutSourceSession,
		legionKeyPolicy:              legionKeys,
	}
	openV1Routes(v1Gate, ready, &v1Deps, cfg.MachineID, logger, listeningAt)

	observeBeforeBind(stopping)
	bind, err := bindStartupListenerDurable(stopping, clock.Real(), ready, jetStreamDeliveryHandler(deliveryConfig), logger, bindings.acquire())
	if err != nil {
		switch {
		case durableRefused(err):
			logger.Error(durableRefusedLine, slog.String("error", err.Error()))
		case errors.Is(err, errListenerDurableBindExhausted):
			logger.Error("subscribe failed after max attempts, shutting down",
				slog.String("error", err.Error()),
				slog.Int("attempts", bind.attempts),
				slog.Int64("waited_ms", bind.waited.Milliseconds()),
			)
		case stopping.Err() != nil:
			logger.Info("received signal, shutting down", slog.String("signal", context.Cause(stopping).Error()), slog.String("phase", "durable bind"))
		default:
			logger.Error("durable bind failed, shutting down",
				slog.String("error", err.Error()),
				slog.Int("attempts", bind.attempts),
				slog.Int64("waited_ms", bind.waited.Milliseconds()),
			)
		}
		shutdownListener(logger, parts, listenerLoops{})
	}
	deps.Store(ready)
	logger.Info("envoy-listener ready (NATS connected)")
	consumerSweep := newSessionConsumerSweep(edge, delivery, sessions, ready, relays, logger)
	relays.setOwned(true)

	// Phase 6b: Start interest reaper for stale KV cleanup.
	// Cross-references envoy_sessions with envoy_interests (permanent) to stop the rows of dead
	// sessions, keeping their subscriptions for their next registration. It counts each row's age
	// from the later of the row's last write and the session's last heartbeat in this listener's
	// session copy (sessionLastHeartbeat), so a row no heartbeat rewrites lives from its session's
	// heartbeat. It deletes rows with nothing to keep and rows past the session's life
	// (store.StoppedInterestRetention plus store.InterestRefreshAge). Each of these loops lists a
	// bucket through watchers whose consumers nats.go creates and deletes, so the shutdown stops
	// them and waits for a pass in flight before it drains NATS (kvLoopsDone).
	//
	// The live window is what the role claim reaper weighs a claim against twice, because the
	// two grants it makes are both that long. A restored claim's holder gets one live window
	// from this listener's start to register again, not one bucket maximum age: the window is
	// what makes a session live to every other reader, and with a maximum age raised past the
	// gone horizon the age would hold a dead holder's claim for an hour after the reaper had
	// already found it gone. A claim the hand-back marked takes none of that grace: the grace
	// is for a holder to register again, no registration renews a marked claim, and so over
	// such a claim it could only hold the role past the window its own renewal is weighed
	// against. And every claim, restored or not, is kept while its own holder answered for it
	// inside one live window, so a holder that goes on renewing its claim keeps its role even
	// where the session id it registered under has left the bucket - which is what a second
	// process that resumes that id and then deregisters it leaves behind
	// (store.Registry.ReapRoleClaims).
	//
	// The role claim reaper runs at ENVOY_ROLE_CLAIM_REAP_INTERVAL, its own period and not the
	// session reaper's: what it waits for is what that reaper decides, but a pass of it is what
	// takes a gone holder's role away, and an operator who shortens the session reaper's period
	// to settle the bucket's maximum age sooner is not asking for that (the two defaults say
	// why). Each pass is judged against this listener's own live window, not counted, so the
	// period moves when a gone holder's role is freed and nothing else.
	kvLoopsCtx, kvLoopsCancel := context.WithCancel(context.Background())
	kvLoopsDone := []<-chan struct{}{
		registry.StartReaper(kvLoopsCtx, func(sessionID string) (bool, error) { return sessionMayBeLive(clock.Real(), sessions, sessionID) }, sessionLastHeartbeat(sessions), 5*time.Minute, store.InterestReapGrace),
		registry.StartRoleClaimReaper(kvLoopsCtx, func(sessionID string) bool { return roleHolderMayBeLive(logger, clock.Real(), sessions, sessionID) }, roleClaimReapInterval, sessionLive, sessionLive),
		sessions.StartSessionReaper(kvLoopsCtx, sessionReapInterval, session.SessionReaper{
			Client:              client,
			Reaped:              sessionsReaped,
			StoredAfterLastSeen: sessionStoredAfterLastSeen,
			Known:               known,
			KnownWrites:         checkCounters.KnownSessionReapWrites,
			DeleteConsumer: func(ctx context.Context, sessionID string) {
				delivery.deleteConsumer(ctx, ready, sessionID, nil)
			},
		}),
	}

	kvLoopsDone = append(kvLoopsDone, startKeptRoleSweep(kvLoopsCtx, deliveryConfig, roleWakeInterval,
		sweepPhase(sweepPhaseSeed("kept role sweep"), roleWakeInterval)))

	if repositories != nil {
		edgeDone := make(chan struct{})
		go func() {
			defer close(edgeDone)
			ticker := time.NewTicker(edgeRepositoryRefresh)
			defer ticker.Stop()
			runEdgeRepositories(kvLoopsCtx, ready, cfg.MachineID, ticker.C)
		}()
		kvLoopsDone = append(kvLoopsDone, edgeDone)
	}

	kvLoopsDone = append(kvLoopsDone, startSessionConsumerSweep(kvLoopsCtx, clock.Real(), delivery, ready, consumerSweep, sessions,
		sessionConsumerSweepInterval, sweepPhase(sweepPhaseSeed("session consumer sweep"), sessionConsumerSweepInterval)))

	kvLoopsDone = append(kvLoopsDone, startSweep(kvLoopsCtx, clock.Real(), interestRowRecheckInterval,
		sweepPhase(sweepPhaseSeed("interest row recheck"), interestRowRecheckInterval),
		func(ctx context.Context) { delivery.recheckHeldRows(ctx, registry, sessions) }))

	kvLoopsDone = append(kvLoopsDone, registry.StartInterestMarkerCollector(kvLoopsCtx, client.JS, 5*time.Minute))

	summaryCtx, summaryCancel := context.WithCancel(context.Background())
	if ciStore != nil {
		ciDebounce := envconf.Duration(logger.Slog(), os.LookupEnv, "ENVOY_CI_DEBOUNCE", 5*time.Second)
		cistore.StartSummaryLoop(summaryCtx, ciStore, publisher, ciDebounce, listenerCISummaryTick, ciLegacyHeld, logger)
		startCIRepairs(summaryCtx, client, ciStore, webhookCfg.GitHub.VerdictAppID, logger.Slog())
	}

	if mergeStateReady != nil {
		mergeStateDone := make(chan struct{})
		go func() {
			defer close(mergeStateDone)
			mergeStateReady.run(kvLoopsCtx, mergeState, func(ctx context.Context) error {
				return mergestate.Open(ctx, client, cfg.NATSReplicas)
			}, logger.Slog())
		}()
		kvLoopsDone = append(kvLoopsDone, mergeStateDone)
	}

	if edge == nil {
		startListenerReadyReports(summaryCtx, client, logger, listenerReadyInterval)
	}

	startLegacySubjectsLog(summaryCtx, logger, met, legacySubjectsLogInterval)

	startPresenceObserver(summaryCtx, relays, streamPresenceReads{consumers: delivery.consumers, client: client}, presenceClock(), listenerPresenceInterval, logger)

	monitorCtx, monitorCancel := context.WithCancel(context.Background())
	probeDurable := func() error {
		err := durableProbe(monitorCtx, client, consumer, func(info *nats.ConsumerInfo, at time.Time) {
			if relays.owned.Load() {
				return
			}
			subject := info.Config.DeliverSubject
			acquisition := bindings.acquire()
			acquisition.read(info, at, subject)
			acquisition.bound(subject)
			relays.setOwned(true)
		})
		if errors.Is(err, nats.ErrConsumerNotFound) || errors.Is(err, errDurableUnbound) {
			relays.setOwned(false)
		}
		return err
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
				return rebuildListenerDependencies(
					monitorCtx,
					client,
					caches,
					probeDurable,
					consumer,
					jetStreamDeliveryHandler(deliveryConfig),
					func() { relays.setOwned(true) },
					bindings,
				)
			},
			func() { _ = syscall.Kill(os.Getpid(), syscall.SIGTERM) },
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
		stop: func() {
			monitorCancel()
			summaryCancel()
			kvLoopsCancel()
		},
		monitorDone: monitorDone,
		kvLoopsDone: kvLoopsDone,
	})
}

func openSessionDelivery(cfg config.Service, inactiveThreshold time.Duration, client *bus.Client, logger *logging.Logger, edge *edgeGrant, start *natsStart, lookup func(string) (string, bool), exit func(int)) (*sessionDelivery, error) {
	delivery, err := startSessionDelivery(cfg, inactiveThreshold, client, logger, edge, start)
	if err != nil {
		start.stepFailed(logger, "session consumer connection failed: every session is delivered through a consumer of its own", err, lookup)
		client.Conn.Close()
		exit(1)
	}
	return delivery, err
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
	kvLoopsDone       []<-chan struct{}
	beforeKVLoopsWait func()
}

type listenerParts struct {
	server      *http.Server
	profile     *http.Server
	client      *bus.Client
	lane        roleLane
	delivery    *sessionDelivery
	relays      *sessionRelays
	sockets     *relaySockets
	caches      []listenerCache
	known       *session.KnownSessions
	stopWakes   func()
	rewrites    *sessionRewrites
	handovers   *roleKeepGuards
	stopPrivate func()
	privateDone <-chan struct{}
}

const (
	stopHTTPGrace       = 10 * time.Second
	stopLaneDrain       = 3 * time.Second
	stopLaneGrace       = stopLaneDrain + roleForwardTimeout
	stopClientDrain     = 13 * time.Second
	stopBudget          = stopHTTPGrace + stopLaneGrace + stopClientDrain
	listenerGraceMargin = 7 * time.Second
)

func shutdownListener(logger *logging.Logger, parts listenerParts, loops listenerLoops) {
	stopListener(logger, parts, loops)
	os.Exit(1)
}

func stopListener(logger *logging.Logger, parts listenerParts, loops listenerLoops) {
	if loops.stop != nil {
		loops.stop()
	}
	parts.rewrites.stopping()
	if parts.stopWakes != nil {
		parts.stopWakes()
	}
	if parts.stopPrivate != nil {
		parts.stopPrivate()
	}
	parts.handovers.end()

	shutdownCtx, cancel := context.WithTimeout(context.Background(), stopHTTPGrace)
	defer cancel()
	parts.sockets.stop()
	parts.relays.stop(shutdownCtx)
	if parts.profile != nil {
		_ = parts.profile.Close()
	}
	if err := parts.server.Shutdown(shutdownCtx); err != nil {
		logger.Warn("http shutdown error", slog.String("error", err.Error()))
	}
	parts.delivery.awaitDeletes(shutdownCtx)
	parts.delivery.drain(shutdownCtx)

	if loops.monitorDone != nil && !closedWithin(shutdownCtx, loops.monitorDone) {
		logger.Warn("self-health monitor still running at shutdown")
	}
	if loops.beforeKVLoopsWait != nil {
		loops.beforeKVLoopsWait()
	}
	for _, done := range loops.kvLoopsDone {
		if !closedWithin(shutdownCtx, done) {
			logger.Warn("a KV bucket pass still running at shutdown")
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
	for _, c := range parts.caches {
		c.cache.StopWatch()
	}
	parts.known.StopWatch()
	if err := parts.client.Drain(stopClientDrain); err != nil {
		logger.Warn("nats drain error", slog.String("error", err.Error()))
	}

	logger.Info("envoy-listener shutdown complete")
}

func bucketAgeAdvice(hostListener bool) string {
	if hostListener {
		return "a host's listener may not change the bucket: set ENVOY_SESSION_MAX_AGE on a listener with a NATS user of its own"
	}
	return "raise ENVOY_SESSION_MAX_AGE"
}
