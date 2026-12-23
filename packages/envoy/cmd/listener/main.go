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
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock"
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

// listenerDeps holds the NATS-dependent resources, all open. main builds the /v1 handlers over it
// once the stores are open. /healthz, which answers during startup too, reads it through an
// atomic.Pointer that stays nil until the durable consumer binds; the list gauges read it through
// another that openV1Routes publishes when /v1 opens (registerListGauges).
type listenerDeps struct {
	client   *bus.Client
	registry *store.Registry
	sessions *session.SessionRegistry
	// checkCounters holds the caller-scoped series of each registration and record-writing path.
	checkCounters productionCheckCounters
	// clock is what the bounds this listener holds in its own process are measured on: the
	// budget each /v1 route gives its bus work (sendRequestBudget and the read timeouts beside
	// it), and the healthzBudget /healthz and /readyz give their bus checks. It is nil in
	// production, and clk reads it as clock.Real then. A test that asserts one of those bounds hands
	// a clocktest.Fake here, reads the bound armed on it (clocktest.Fake.Armed, or SetWhen, which
	// reads and moves under one hold of the fake's lock) and moves the fake past it, rather than
	// waiting the bound out on the machine's own clock; a rig whose rows move no bound holds them all
	// on a fake nothing moves (holdRouteBounds, onStillClock), and a test that builds the deps with
	// neither leaves it nil. What nats.go and the server time for themselves is not here.
	clock clock.Clock
	// known is the store of every session that registered in the last 30 days
	// (session.KnownSessions). It keeps a cache of its own outside caches below, so the
	// self-health monitor never restarts a listener over it. A listener whose NATS user may not
	// open its bucket holds a store that answers no record and writes none until an attempt of its
	// own opens the bucket; nil here is a listener that could not build a JetStream context and a
	// test that builds the handlers without a store. Every method of it is safe on a nil store,
	// so no call site checks.
	known *session.KnownSessions
	// legionAgents is the Legion agent registry the /v1/legion/agents routes serve, or why it is
	// unavailable. It keeps no cache, so it is in no list of caches.
	legionAgents *legionAgentRegistry
	// handoff hands a send or role publish no live session takes to a stopped Legion agent's
	// daemon (handOffToLegion); nil hands nothing off.
	handoff *legionHandoff
	// keepRoleWithoutSourceSession lets a role publish be kept even when no sender would hear
	// that its copy expired (roleSend.noHolder). It is set once at startup and defaults to false.
	keepRoleWithoutSourceSession bool
	// ciStore is nil on a listener that mounts no GitHub webhook route, the one route that uses it.
	ciStore *cistore.Store
	// roleLane is the role lane's own client (bus.ConnectRoleLane), nil in a test that builds the
	// handlers without it.
	roleLane *bus.Client
	// consumers manages the session consumers registrations ask for (sessionDelivery); nil in a
	// test that builds the handlers without it, which refuses every registration with
	// consumer_error. delivery, below, is the delivery handlers' own configuration, which the
	// routes share.
	consumers *sessionDelivery
	// caches lists the stores above that are open, for the sites that treat every cache alike.
	caches []listenerCache
	// wakes publishes the wake reports a role send with no holder and a send to a session with no
	// record raise, off those paths and under the listener's own lifetime (wakeReporter); nil in a
	// test that builds the deps without it, and in edge mode, either of which reports no wake.
	wakes *wakeReporter
	// consumer names the durable whose lag /healthz reports.
	consumer           string
	streamName         string
	streamInfo         streamInfoLookup
	repositoryWarnings *repositoryWarningCache
	// delivery is the config main hands the delivery handlers (the role lane and the durable),
	// wired once, so the publish route forwards through its forwardRole, records each
	// session it confirms in its dedupeCache (so the handlers do not deliver that key to it again),
	// and writes each send's delivery line and delivery_status count through its logger and
	// messagesDelivered, reading as the role lane's do, beside the route's own request record
	// (request_record.go). The route never reads that dedupeCache, since the handlers write it
	// for deliveries of their own, which are not the route's forwards.
	delivery *listenerDeliveryHandlerConfig
	// confirmed is the publish route's own record of each (message key, session) the route stored
	// a forward for, which only the route writes, keyed by the key the stream names the stored copy
	// by (bus.MsgIDKey). A send skips a holder or recipient recorded there, so envoy-client's retry
	// of a send does not forward again to one the first attempt already had the stream store the
	// message for.
	confirmed *dedupe.Cache[bus.MsgKey]
	// sendsToUnresponsive counts the sends POST /v1/messages/send took for a recipient past the
	// live window and stored for it (sendHandler). It is how a box's operator sees that a growing
	// share of its traffic is going to sessions that have stopped answering, before any of them
	// reaches the gone horizon.
	sendsToUnresponsive *metrics.Counter
	// registrationRefusals counts each registration subscribeHandler refuses, by cause
	// (registrationRefusals); nil, which counts nothing, in a test that builds the deps without it.
	registrationRefusals *registrationRefusals
	// records writes the census records (census_records.go), each registration's among them;
	// nil, which writes none, in a test that builds the deps without it.
	records *censusRecords
	// wakesWithoutProject counts the wake reports the routes decide that name no project the
	// listener knows (wakesWithoutProjectMetric): a role wake of a role that is no Legion role
	// token, and an agent wake of a session whose registry entry is missing or unread. It is the
	// counter the delivery paths count theirs on (listenerDeliveryHandlerConfig.wakesWithoutProject);
	// nil counts nothing, which is what every test that builds listenerDeps itself runs with.
	wakesWithoutProject *metrics.Counter
	// senderLimit is the operator's limit on the messages each agent session sends through this
	// listener (sender_limit.go). nil is no limit, which is what every test that builds
	// listenerDeps itself runs with.
	senderLimit *senderLimit
	// dispatchPrincipal is ENVOY_DISPATCH_PRINCIPAL, Dispatch's own verified principal
	// (resolveListenerDispatchPrincipal): the one caller whose send may carry a role mark
	// (sendHandler). Empty names nobody, and every send carrying one is refused.
	dispatchPrincipal string
	// relaySockets is an edge listener's relay sockets (relay_socket.go), nil on every other
	// listener, which answers the socket's path 404 (relaySocketRoute).
	relaySockets *relaySockets
	// repositories is the edge listener's reader of the repositories its projects' issues
	// resolve to (the broker's GET /v1/project-repositories, edge_repositories.go), nil on every
	// listener but an edge one.
	repositories *edgeRepositories
	// privateProjects is the listener's copy of Dispatch's private projects (private_projects.go):
	// on a listener that is not an edge it holds a request made with a broker token to the private
	// projects that token names. nil holds no request so, which is what an edge listener and every
	// test that builds listenerDeps itself without one run with.
	privateProjects *privateProjects
	// registrationBudget is the budget of POST /v1/interests/subscribe (subscribeHandler): its
	// store work and every consumer call it makes, the repair after its entry included, timed from
	// the request's arrival. Zero uses the listener's route budget (sendRequestBudget in production).
	// It is a seam for a test whose own work runs inside that budget, as a session's consumer lock
	// it holds while it writes, or a hook a pass calls: such a test gives the registration what is
	// left of the test binary's deadline here (budgetsUntilTheDeadline), so the budget does not count
	// the test's work, which a loaded machine slows as it slows the bus; a test build of the
	// listener's binary sets it from storeRequestWaitBuild.
	registrationBudget time.Duration
	// afterRegistrationUnlock runs in POST /v1/interests/subscribe once each path's pass has
	// released the session's lock - the unchanged path's after a write that landed and before its
	// fence (registerUnchanged), and the full path's answering pass (registerPass) - and before the
	// route builds and writes its answer, given the session's id; the registration still holds the
	// session's registration lock there (sessionDelivery.registrationLocks), so a hook that
	// registers the same session on this listener waits for it; beforeUnsubscribeAnswer runs in POST
	// /v1/interests/unsubscribe once the consumer's refollow has returned and before the route
	// writes its answer, given the session's id. Each is nil unless a test sets it, which holds
	// the request open there while another goroutine acts.
	afterRegistrationUnlock func(sessionID string)
	beforeUnsubscribeAnswer func(sessionID string)
}

// registrationBudgetOr is the registration's budget: the listener's route budget unless
// a test set one.
func (d *listenerDeps) registrationBudgetOr() time.Duration {
	if d.registrationBudget == 0 {
		return listenerSendRequestBudget
	}
	return d.registrationBudget
}

// clk is the clock d's own bounds are measured on: the one a test gave it - a fake it moves past a
// bound it asserts, or one whose bounds nothing moves (holdRouteBounds) - and clock.Real for a
// deps built without one, which every production build is.
func (d *listenerDeps) clk() clock.Clock {
	if d.clock == nil {
		return clock.Real()
	}
	return d.clock
}

// routesTimeouts is d's routes' clock (clk) read at each call, for a handler that takes its clock
// when the routes are registered (adminInterestsHandler): a rig that holds its routes' bounds
// after it registered them (holdRouteBounds) holds that handler's bounds too. In production it is
// clock.Real, as clk is.
type routesTimeouts struct{ d *listenerDeps }

func (c routesTimeouts) WithTimeout(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	return c.d.clk().WithTimeout(ctx, timeout)
}

// kvCache is what the listener asks of each KV-backed cache it keeps.
type kvCache interface {
	Rewatch(context.Context, *nats.Conn) error
	WatchErr() error
	// NeedsRead reports a copy that does not follow its bucket with no read under way to make it
	// (kvwatch.Watcher.NeedsRead), which only a Rewatch repairs.
	NeedsRead() bool
	// Disconnected says the connection the cache's watcher reads through was lost
	// (kvwatch.Watcher.Disconnected).
	Disconnected()
	Ping() error
	StopWatch()
	EndWatch(context.Context)
}

// listenerCache is one cache under the name /healthz and self-health report it by, with the
// copied buckets it reads and the listener's record of which it last found missing
// (missing_buckets.go). A test that builds a cache list of its own names neither, and its caches
// are never missing.
type listenerCache struct {
	name    string
	cache   kvCache
	buckets []string
	missing *missingBuckets
}

// bucketMissing reports whether the listener last found one of the cache's buckets missing: the
// cache is then neither rewatched nor rebuilt, since only the operator's `envoy-infra buckets`
// brings a bucket back, and no listener creates one.
func (c listenerCache) bucketMissing() bool {
	return c.missing.holdsAnyOf(c.buckets)
}

// readsAnyOf reports whether the cache reads one of buckets.
func (c listenerCache) readsAnyOf(buckets []string) bool {
	return anyOf(c.buckets, buckets)
}

// listenerCaches lists the caches the listener keeps. It is the one place that names them, so
// rewatch, self-health, /healthz and shutdown each reach every cache. The interest registry's two
// watchers are two caches, each over its one bucket (store.Registry.InterestCache,
// RoleClaimCache), so a missing role bucket leaves the interest watcher checked, rewatched and
// rebuilt, and a missing interest bucket leaves the role claim watcher so. ciStore is nil on a
// listener that mounts no GitHub webhook route, and then no site reaches a CI cache.
func listenerCaches(registry *store.Registry, sessions *session.SessionRegistry, ciStore *cistore.Store, missing *missingBuckets) []listenerCache {
	caches := []listenerCache{
		{name: "interest", cache: registry.InterestCache(), buckets: []string{bus.InterestBucket}, missing: missing},
		{name: "role claim", cache: registry.RoleClaimCache(), buckets: []string{bus.RoleClaimBucket}, missing: missing},
		{name: "session", cache: sessions, buckets: []string{bus.SessionBucket}, missing: missing},
	}
	if ciStore != nil {
		caches = append(caches, listenerCache{name: "CI", cache: ciStore, buckets: []string{bus.CIStateBucket}, missing: missing})
	}
	return caches
}

// sessionMayBeLive is the reapers' test of a session: it answers false only for a session that is
// gone (session.Gone), and the session bucket's stream leader is what says so (liveSessionEntry: a
// record the cache holds, or else a read of the session's own key from the leader,
// session.SessionRegistry.RefreshFromLeader). A direct get would not do: on a replicated bucket a
// copy that has not applied a registration made a moment ago answers that the session has no
// record, and the reaper would stop or delete a live session's interest or release its role. So a reaper
// takes nothing from a session that has merely stopped answering - its interests and its role
// claims stand for the whole gone horizon - nor from one another listener registered a moment
// ago, nor from one the session cache does not hold because it has not read its bucket yet or is
// reading it again. Its error is a read that did not answer, on which the reaper keeps what it
// would have changed for its next cycle.
//
// A reaper answers no caller, so it holds no request context and reads under context.Background()
// with roleHolderReadTimeout as its bound, timed on clk, the same bound each read of role
// delivery's resolution waits.
func sessionMayBeLive(clk clock.Timeouts, sessions *session.SessionRegistry, sessionID string) (bool, error) {
	_, _, err := liveSessionEntry(context.Background(), clk, sessions, sessionID, roleHolderReadBound(), notGone, sessions.RefreshFromLeader)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return false, nil
	}
	return true, err
}

// sessionLastHeartbeat is the interest reaper's heartbeat of a session (store.Registry.Reap): the
// UpdatedAt of the entry the session copy holds for it, in any state, else the last heartbeat the
// copy keeps for a departed session (session.SessionRegistry.LastSeen), else 0, where this
// listener knows none. It reads the entry first because LastSeen answers 0 for a session whose
// entry the copy still holds, a gone one included.
func sessionLastHeartbeat(sessions *session.SessionRegistry) func(string) int64 {
	return func(id string) int64 {
		entry, _ := sessions.Get(id)
		return lastSeenOf(sessions, id, entry)
	}
}

// knownTouchSessions supplies this machine's sessions that have not gone, each with the heartbeat
// its entry carried when listed (SessionEntry.UpdatedAt), which the known store's touch writes as
// the record's last_seen where it is later than the record's own: the listing is the snapshot, so a
// session whose entry leaves before its touch is still touched with its own last heartbeat.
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

// roleHolderMayBeLive is the role reaper's liveness check (sessionMayBeLive, its bound timed on
// clk), logging a read that did not answer, on which the claim is kept for the next cycle.
func roleHolderMayBeLive(logger *logging.Logger, clk clock.Timeouts, sessions *session.SessionRegistry, sessionID string) bool {
	live, err := sessionMayBeLive(clk, sessions, sessionID)
	if err != nil {
		logger.Warn("role claim reaper kept a claim whose holder's session it could not read", slog.String("session_id", sessionID), slog.String("error", err.Error()))
	}
	return live
}

// defaultSessionReapInterval is how often the session reaper runs when ENVOY_SESSION_REAP_INTERVAL
// names no other period. A record is deleted within one period of reaching the gone horizon, and
// the bucket's maximum age is settled once per period, so a raise made elsewhere reaches this
// listener that soon (session.ReapSessions): a minute, which is what the two-minute adoption this
// change is accepted on needs, and what the setting's documentation states.
const defaultSessionReapInterval = time.Minute

// defaultRoleClaimReapInterval is how often the role claim reaper runs when
// ENVOY_ROLE_CLAIM_REAP_INTERVAL names no other period: the five minutes the fixed pass this
// change replaces ran at, which the deployment keeps.
//
// It is not the session reaper's period, short though that is. A session's record reads gone
// when the session bucket expires its key as well as when its last registration passes the gone
// horizon. A bucket `envoy-infra buckets` creates keeps a record for 2 hours (session.BucketMaxAge,
// a constant: the default gone horizon plus one hour). A bucket an older build created keeps one
// five minutes until ENVOY_SESSION_MAX_AGE raises it (dispatch://INFRA-3590), so there a stalled
// session's key is gone five minutes after its last heartbeat and the reaper then finds its holder
// gone. Judged every minute, such a stalled holder would lose its role up to five times sooner
// than at five minutes, the period the deployment keeps for it. The
// grace a restored claim gets - and a claim the hand-back marked gets none, since no registration
// renews a marked claim - is measured from the listener's own start against the live window
// (store.Registry.releaseReadExpiredRoleClaim, which the reaper's pass hands the claim it read),
// not counted in passes, so the period does not move it; what the period decides is how long
// after a holder is gone its role is free.
const defaultRoleClaimReapInterval = 5 * time.Minute

// storeRequestWaitBuild is a test build's JetStream request wait, as time.ParseDuration reads it,
// for the listener's spent-proof bucket (withSpentProofRequestWait), session registry
// (session.WithSessionRequestWait), known-session store (session.WithKnownSessionOpenWait and
// session.WithKnownSessionServeWait), interest and role claim registry (store.WithRequestWait) and
// Legion agent registry store (legionagents.WithOpenWait, legionagents.WithReadWait), and for each
// bus connection of the start (natsStart.options), as the client's request wait
// (bus.WithRequestWait, whose doc names each wait it bounds), as the start's hang guard of each
// bucket opened on it, its stream's ensure and its keeper's steps (bus.WithStartHangGuard), and as
// the bound of each bucket read the bus bounds itself on it (bus.WithBucketReadTimeout). In a build
// whose route budget is above production (the alone rigs: aloneListenerBinary sets both
// storeRequestWaitBuild and sendRequestBudgetBuild to 2 h), listenerRequestWaitOptions' scaled
// bus.WithRequestWait(sendRequestBound(bus.RequestTimeout)) comes later in start.extra and wins
// over storeRequestWaitBuild for that request wait (about 5.7 h), while the start's hang guard and
// bucket-read bound stay storeRequestWaitBuild's. It is also a registration's budget
// (listenerDeps.registrationBudget) and the bound of a registration's own consumer call
// (sessionDelivery.registrationCallBudget), the two bounds budgetsUntilTheDeadline sets in a test's
// own process. Through storeRequestWaitOr it is also the bound of each other read, forward and
// consumer call of the listener's own that waits for the NATS server's answers on a path the rows
// need answered, a kept lane's holder window and head read, the healthz budget, and the HTTP
// server's header read, body read and answer write (newHTTPServer). Two kinds of bound take other
// test-build variables: a wake report's attempt takes publishAckWaitBuild's wait (publishAckWait),
// and its whole budget and the Legion hand-off's window are at least that wait; the bounds inside a
// route scale with the route's budget (sendRequestBound, sendRequestBudgetBuild). The rigs that run
// the listener's binary set it with -ldflags "-X main.storeRequestWaitBuild=2h0m0s"
// (agent_subject_wake_test.go's aloneListenerBinary, which new_durable_replay_test.go's rig builds
// too, and send_state_test.go's secondListenerBinary). No shared test give-up reaches a child
// process, so those rigs set a value past every guard that runs their rows: the 30-minute deadline
// of cmd/listener's race targets, listener_test and its parts, which run its untagged
// tests (deadline = 1800 in its BUILD.bazel); a guard raised past it moves it.
// It is empty in every deployed build, where each of those stores keeps its default, 2 s
// (knownBucketOpenWait) for the known-session store's open, legionagents.ReadTimeout for the
// Legion agent registry's reads and 10 s for the rest, each bus connection the bus's own waits,
// the defaults bus.WithRequestWait's doc names for its request wait, 10 s for its bucket reads and
// 36 s for the start's hang guard, a registration the route's budget (3.5 s) and its consumer call
// sessionConsumerCallTimeout (5 s), and each other bound its own value.
var storeRequestWaitBuild string

// storeRequestWait is storeRequestWaitBuild when a test build set it, and 0 otherwise, which leaves
// each store it reaches at its default. A build that set it to anything but a positive
// duration is a broken build, and stops.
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

// storeRequestWaitOr is storeRequestWait in a test build that set storeRequestWaitBuild, and bound
// in every other build.
func storeRequestWaitOr(bound time.Duration) time.Duration {
	if wait := storeRequestWait(); wait > 0 {
		return wait
	}
	return bound
}

// warnIgnoredEnv writes one WARN naming an environment variable this listener no longer reads,
// for each such variable present in the environment at all - an empty value is a variable an
// operator still sets, so it is still reported. reason says what the listener stopped doing, so
// the line tells the operator why the setting configures nothing now, and every line ends by
// asking for its removal from the deployment. The listener starts either way: a deployment that
// still carries the setting must keep running until its operator catches up, which is the
// warn-and-continue line envDuration takes for a value it cannot use. The message and its fields
// are what an operator's log filter matches, so they name the variable exactly as it is written
// in the environment.
func warnIgnoredEnv(logger *logging.Logger, name string, reason string) {
	value, set := os.LookupEnv(name)
	if !set {
		return
	}
	logger.Warn(name+" is set and ignored: "+reason+"; remove it from the deployment",
		slog.String("value", value))
}

// rewatchListenerKVWatchers recreates cache watchers that are not represented by bus.Client
// subscriptions, each move waiting on nothing past ctx. It attempts every one so a failed rebuild
// of one cannot leave the other caches permanently stale too. A cache whose bucket the listener
// last found missing is left alone: no rewatch can open a missing bucket, and none creates one.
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

// endListenerKVWatchers ends every cache's watchers at shutdown, all at once and within ctx, while
// the connection still carries their consumer deletes (kvwatch.Watcher.End); the bus's Drain runs
// it as a drain hook before it drains the connection.
func endListenerKVWatchers(ctx context.Context, caches []listenerCache) {
	var ended sync.WaitGroup
	for _, c := range caches {
		ended.Go(func() { c.cache.EndWatch(ctx) })
	}
	ended.Wait()
}

// hookListenerKVWatchers ties every cache's KV watcher to the client's connection. KV watchers are
// not bus subscriptions, so a disconnect tells each cache that its copy stopped following its
// bucket (nats.go keeps a watcher's subscription open through an outage, so nothing else would),
// every recovered connection rewatches them, which reads each bucket again, and the drain ends
// them before the connection's own.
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

// knownSessionMoveHook is the known-session store's reconnect hook: it moves the store to conn
// (session.KnownSessions.Rewatch) and answers nil, logging a WARN for a move that failed while its
// run was live. A move whose run is over (bus.RunEnded, the rule the bus decides a superseded run
// by) logs nothing, so a race the bus reads as superseded is not a WARN here
// (TestTheKnownSessionHookLogsNothingForARunThatIsOver).
func knownSessionMoveHook(known *session.KnownSessions, logger *logging.Logger) func(context.Context, *nats.Conn) error {
	return func(ctx context.Context, conn *nats.Conn) error {
		if err := known.Rewatch(ctx, conn); err != nil && !bus.RunEnded(ctx, conn) {
			logger.Warn("the known-session cache did not move to the recovered connection; the store retries the move on its own backoff",
				slog.String("bucket", bus.KnownSessionBucket), slog.String("error", err.Error()))
		}
		return nil
	}
}

// isUnrecoverableSelfHealthFailure distinguishes state that must be rebuilt
// from transient JetStream deadlines. Rebuild only while the NATS client is
// connected; a disconnected client owns its own infinite reconnect loop. A
// copied bucket found missing is neither (bucketsMissingError): no rebuild opens
// it and no restart creates it, since no listener creates a bucket it copies, so
// the listener serves on with the bucket's writes answering 503 until the
// operator's `envoy-infra buckets` creates it; a cache that reads such a bucket
// is left out of the checks below for the same reason. A missing stream other than
// a copied bucket's, the notification stream's, is terminal: the bus ensures that
// stream again. A cache whose copy needs a read (kvCache.NeedsRead) is rebuilt as
// a stopped watcher is: nothing but a Rewatch reads its bucket again, for instance
// after the reconnect hook's Rewatch failed while the old watcher survived. A role
// lane failure is never one (checkSelfHealth), whatever it wraps: the error of a
// send that failed on a lane connection closed under it says nothing of the main
// bus, which a rebuild would rebuild.
func isUnrecoverableSelfHealthFailure(err error, client *bus.Client, caches []listenerCache) bool {
	var missing *bucketsMissingError
	if err == nil || errors.Is(err, errRoleLaneInactive) || !client.Connected() || errors.As(err, &missing) {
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

// rebuildListenerDependencies rewatches the KV caches and, when the durable probe reports the
// consumer gone or bound elsewhere, subscribes the durable again. It reports success only once
// the server reports this listener bound, so the probe that follows a rebuild reads a settled
// consumer rather than the gap in which the subscription is being replaced. rebound, when not nil,
// is called once the server reports the durable bound to this listener again: the task holds its
// machine's durable binding once more (sessionRelays.setOwned). bindings is the listener's holder
// of its binds' evidence: each rebind is an attempt of its acquisition (bindEvidenceHolder.acquire),
// whose evidence the rebind publishes before it calls rebound; nil keeps none.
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
	// The observation build's listener-before-bind holds a rebuild's bind here too, once the
	// probe found the binding lost, on ctx, which the listener's shutdown ends.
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

// disconnectedFailureThreshold bounds how many consecutive probe failures the self-health monitor
// tolerates while the NATS client reads as not connected (RECONNECTING or CLOSED, mid-recovery).
// nats.go retries a dropped connection every second (ReconnectWait) on its own, so a client still
// disconnected after this many intervals is not inside a brief reconnect gap: the transport itself
// has not come back (a NATS restart or deploy taking longer than expected, or a local forward that
// keeps accepting connections without actually reaching the server), and nats.go's in-place
// reconnect has no way to notice that and give up on its own. At the production interval (30s)
// this is 10 minutes of reading as disconnected. A transport that stalls the open connection
// rather than closing it reads as connected until nats.go's ping check marks it stale (its
// defaults: a ping every 2 minutes, 2 outstanding), so there the exit comes about 15 minutes
// after the stall.
const disconnectedFailureThreshold = 20

// attemptCacheTTL is how long the attempt cache (below) remembers a (message key, session_id)
// pair it recorded before a delivery.
const attemptCacheTTL = 5 * time.Minute

// runSelfHealthMonitor leaves transient dependency timeouts degraded while
// NATS reconnects. A terminal watcher, closed KV handle, or missing durable
// consumer is rebuilt immediately, and a rebuild that reports success is
// probed at once: a healthy probe is a recovery and resets the count, so
// separate faults that each rebuild repairs never add up. A failed probe
// there, transient or terminal, keeps the count and becomes the error the
// terminal line names. Only a terminal failure still there after threshold
// consecutive rebuilds enters the bounded shutdown path so Docker can replace
// an unrecoverable listener.
// A probe that lands in a reconnect gap is that transient case: it fails at
// once with bus.ErrReconnecting while the bus is disconnected (its reconnect
// buffer is off), or at its deadline when the reconnect lands during
// the probe. Either is one WARN, then "self-health recovered" from the next -
// unless connected reads false for disconnectedFailureThreshold consecutive
// probes, in which case the bounded shutdown path runs for this too. That
// count is its own, advanced only while connected reads false and reset the
// moment it reads true again, so it never mixes with a transient failure that
// happens while the client is connected (an unclassified JetStream timeout,
// say), which keeps retrying under the unbounded path above.
// It probes once every interval on clk, the real clock in main.go. The next tick is armed only
// once the work of the one before it is done (clock.Ticker), so a test that moves a
// clocktest.Fake to each tick it sees armed knows that tick's probe, and the rebuild and probe it
// may have led to, have returned.
// ctx is the context main's probe and rebuild read under, which the shutdown cancels. Once it
// ends the monitor takes no further tick, and what a probe or a rebuild answers then is the
// shutdown's doing, not the listener's health, so the monitor returns without logging it,
// counting it or terminating.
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
	// readsDisconnected classifies every probe result, the one right after a rebuild included, so
	// the disconnected count is the same run of probes wherever in the loop they fall.
	readsDisconnected := func() bool { return connected != nil && !connected() }
	// One pass is one tick's work, and the post statement arms the next tick once that work is
	// done, on every continue as at the end of a pass; a return arms none.
	for ; ; ticks.Next() {
		select {
		case <-ctx.Done():
			return
		case <-ticks.C():
		}
		// select chooses at random among ready cases, and Next hands a tick that fell due during a
		// slow pass at once, so that tick can win over a shutdown that came during the pass.
		if ctx.Err() != nil {
			return
		}
		ticks.Took()
		err := probe()
		// Once its wait for the monitor runs out, the shutdown goes on to stop the caches'
		// watchers and drain the connection under a probe still running.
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
				// The rebuild runs under ctx, so a shutdown that cancels ctx mid-rebuild cuts it:
				// with context.Canceled, or with no error, since its durable check reads a read the
				// cancel cut as success (durableProbe). Either is the shutdown, not the rebuild's
				// outcome, and an ordered shutdown writes no ERROR, so the monitor stops here.
				if ctx.Err() != nil {
					return
				}
				if rebuildErr != nil {
					logger.Error("self-health rebuild failed", slog.Int("consecutive", terminalFailures), slog.String("error", rebuildErr.Error()))
				} else {
					logger.Info("self-health rebuild started", slog.Int("consecutive", terminalFailures))
					// Whatever this probe reads, transient or terminal, the count keeps its
					// increment: only a healthy read is a recovery. A failure of the role lane alone
					// is the one exception: the rebuild repaired what it rebuilds, and the lane is
					// neither rebuilt nor a cause of a restart (checkSelfHealth), so such a read
					// ends the count as a healthy one would, while failures keeps counting and
					// `self-health recovered` waits for the lane.
					err = probe()
					if ctx.Err() != nil {
						return
					}
					if err != nil {
						logger.Warn("self-health probe after rebuild failed", slog.Int("consecutive", terminalFailures), slog.String("error", err.Error()))
						if readsDisconnected() {
							// The connected branch above reset the count, so this probe starts it.
							disconnectedFailures = 1
						} else if errors.Is(err, errRoleLaneInactive) {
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

// errCacheNeedsRead is the self-health failure of a cache whose copy does not follow its bucket
// with no read under way (kvCache.NeedsRead).
var errCacheNeedsRead = errors.New("the cache does not follow its bucket and no read of it is under way")

// errRoleLaneInactive is the self-health failure, and the /healthz error, of a role lane that
// forwards no role message (roleLaneInactive).
var errRoleLaneInactive = errors.New("role lane subscription inactive")

// roleLaneInactive reports whether lane, the role lane's own client (bus.ConnectRoleLane),
// forwards no role message: its connection is not connected, or it holds no valid subscription
// that the server accepted (bus.Client.CoreSubOK). A nil lane, an edge listener's, which opens
// none (startRoleLane), or a test's that builds the handlers without it, is not inactive. /healthz
// and the self-health probe both read it.
func roleLaneInactive(lane *bus.Client) bool {
	return lane != nil && (!lane.Connected() || !lane.CoreSubOK())
}

// checkRoleLane is the self-health probe's check of the role lane: errRoleLaneInactive while the
// lane is inactive (roleLaneInactive). When the server refused the lane's subscription on a
// connection that stays connected, the check first sends the subscription again
// (bus.Client.ResendRefusedCore), in the shared queue group and then in the machine's. The server
// applies a grant change by a reload of its configuration, which keeps the connection, so this
// send is what brings the lane back after a reload gives the grant back. The probe reports the
// lane as it found it, and the next probe reads the lane the send left.
func checkRoleLane(lane *bus.Client) error {
	if !roleLaneInactive(lane) {
		return nil
	}
	if err := lane.ResendRefusedCore(); err != nil {
		return fmt.Errorf("%w: sending it again failed: %w", errRoleLaneInactive, err)
	}
	return errRoleLaneInactive
}

// checkSelfHealth pings the KV-backed caches, reports one whose copy needs a read, runs the
// optional durable consumer probe and checks the role lane (checkRoleLane). Returns the first error
// encountered, or nil when all are healthy. A copy that needs a read answers its Ping, so without
// its own failure here the monitor would never rebuild it (isUnrecoverableSelfHealthFailure).
//
// The role lane is checked first, so a refused lane is sent again whatever else fails, and its
// failure is returned last: each failure before it is one the monitor may rebuild, which the
// monitor decides from the error returned. A role lane's failure is never rebuilt and never
// counts toward a restart. A restart would stop every other route, and a start whose grant still
// lacks the role lane fails at its subscribe. So every probe while the lane stays inactive logs
// its WARN, `self-health probe failed`, and the first healthy one logs `self-health recovered`.
func checkSelfHealth(caches []listenerCache, roleLane *bus.Client, durable func() error) error {
	roleLaneErr := checkRoleLane(roleLane)
	for _, c := range caches {
		if c.bucketMissing() {
			// The probe reports the missing bucket itself (bucketsMissingError), after every
			// other check: a rebuild cannot repair this cache, and must not be tried for it.
			continue
		}
		if err := c.cache.Ping(); err != nil {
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

// sessionHealthFields is the session cache's state as /healthz reports it. Kept separate from the
// handler so it stays cheap (no Keys()/List(), just in-memory reads) and unit-testable.
func sessionHealthFields(sessions *session.SessionRegistry) *listenerwire.SessionCache {
	watchError := ""
	if err := sessions.WatchErr(); err != nil {
		watchError = err.Error()
	}
	_, goneHorizon := sessions.Windows()
	return &listenerwire.SessionCache{
		SessionCacheReady: sessions.CacheReady(),
		SessionCacheSize:  sessions.CacheSize(),
		SessionWatchError: watchError,
		// The maximum age in use: the age the session bucket really carries, which the registry
		// reads back after it writes the deployment's own (ENVOY_SESSION_MAX_AGE) and again on
		// every pass of the session reaper. With the setting unset it is the age the bucket
		// already had. The field is always present once the registry is open.
		SessionMaxAge: sessions.TTL().String(),
		// The gone horizon the registry judges a record by, beside the maximum age, so an
		// operator can see from here whether a record stands long enough for the horizon to be
		// reached. The listener warns at its start when the age is at or below the horizon.
		SessionGoneHorizon: goneHorizon.String(),
	}
}

// healthAnswer is one /healthz answer: its HTTP status and its JSON body.
type healthAnswer struct {
	code int
	body listenerwire.Health
}

// healthzHandler is the listener's /healthz, except while the start waits out a refusal of its NATS
// credential, when natsStart.healthz answers 503 in its place. It answers 200 "starting" until
// main publishes deps once the durable consumer binds, which during a rolling deploy waits out the
// task being replaced while /v1 already serves, except that in the fresh naming mode a start whose
// selection state refuses every call answers 503 "not_ready" instead (startingSelectionHealth),
// since its durable never binds; 503 "waiting" while the start waits for a required copied bucket
// (waitingForBuckets), which it does before it reaches the bind, so waiting is answered before
// not_ready; 200 "healthy" with the durable consumer's lag once every dependency answers; 503
// "unhealthy" when NATS is unavailable, the durable subscription is inactive, a cache's watcher has
// stopped, the durable consumer is gone, a bus check did not answer within healthzBudget, or the
// durable consumer is
// "not bound to this listener's subscription" because it was recreated server-side and now
// delivers elsewhere; and 200 "degraded" for a transient KV failure the self-health monitor and
// the NATS reconnect retry, and for a KV watch rebuild stalled past bus.RepairGrace (below). A
// role lane client that is not connected or holds no valid subscription is 503 "role lane
// subscription inactive", since no role message is forwarded then. A listener that mounts no GitHub webhook route keeps no CI cache, and its answer carries
// "ci_cache": "not_applicable".
//
// A rewatch of the KV caches that keeps failing after a reconnect ends no watcher and clears no
// cache, so every other check still passes while the caches follow buckets they no longer watch
// (INFRA-743). The handler therefore reads the client's HookStall, how long the bus's reconnect
// hooks have been due without a run that succeeded, and reports the dependency "KV watch rebuild"
// once it reaches bus.RepairGrace. It reads it last, below every 503 check and immediately before
// the healthy answer, so a stall never stands in for a worse fault: a durable consumer that is
// gone, unbound, or whose info read did not answer is still 503, since a listener that receives
// nothing is not the case the 200 is for. That answer is 200 "degraded" and not 503, because the
// probes act on /healthz: the ECS container health check is curl -sf /healthz, every 30 s with 3
// retries (infra/aws/rendering/listener.go, the healthCheck entry of
// ListenerContainerDefinitions), on a service of one task (infra/aws/webhooklistener.go,
// DesiredCount), and GKE's readiness probe reads it too
// (infra/gcp/dispatch_kube.go, readyProbe). A 503 would replace, or unroute, the only listener
// there is, and its replacement rebuilds into the same failing rewatch with cold caches that warm
// up empty, whose fanout then acknowledges general-topic messages as unmatched and loses them
// (delivery.go, fanoutDelivery), while the running task still serves from the caches it holds,
// stale but not empty. The paging signal for this state is the bus's ERROR "envoy nats reconnect
// hooks have not succeeded" (internal/bus/recovery.go, reportHookFailure), which the AWS rendering
// counts as a log metric filter (infra/aws/rendering/metricfilters.go). A shorter stall is reported
// nowhere here: the bus runs the hooks again within seconds of a failure (internal/bus/recovery.go,
// recoverUntilHealthy), so a rebuild under the bound is being repaired, and a listener would
// otherwise read as degraded over every reconnect. The stall is one bus.Client's, naming no
// cache, so a listener that keeps no CI cache needs no branch of its own. In the fixed naming mode
// the client's last hook reads the cutover marker on the new connection (bus.Client.GateOnMarker,
// registered after the cache rewatch), so a stall whose last failure is that read
// (bus.ErrMarkerRead) has rebuilt the watches: it is reported as the dependency "cutover marker
// read", with the selection bucket and the sentinel's key beside the error, so neither the answer
// nor the paging alarm sends an operator to watchers that are fine.
//
// The checks that go to the bus share one healthzBudget taken from the request's own context and
// armed on d's clock (d.clk(), the real clock in production): the flush, each cache's KV ping and
// the durable consumer's info read. A ping or that read that has not answered when it ends
// (healthzPing) is 503 unhealthy naming the dependency and the context's deadline, so a stall in
// JetStream alone, which the flush's core PING does not see, fails the container health check
// inside the budget, as the 10 s JetStream wait it replaces failed it by running past the check's
// timeout. A check that answered with a failure keeps its answer.
//
// The role claim view is reported too, last of all and as a 200 "degraded" naming it
// (store.Registry.RoleViewErr): until its watcher's first scan has delivered every claim the view
// answers no read, so GET /v1/sessions and GET /v1/registry/<session_id> answer 503 while every
// other check here passes, and the report reads the very state those routes read. It is last so
// that it hides nothing: it comes after every check that can answer 503, so a degraded view never
// takes the place of a fault that does not repair itself. A KV ping or durable info read that
// answered with a transient failure is reported before it, as its own 200 "degraded" carrying
// only status and error, and returns before the checks after it. The role claim view's degraded
// answer instead carries the healthy body's own fields, so a reader loses no counter while the
// view fills. Degraded and not unhealthy, because that view fills itself through its watcher's
// own rescan and a 503 would take a serving listener out of a load balancer for a state that
// repairs itself: a readiness check runs curl -f or -sf against /healthz, which a 200 passes.
// For the same reason the view is no part of Ping or WatchErr, whose terminal failures the
// self-health monitor self-terminates the listener over: a restart completes no scan that keeps
// timing out.
//
// The answer reports the role claim copy's freshness too, under "role_claim_repair"
// (listenerwire.RoleClaimRepair): when the role claim watcher's last whole read of the role bucket
// completed, as RFC 3339 in UTC, and how long ago on the registry's clock, both null until a read
// has completed; the bound that age is held to, store.RoleClaimRepairBound, in seconds; and how many
// claims that read put back into the copy and took out of it (store.Registry.RoleClaimRepair). The
// healthy answer carries it, and so does every degraded answer that keeps the healthy body's
// fields, so a reader and an alert see how stale the copy is in either. A copy whose last whole
// read is older than the bound (store.RoleClaimRepairReport.Err) is 200 "degraded" with the
// error "role claim repair unavailable: …", keeping every other field. It is judged after the role
// claim view and only while the view answers: a view that cannot answer refuses every read of the
// copy whatever its last read's age, and is reported as itself. Degraded and never unhealthy,
// whatever the age: the dispatch-listener's readiness probe runs curl -fsS against /healthz and
// would take that pod out of service in about ten seconds on a 503, and every listener runs this
// one binary. A late repair is the scheduled read's to repair, while the grant guard
// (roleOwnSessionVerdict) refuses to give a role away from its holder meanwhile, and GET
// /v1/sessions keeps answering the copy, which it refuses only when the view cannot be served. The
// answers dependencyHealth gives carry only status and error, and the extra fields
// dependencyHealthWith names, as before: they report a fault below the copy, not its freshness.
//
// Every answer, including waiting, carries the fields issuers sets: the identity token issuers'
// "oidc" and "google" (issuerHealthFields). Nil leaves both null. They never decide the status.
//
// The route serves this handler behind the start's own answer (registerProbeRoutes): while the
// listener's start waits out a refusal of its NATS credential, /healthz answers 503 naming the
// refusal before this handler is asked (natsStart.healthz). Before the start's first refusal and
// once the connect that met it has got in (natsStart.admitted), this handler answers until deps is
// set: 503 "waiting" while the start waits for a required copied bucket it found missing, else in
// the fresh naming mode the 503 "not_ready" above, else 200 "starting". It decides among them from
// one read of the required buckets missing (missingBuckets.required), so a bucket created while it
// answers cannot turn a due not_ready into starting. Once deps is set, listenerHealth answers.
func healthzHandler(deps *atomic.Pointer[listenerDeps], missing *missingBuckets, starting *atomic.Pointer[bus.Client], issuers func(*listenerwire.Health)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if d := deps.Load(); d != nil {
			writeHealth(w, listenerHealth(r.Context(), d, missing), issuers)
			return
		}
		// A start still waiting for a required copied bucket has not reached the bind: waiting.
		if names := missing.required(); len(names) > 0 {
			writeHealth(w, waitingForBuckets(names), issuers)
			return
		}
		// A fresh start whose sentinel refuses every call never binds its durable: say so rather
		// than "starting" for as long as the bind retries.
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

// sessionSelectionHealth is, in the fresh consumer naming mode, why the session consumers' calls
// are refused (bus.SessionConsumers.SelectionHealth): the selection bucket, its sentinel or a key
// missing, or the cutover not run, each named. Every registration is then refused, while the
// listener's other routes serve, so /healthz answers degraded rather than unhealthy. nil in the
// fixed mode, whose /healthz answers as it did before the setting.
func sessionSelectionHealth(ctx context.Context, d *listenerDeps) error {
	if d.consumers == nil || d.consumers.consumers == nil {
		return nil
	}
	return d.consumers.consumers.SelectionHealth(ctx)
}

// listenerHealth checks the dependencies and copied buckets of a listener whose deps main has
// published (healthzHandler answers before that). Bus checks share healthzBudget on d's clock.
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
	// Skip only caches whose buckets are missing. The remaining checks can still report a
	// fault; a missing bucket alone does not warrant taking the listener out of service.
	held := missing.list()
	for _, c := range d.caches {
		if c.readsAnyOf(held) {
			continue
		}
		if err := c.cache.WatchErr(); err != nil {
			// A watcher can end before the monitor notices that its bucket was deleted.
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
		// A ping the loss of the client's connection cut off is terminal, as one a closed
		// connection refused is and one a drop left unanswered past ctx is: the ping takes the
		// connection's watch (bus.KeyValue), so a drop, or the close of a running client's
		// connection, answers bus.ErrRequestLostWithConnection, which Ping returns, answered.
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
		// A read ctx ended did not answer, the info read's own form of healthzPing's unanswered,
		// and a read the loss of the client's connection cut off is terminal as the KV ping's is:
		// the client's JetStream context (bus.Client.JS) takes the connection's watch, so a drop,
		// or the close of a running client's connection, under the read answers
		// bus.ErrRequestLostWithConnection. A read made while the connection reconnects is named as
		// the reconnect it is by that context (bus.ErrReconnecting). Whether the durable the server
		// holds is named as this process names it is unknown once the read fails, so consumer_names
		// says so, and why, beside the configured mode.
		return dependencyHealthWith("durable consumer", err, ctx.Err() != nil || errors.Is(err, nats.ErrConsumerNotFound) ||
			errors.Is(err, bus.ErrRequestLostWithConnection), listenerwire.Health{
			ConsumerNames: "UNKNOWN",
			ConsumerNamesUnknown: fmt.Sprintf("the durable consumer's read failed, so the %s naming mode this process runs is unconfirmed on the server: %v",
				d.client.ConsumerNames(), err),
		})
	}
	// One read and no confirming second one, unlike durableProbe's: the endpoint reports the
	// fault the moment a request finds it, and a request landing in a rebuild's own gap simply
	// answers 503 until the next one.
	if durableUnbound(consumerInfo, d.client) {
		return dependencyHealth("durable consumer", errDurableUnbound, true)
	}
	if len(held) > 0 {
		slices.Sort(held)
		return missingBucketHealth(held)
	}
	// Last, below every 503 check: "degraded" is the answer only when nothing worse holds.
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
	// Last, so that no fault above is reported as this one: every check before it that can
	// answer 503 has passed. The answer keeps the fields above it, so a reader of the counters
	// loses none while the view fills or while its repair is late. A view that cannot answer
	// is reported before a late repair, since it is what every read of the copy is refused by.
	// The repair is read once, and after the view: the field and the error are one reading,
	// and a view that answers already has a completed whole read in that reading.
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

// roleClaimRepairHealthOf is report as /healthz's "role_claim_repair" field answers it
// (listenerwire.RoleClaimRepair): the role claim watcher's last whole read of the role bucket that
// completed (store.Registry.RoleClaimRepair), its age to the millisecond on the registry's clock,
// the age store.RoleClaimRepairReport.Err judges, beside the bound that age is held to,
// store.RoleClaimRepairBound.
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

// healthzBudget bounds the bus checks of one /healthz or /readyz answer, armed on d.clk(). A test
// build that set storeRequestWaitBuild bounds /healthz's by that wait instead (listenerHealth,
// storeRequestWaitOr), since the rigs that run the listener's binary wait for /healthz to answer
// healthy.
const healthzBudget = 3 * time.Second

// busAnswers is the bus check /healthz and /readyz share: a flush of the listener's connection, a
// core PING its server must answer within ctx. Its failure is what /healthz answers 503 "nats
// unavailable" for, first of its checks, and what /readyz answers 503 "unavailable" for once /v1
// is open, since then /v1's routes answer bus-unavailable 503s (readyzHandler).
//
// The flush takes nats.go's connection lock before it waits on ctx, and again to forget its PING
// once ctx ends, and nats.go holds that lock through a reconnect's dial and handshake, up to the
// client's connect timeout (5 s). Waited for through bus.Bounded, a flush that meets a handshake
// fails at ctx's end, so each check answers at its budget. The flush left running sends one PING
// once nats.go lets the lock go, which changes nothing.
func busAnswers(ctx context.Context, d *listenerDeps) error {
	conn := d.client.Connection()
	_, _, err := bus.Bounded(ctx, nil, func() (struct{}, error) { return struct{}{}, conn.FlushWithContext(ctx) })
	return err
}

// healthzPing is cache's Ping as a /healthz request holding ctx waits for it (bus.Bounded), on
// conn, the client's connection the caches' buckets are on: nats.go's KV Status takes no context,
// so a ping that has not answered when ctx ends is answered false, with ctx's error, the "context
// deadline exceeded" a ping that waited out the JetStream MaxWait failed with. The abandoned ping
// runs on to its answer or that wait; what it can still do then - record a recreated bucket's error
// on its watcher, or prune the session cache's last-seen times - is what any later ping would do.
func healthzPing(ctx context.Context, conn *nats.Conn, cache kvCache) (answered bool, err error) {
	_, answered, err = bus.Bounded(ctx, conn, func() (struct{}, error) { return struct{}{}, cache.Ping() })
	return answered, err
}

// dependencyHealth is /healthz's answer for a dependency that failed with err: 503 "unhealthy"
// when the failure is terminal, else 200 "degraded".
func dependencyHealth(dependency string, err error, terminal bool) healthAnswer {
	return dependencyHealthWith(dependency, err, terminal, listenerwire.Health{})
}

// dependencyHealthWith is dependencyHealth with the fields extra sets beside status and error,
// whose own Status and Error it replaces.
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

// carryReport adds a dependency's failure to a 200 /healthz answer: the answer is "degraded", and
// a report it already carries keeps its place, with this one named after it.
func carryReport(response *listenerwire.Health, dependency string, err error) {
	reported := dependencyUnavailable(dependency, err)
	if response.Error != "" {
		reported = response.Error + "; " + reported
	}
	response.Status = listenerwire.HealthDegraded
	response.Error = reported
}

// writeHealth writes answer as one /healthz answer, with the fields issuers sets added
// (issuerHealthFields; nil sets neither, which leaves both null). Those fields are reports beside
// the answer and never decide its status, which the answer carries before they are set: a
// listener whose issuer cannot be read serves everything else, so a probe that failed on it would
// take that service away for an outage the listener serves through, as Dispatch's service_tokens
// field does not.
func writeHealth(w http.ResponseWriter, answer healthAnswer, issuers func(*listenerwire.Health)) {
	if issuers != nil {
		issuers(&answer.body)
	}
	w.WriteHeader(answer.code)
	_ = json.NewEncoder(w).Encode(answer.body)
}

// dependencyUnavailable is the `error` field a /healthz answer gives for a dependency, so the
// degraded answer that keeps the healthy body's fields reads exactly as dependencyHealth's does.
func dependencyUnavailable(dependency string, err error) string {
	return dependency + " unavailable: " + err.Error()
}

// webhookRoute is one configured webhook path and the handler it serves over the only
// dependencies a webhook uses: the publisher it publishes through, the CI lane the GitHub route
// stores each workflow_job and workflow_run delivery on (nil while ENVOY_CI_LANE is unset), and
// the CI store the GitHub route records checks in and the merge-state observer it tells of each
// published delivery, which main makes only when that route is configured.
//
// The handler is built here, and not before webhookRoutes is called, because none is open when
// main registers the paths: the routes answer 503 until they are.
type webhookRoute struct {
	path    string
	handler func(webhook.Publisher, webhook.CILane, *cistore.Store, webhook.MergeStateObserver) http.Handler
}

// webhookBodyRefusedMetric counts the webhook deliveries the body budget turned away with a 503
// (bodybudget.BodyBudget), by route path, so a sustained fill of the budget shows as a rate.
const webhookBodyRefusedMetric = "envoy_webhook_body_refused_total"

// webhookRoutes lists the webhook routes the configuration enables. main registers the paths
// before NATS is up, so they answer 503 while it connects, and builds the handlers once NATS and,
// for the GitHub route, the CI store are open. The GitHub route counts its CI-lane deliveries in
// ciLane.
//
// Every route reads its bodies against one budget of cfg.BodyBudget bytes, made here once for the
// listener (bodybudget.BodyBudget), so what anonymous senders can make the listener hold before any
// signature is checked is bounded across every route at once, not per route.
//
// Every route publishes through the rename publisher, which costs the Slack route nothing: a pair
// names a GitHub repository, and a subject that is not `notifications.github.<owner>.<name>.…`
// names none, so the Slack route publishes each envelope once, on its own subject.
func webhookRoutes(cfg *webhook.WebhookConfig, refused, ciLane *metrics.Counter, opts ...webhook.HandlerOption) []webhookRoute {
	bodies := bodybudget.NewBodyBudget(cfg.BodyBudget, refused)
	var routes []webhookRoute
	if github := cfg.GitHub; github != nil {
		routes = append(routes, webhookRoute{"/webhook/github", func(publisher webhook.Publisher, lane webhook.CILane, ciStore *cistore.Store, mergeState webhook.MergeStateObserver) http.Handler {
			return webhook.GitHubHandler(github.Secret, github.MentionTrigger, github.VerdictAppID, publisher, ciStore, bodies,
				webhook.WithCILane(lane, ciLane), webhook.WithCICopies(github.CICopies), webhook.WithStatusApp(github.MergeWindowAppID),
				webhook.WithMergeState(mergeState),
				webhook.WithBodies(github.Bodies))
		}})
	}
	if slack := cfg.Slack; slack != nil {
		routes = append(routes, webhookRoute{"/webhook/slack", func(publisher webhook.Publisher, _ webhook.CILane, _ *cistore.Store, _ webhook.MergeStateObserver) http.Handler {
			return webhook.SlackHandler(slack.Secret, publisher, bodies, opts...)
		}})
	}
	return routes
}

// ciCopiesLine is the start-up line of the GitHub route's copies of CI deliveries on GitHub's lane
// (CICopies, webhook.WithCICopies), with its attributes. With the copies on it names the one App
// whose webhook's statuses are copied, as status_app_id (MergeWindowAppID, webhook.WithStatusApp),
// or says that no status is copied, since that App is unset.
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

// newHTTPServer is the listener's HTTP server over handler. Every route reads its header within
// ReadHeaderTimeout, 10 s, and its body within readTimeout from the request's start (main passes
// 10 s, or storeRequestWait in a test build that set storeRequestWaitBuild; slowbody_test.go passes
// a short one, a value no verdict reads), and writes its answer within WriteTimeout, 10 s from the
// end of the header in production and in a short-budget test build. A test build that set
// storeRequestWaitBuild gives the header read and the answer's write that wait instead
// (storeRequestWaitOr), and one whose route budget is above production (heldWindowsListenerBinary,
// the alone rigs) scales the write's bound up with it (sendRequestBound), whichever is longer, so
// the HTTP server ends no request a row needs answered before that build's longer route budget and
// bounds end; IdleTimeout is listenerIdleTimeout. The GitHub webhook route alone moves its own
// connection's deadlines (webhook.GitHubHandler), since a large delivery's body can take longer than
// that to arrive; every other route keeps these.
func newHTTPServer(handler http.Handler, readTimeout time.Duration) *http.Server {
	return &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: storeRequestWaitOr(10 * time.Second),
		ReadTimeout:       readTimeout,
		WriteTimeout:      max(storeRequestWaitOr(10*time.Second), sendRequestBound(10*time.Second)),
		IdleTimeout:       listenerIdleTimeout,
	}
}

// listenerIdleTimeout is how long the listener keeps an idle client connection open. An internal
// Application Load Balancer keeps an idle connection to a backend for 600 seconds, a value Google
// fixes, and asks for a backend idle timeout above it ("Backend HTTP keepalive timeout",
// https://docs.cloud.google.com/load-balancing/docs/l7-internal): a listener that closes first can
// close a connection the balancer has just sent a request on, and that request fails with a 502.
// So it is 650 seconds, as Dispatch's idleTimeout is for the same balancer.
const listenerIdleTimeout = 650 * time.Second

// openWebhooks builds the webhook routes over the publisher they publish through, the CI lane
// (nil while ENVOY_CI_LANE is unset), the CI store and the merge-state observer (both nil without
// the GitHub route), and opens the webhook gate onto them. A webhook waits on nothing else, not
// even the interest and session caches /v1 waits on, nor the merge-state store, and GitHub does
// not redeliver a delivery refused while they warm.
func openWebhooks(gate *startingGate, hooks []webhookRoute, publisher webhook.Publisher, lane webhook.CILane, ciStore *cistore.Store, mergeState webhook.MergeStateObserver) {
	routes := http.NewServeMux()
	for _, hook := range hooks {
		routes.Handle(hook.path, hook.handler(publisher, lane, ciStore, mergeState))
	}
	gate.open(routes)
}

// openV1Routes builds the /v1 routes over the stores, opens the /v1 gate onto them and publishes
// the stores to served, which the list gauges read (registerListGauges). No /v1 handler reads the
// durable consumer, so /v1 opens before the durable binds: during a rolling deploy the bind waits
// out the task being replaced, and callers that resolve the listener's name reach both tasks
// meanwhile, so a list /v1 answers then has its sample. Publishing the dependencies that turn
// /healthz healthy waits for the bind.
func openV1Routes(gate *startingGate, ready *listenerDeps, served *atomic.Pointer[listenerDeps], machineID string, logger *logging.Logger, listeningAt time.Time) {
	routes := http.NewServeMux()
	registerV1Routes(routes, ready, machineID, logger)
	gate.open(routes)
	served.Store(ready)
	logger.Info("envoy-listener /v1 open", slog.Int64("since_listening_ms", time.Since(listeningAt).Milliseconds()))
}

// listenerInstance names this process among the listeners that run for one machine id: the
// ENVOY_INSTANCE_ID environment variable when it is set, else the host name, which in Kubernetes is
// the pod's name.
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

// listenerStreamOptions are the options envoy-listener starts the stream with
// (bus.ConnectOwningStream): the deployment's replica count and byte limit, from cfg, and the
// buckets the listener opens at that count (bus.ListenerBuckets: store.Open's interest and role
// buckets, session.OpenSessionRegistry's and cistore.Open's, the list its NATS grant is built
// from), which the client's keeper raises back to it when a concurrent start or an operator
// lowered one (bus.WithKeptBuckets). The CI bucket is named even on a listener with no GitHub
// route, which opens none: the keeper skips a bucket that does not exist. main and the tests that
// start the listener's stream both take them from here.
//
// Each connection the client makes declares itself lost two to three seconds after the hub stops
// answering it (bus.WithSilentCutDetection). A hub whose packets stop closes nothing. On nats.go's
// default pings (one every two minutes, two outstanding) the connection reads connected for four
// to six minutes, and the reconnect that finds a hub which answers starts only once it reads lost.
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

// promptReconnectBuild and silentCutPingIntervalBuild are a test build's switches for the
// listener's own NATS clients, set with -ldflags (-X main.promptReconnectBuild=1,
// -X main.silentCutPingIntervalBuild=250ms; test_build_test.go builds those binaries), as
// relaySocketCheckBuild is set. They are empty in every other build, whose clients keep the bus's
// own waits. promptReconnectBuild=1 gives every client the listener dials bus.WithPromptReconnect
// (listenerDialOptions), so a test that restarts its NATS server finds the listener back within
// milliseconds rather than on nats.go's next 1 s ReconnectWait.
// silentCutPingIntervalBuild sets the interval between pings for every client that detects
// silent cuts (bus.WithSilentCutPingInterval).
var (
	promptReconnectBuild       string
	silentCutPingIntervalBuild string
)

// listenerDialOptions returns bus.WithPromptReconnect where promptReconnectBuild is
// 1. A build that set it to anything else is a broken build, and stops.
// It also returns bus.WithSilentCutPingInterval where the build sets that interval, and
// bus.WithRequestWait where the build's route budget is above production
// (listenerRequestWaitOptions). main hands them to every bus client the listener connects: the
// main client, the role lane and the session-consumer connection through its start
// (natsStart.extra), and an edge listener's relay-socket client.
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

// reportsPublishBusCalls is whether this binary logs each topic publish's bus call as it starts
// and, where it fails, with its error: only a test build that reconnects promptly
// (promptReconnectBuild=1, the binaries test_build_test.go builds) does, so a reconnect row can
// cancel its caller while the call waits for the bus and read whether the call ended by that
// cancel or by the route's own deadline (TestAWriteThroughANATSReconnectWaitsOrFailsByName). No
// other build writes these lines.
func reportsPublishBusCalls() bool { return promptReconnectBuild == "1" }

// listenerSilentCutPingInterval is the test-build ping interval, or zero to keep the bus default.
var listenerSilentCutPingInterval = listenerBuildDuration("silentCutPingIntervalBuild", silentCutPingIntervalBuild, 0)

// copiedBucketNoGrantBackoffBuild shortens the wait in the test binary that waits for a grant.
var copiedBucketNoGrantBackoffBuild string

var listenerCopiedBucketNoGrantBackoff = listenerBuildDuration("copiedBucketNoGrantBackoffBuild", copiedBucketNoGrantBackoffBuild, bus.CopiedBucketNoGrantBackoff)

// selfHealthIntervalBuild shortens only the monitor tick in a test listener. An unset value keeps
// the production interval; the process test waits for completed probes rather than a wall span.
var selfHealthIntervalBuild string

var listenerSelfHealthInterval = listenerBuildDuration("selfHealthIntervalBuild", selfHealthIntervalBuild, 30*time.Second)

// sessionScanIdleBuild and sessionRereadDelayBuild are a test build's scan idle timeout of the
// session registry's reads, and its wait before it reads the bucket again after a read that timed
// out, as time.ParseDuration reads them. The listener that e2e-refill.sh's interrupt(stop) phase
// starts (listener_test_quick_reread) sets them with -ldflags "-X main.sessionScanIdleBuild=2s
// -X main.sessionRereadDelayBuild=500ms", so the read that phase stops ends as timed out after 2 s
// rather than 10 s, and the read again begins 500 ms later rather than 5 s. Both are empty in every
// other build, which keeps kvwatch's defaults.
var (
	sessionScanIdleBuild    string
	sessionRereadDelayBuild string
)

// listenerSessionScanIdle and listenerSessionRereadDelay are those build variables when a build set
// them, and zero otherwise, which keeps the session registry's defaults
// (session.WithSessionScanIdleTimeout, session.WithSessionRereadDelay).
var (
	listenerSessionScanIdle    = listenerBuildDuration("sessionScanIdleBuild", sessionScanIdleBuild, 0)
	listenerSessionRereadDelay = listenerBuildDuration("sessionRereadDelayBuild", sessionRereadDelayBuild, 0)
)

// ciSummaryTick is the CI summary loop's tick (Phase 6b2): the loop runs a pass only on such a
// tick by which a cached record changed or fell due.
const ciSummaryTick = time.Second

// ciSummaryTickBuild is a test build's CI summary tick, as time.ParseDuration reads it, which a
// test that runs the listener's binary sets with -ldflags "-X main.ciSummaryTickBuild=10ms"
// (every test build takes it, promptListenerBuildFlags), so a record that is due as the listener
// starts settles within milliseconds of the loop's start rather than on its first one-second tick;
// no verdict reads the shortened value, and each row waits for the settlement it reads on the
// stream. It is empty in every other build, which keeps ciSummaryTick.
var ciSummaryTickBuild string

// listenerCISummaryTick is ciSummaryTickBuild when a build set it, and ciSummaryTick otherwise. A
// build that set it to no positive duration stops at package init.
var listenerCISummaryTick = listenerBuildDuration("ciSummaryTickBuild", ciSummaryTickBuild, ciSummaryTick)

// eventMarkIntervalBuild is a test build's interval between the event Log's marks
// (eventline.MarkEvery), as time.ParseDuration reads it, which a test that runs the listener's
// binary sets with -ldflags "-X main.eventMarkIntervalBuild=<d>" so marks fall within its run. It
// is empty in every other build, which keeps eventline's interval.
var eventMarkIntervalBuild string

// eventQueueLengthBuild is a test build's count of entries the event Log's queue holds
// (eventline.QueueLength), which a test that runs the listener's binary sets with -ldflags
// "-X main.eventQueueLengthBuild=<n>" so that a few lines and records fill it. It is empty in every
// other build, which keeps eventline's length.
var eventQueueLengthBuild string

// listenerEventLineOptions is how main starts the process's event Log: its first mark awaits the
// listener's count of the roles it holds (eventline.RegisterRolesHeld), it marks every
// eventMarkIntervalBuild, and its queue holds eventQueueLengthBuild entries, each where a build
// set it. A value that is no positive duration or no positive count stops the binary.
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

// eventLinesHeldBuild is a test build's hold of the event Log's writer, which a test that runs the
// listener's binary sets with -ldflags "-X main.eventLinesHeldBuild=<mode>" (startHeldLines): the
// writer writes nothing, as for a standard error that takes nothing, while the listener's own log
// goes on. With 1 the hold begins at the Log's start and ends when the process receives SIGUSR2.
// With heldLinesOnSignal it begins at the first SIGUSR2 and ends at the next; once the writer is
// held, the listener writes eventLinesHeldLine on standard error, apart from the Log. It is empty
// in every other build, and a build that set it to anything else stops.
var eventLinesHeldBuild string

// heldLinesOnSignal is the mode of eventLinesHeldBuild whose hold a signal begins.
const heldLinesOnSignal = "signal"

// eventLinesHeldLine is the line a build whose hold a signal begins writes on standard error once
// the event Log's writer is held, so the test writes the lines it wants queued only after it.
const eventLinesHeldLine = "envoy-listener event lines held"

// startHeldLines hands the started Log, where the build holds its writer (eventLinesHeldBuild), a
// record whose write waits for SIGUSR2 and then writes nothing: at once, or at the first SIGUSR2.
func startHeldLines() {
	switch eventLinesHeldBuild {
	case "":
	case "1":
		released := make(chan os.Signal, 1)
		signal.Notify(released, syscall.SIGUSR2)
		eventline.Hand(heldLineHandler{released: released}, slog.Record{})
	case heldLinesOnSignal:
		signals := make(chan os.Signal, 1)
		signal.Notify(signals, syscall.SIGUSR2)
		go func() {
			<-signals
			eventline.Hand(heldLineHandler{released: signals, announces: true}, slog.Record{})
		}()
	default:
		panic("main.eventLinesHeldBuild is " + strconv.Quote(eventLinesHeldBuild) + ", want 1 or " + heldLinesOnSignal)
	}
}

// heldLineHandler is the handler of startHeldLines's record; announces writes eventLinesHeldLine
// once the writer reaches the record.
type heldLineHandler struct {
	released  <-chan os.Signal
	announces bool
}

func (heldLineHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h heldLineHandler) Handle(context.Context, slog.Record) error {
	if h.announces {
		_, _ = fmt.Fprintln(os.Stderr, eventLinesHeldLine)
	}
	<-h.released
	return nil
}

func (h heldLineHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h heldLineHandler) WithGroup(string) slog.Handler      { return h }

// heldExitsBuild is a test build's hold of the ordered stop's exit at the start of the event Log's
// last write, which a test that runs the listener's binary sets with -ldflags
// "-X main.heldExitsBuild=1" (startHeldExits): the stop writes exitHeldLine on standard error and
// waits for SIGUSR1 (holdExit), so the test reads what the process still holds open before the
// write begins, and a POST to serveErrorRoute ends /v1's Serve with an error. It is empty in every
// other build, and a build that set it to anything but 1 stops.
var heldExitsBuild string

// serveErrorRoute closes the socket /v1 is served on, in a build that holds its exits, so Serve
// returns that close's error, as for a socket that fails.
const serveErrorRoute = "/test/serve-error"

// exitHeldLine is the line a build that holds its exit writes on standard error at the hold.
const exitHeldLine = "envoy-listener exit held"

// exitReleases takes the SIGUSR1 that releases a held exit; nil in a build that holds none.
var exitReleases chan os.Signal

// startHeldExits takes SIGUSR1 from the Log's start on, where the build holds its exits
// (heldExitsBuild).
func startHeldExits() {
	switch heldExitsBuild {
	case "":
	case "1":
		exitReleases = make(chan os.Signal, 1)
		signal.Notify(exitReleases, syscall.SIGUSR1)
	default:
		panic("main.heldExitsBuild is " + strconv.Quote(heldExitsBuild) + ", want 1")
	}
}

// handleServeError serves serveErrorRoute on mux, closing ln, in a build that holds its exits.
func handleServeError(mux *http.ServeMux, ln net.Listener) {
	if exitReleases == nil {
		return
	}
	mux.HandleFunc(http.MethodPost+" "+serveErrorRoute, func(w http.ResponseWriter, _ *http.Request) {
		_ = ln.Close()
		w.WriteHeader(http.StatusNoContent)
	})
}

// holdExit holds the ordered stop's exit, in a build that holds it, until SIGUSR1.
func holdExit() {
	if exitReleases == nil {
		return
	}
	_, _ = fmt.Fprintln(os.Stderr, exitHeldLine)
	<-exitReleases
}

// listenerBuildDuration is value, a build variable named name, as time.ParseDuration reads it, or
// fallback when the build left it empty. A value that is no positive duration stops the binary.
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

// registerListGauges registers the gauges that count the lists /v1 answers: envoy_active_sessions
// counts listedSessions, the listing GET /v1/sessions answers, and envoy_active_interests and
// envoy_stopped_interests count the rows without and with the stopped mark in the interest copy
// GET /v1/interests/ answers. served is the pointer openV1Routes publishes. Before /v1 opens, and
// while a list would answer the refilling 503, a gauge writes no sample: a count of a copy that
// cannot be served is no count of the live sessions, and a missing sample is not read as zero.
// A complete empty copy reads zero, as does a complete interest copy with no rows of the kind
// a gauge counts.
//
// Beside them it registers the three gauges of the role claim copy's repair, which report what
// /healthz's "role_claim_repair" reports (store.Registry.RoleClaimRepair), so an alert reads the
// copy's freshness without a person: envoy_role_claim_repair_completed_timestamp_seconds, the Unix
// time the role claim watcher's last whole read of the role bucket completed, whose age past
// store.RoleClaimRepairBound is the late repair /healthz reports degraded, and
// envoy_role_claim_repair_put_back and envoy_role_claim_repair_took_out, what that read put back
// into the copy and took out of it. Each writes no sample before /v1 opens or before the first
// read completes: a time of zero would read as a repair late by decades, and a count of zero as a
// read that found the copy right. After that each always has one, the copy's view serving or not,
// since a stale timestamp is what the alert is for.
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

// inactiveThresholdFor is the threshold the server removes an idle session consumer after, as
// this deployment's own windows derive it (bus.InactiveThresholdFor): main reads it before it
// opens the session-consumer connection and gives it to that connection, so every consumer the
// listener creates carries it (connectSessionDelivery, bus.ConnectSessionConsumers's
// inactiveThreshold).
//
// It must stand above the sweep's worst bound - the session's record leaves the bucket, and
// within one sweep interval its consumer's delete: the reaper's own with the record, the next
// interval's retry by name of a delete that failed, or the pass the record's lapse arms - because
// a consumer the server removes first takes the session's position with it: the resume floor is
// recorded by the listener's own delete and by nothing else, so a session whose consumer the
// server removed is created again at the stream's end and loses every message stored while it
// was away.
//
// The record's life is the longer of the gone horizon and the bucket's maximum age, since
// either can be what drops the record: the reaper deletes it a pass after the horizon, and the
// bucket itself drops it at that age.
func inactiveThresholdFor(sessions *session.SessionRegistry, reapInterval, sweepInterval time.Duration) time.Duration {
	_, goneHorizon := sessions.Windows()
	return bus.InactiveThresholdFor(max(goneHorizon, sessions.TTL()), reapInterval, sweepInterval)
}

// processStart is when this process started, as near as the program can read it: Go initialises
// package variables before main runs. /metrics serves it as envoy_listener_start_time_seconds, and
// the listener logs it beside its old-form counter (startLegacySubjectsLog), so a reader of two
// readings of one counter can tell a counter a restart reset from one that did not move
// (packages/envoy/scripts/legacy-subjects-gate.sh compares envoy_listener_legacy_subjects_total
// across two readings 72 hours apart, and a listener outside a cluster has no pod to show it).
var processStart = time.Now()

// main runs the listener, whose start on NATS waits out a refusal of its credential for up to
// listenerCredentialWait (newNATSStart, Phase 5;
// TestTheProductionStartWaitsTheBoundAndNoOtherCallerWaits reads its start in the source).
func main() {
	instance, err := listenerInstance()
	if err != nil {
		log.Fatal(err)
	}
	lines := eventline.Start(eventline.Listener, instance, listenerEventLineOptions()...)
	startHeldLines()
	startHeldExits()
	// The binary's one command besides serving, read off its first argument before anything of
	// the listener's own start but its Log, config.Load included: envoy-listener
	// raise-holder-epochs (runRaiseHolderEpochs). It connects to NATS, so its JetStream answers
	// queue their lines in this Log, which the Log's writer takes while the raise runs; it exits
	// through exitListener, which writes nothing still queued. The Log awaits a count of roles held
	// the raise never registers, so it writes no mark: a listener's mark carries the roles its copy
	// of the claims holds, and the raise keeps no copy.
	if len(os.Args) > 1 && os.Args[1] == raiseHolderEpochsCommand {
		exitListener(runRaiseHolderEpochs(os.Args[2:], os.Stdout, os.Stderr))
	}
	// Go's default logger, which carries internal/bus's lines and the webhooks' plain ones, gets no
	// instance prefix: the deployed CloudWatch text filters (infra/aws/rendering/metricfilters.go)
	// match fields by position after the date and time, and a word there would stop three alarms.
	// The bus's lifecycle lines name the instance in their client name (`envoy-listener <instance>`).

	// Validate promptReconnectBuild before loading configuration. The duration overrides
	// are already parsed at package initialization.
	dialOptions := listenerDialOptions()

	// Phase 1: Load config (synchronous, fast). With ENVOY_LISTEN_FD, Load inspects the inherited
	// socket and takes its address as cfg's, so the API auth fence below judges the address that
	// serves; Phase 2 adopts it.
	cfg, err := config.Load(9020)
	if err != nil {
		fatalListener(err)
	}
	// An edge listener admits a broker token alone, so it refuses to start beside any other
	// credential, beside Dispatch's principal, beside webhooks, and without the broker-token
	// settings (validateEdgeMode), before any of them is read below.
	if err := validateEdgeMode(cfg.EdgeProjects, os.Environ()); err != nil {
		fatalListener(err)
	}
	logger := logging.New(cfg.MachineID, logging.WithInstance(instance))
	// The process's one lifetime is its Log's: the census records take their lifetime id and start
	// from its stamp, as every line does, and their record sequence numbers from this identity,
	// apart from the lines' sequence, with the process-record ticker started here, at the process's
	// start (census_records.go); the relay log names the same lifetime as every record's process id
	// (newRelayLog), so two processes of one machine id write two.
	process := metrics.NewProcessIdentityOf(lines.LifetimeID(), lines.LifetimeStart())
	records := newCensusRecords(logger, process, instance, listenerCensusProcessRecordInterval())
	// The first lines of the log belong to the settings a deployment still carries and this
	// listener does not read, before it does any other work, so an operator reading from the top
	// meets them.
	warnIgnoredEnv(logger, "ENVOY_HOST_BRIDGE", "the listener no longer pushes a message to a session's serve port, so it opens no connection this would address")
	warnIgnoredEnv(logger, "ENVOY_SUBSCRIBE_ALL_TOPICS", "the listener no longer holds a live topics subscription, so there is no such subscription to turn on")
	// Before any NATS connect, so a listener the writer hold refuses still names its mode. The line
	// also carries ENVOY_STREAMS_OPERATOR_MADE as it was set, null when unset, which the cutover's
	// mode check reads beside the naming mode.
	streamsOperatorMade := slog.Any("streams_operator_made", nil)
	if value, set := os.LookupEnv("ENVOY_STREAMS_OPERATOR_MADE"); set {
		streamsOperatorMade = slog.String("streams_operator_made", value)
	}
	logger.Info("session consumer naming mode", slog.String("consumer_names", string(cfg.ConsumerNames)), streamsOperatorMade)
	// The observation build, which only tests build, reads its settings and serves its control
	// server here, before the start reaches any of its barriers; every other build refuses those
	// settings, naming each (observation_hooks.go).
	if err := startObservation(os.LookupEnv, logger); err != nil {
		fatalListener(err)
	}
	keepRoleWithoutSourceSession := os.Getenv("ENVOY_KEEP_ROLE_WITHOUT_SOURCE_SESSION") == "1"
	logger.Info("listener role publish compatibility", slog.Bool("keep_role_without_source_session", keepRoleWithoutSourceSession))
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
	// Dispatch's own principal is read beside the bearers it is proved by, so a value no
	// credential this listener takes could prove refuses the start.
	dispatchPrincipal, err := resolveListenerDispatchPrincipal(os.Getenv, oidcIssuer, oidcAccounts, googleAccounts)
	if err != nil {
		fatalListener(err)
	}
	// Neither issuer is read here. Each verifier reads its issuer's discovery document in the
	// background from now on (oidc.LazyVerifier.Run: at once, then again 5 to 30 s after each
	// failure, logging a failure at most once a minute) and when a token needs it, the request
	// waiting for it and then for the key set within identityBudget. So a listener started while
	// the cluster's issuer or Google's cannot be read serves everything that does not need that
	// issuer, the shared token,
	// an open /v1, /healthz, /metrics and the webhooks, and answers a token of that issuer 503
	// until it is read (refuseIdentityToken); /healthz's oidc and google fields and the
	// envoy_listener_oidc_issuer_discovered gauge report which issuers it has read
	// (issuer_health.go). A start that read them first exited when either read failed, and a
	// listener of one replica restarted during either outage then served nobody. Each Run ends
	// once its issuer is read; while it is not, it runs until the process ends, holding nothing
	// a shutdown has to stop.
	var apiVerifier *oidc.LazyVerifier
	if oidcIssuer != "" {
		apiVerifier = oidc.NewLazyVerifier(oidcIssuer, oidcAudience, listenerDiscoveryOptions...)
		go apiVerifier.Run(context.Background())
	}
	// A Google identity token's issuer is Google itself, so only its audience is a setting.
	var googleCallers *googleIdentities
	if googleAudience != "" {
		googleVerifier := oidc.NewLazyVerifier(oidc.GoogleIssuer, googleAudience, listenerDiscoveryOptions...)
		go googleVerifier.Run(context.Background())
		googleCallers = &googleIdentities{audience: googleAudience, verifier: googleVerifier, accounts: googleAccounts}
	}
	// The broker-token settings are read here, beside the bearers' own, so a
	// half-configured one refuses the start before anything is bound. Its verifier is built
	// later, once JetStream is open: the spent-proof bucket it records a proof in lives there
	// (brokerTokens.open).
	brokerConfig, err := resolveListenerBrokerConfig(os.Getenv)
	if err != nil {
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
	logger.Info("listener role marks: " + describeListenerDispatchPrincipal(dispatchPrincipal))
	// The operator's limit on the messages each agent session sends, read beside the API auth
	// settings so a value it refuses stops the start before the listener connects to NATS, and
	// stated in one line either way (sender_limit.go).
	senderMessageLimit, err := parseSenderLimit(os.Getenv)
	if err != nil {
		fatalListener(err)
	}
	logger.Info(describeSenderLimit(senderMessageLimit))

	// Load webhook config (fast — env var reads only).
	webhookCfg, err := webhook.LoadWebhookConfig()
	if err != nil {
		fatalListener(err)
	}
	logger.Info(webhook.DescribeBodyBudget(webhookCfg.BodyBudget))
	// The renames a deployment configures belong beside the other settings lines: an operator who
	// reads from the top sees from them alone whether ENVOY_GITHUB_REPOSITORY_RENAMES took, and a
	// value that configures none logs nothing, as every other repository's publishing is unchanged.
	// The line names the subject prefix each pair's copies go out on, not the pair alone, because
	// the former name is written into the subject as the value spells it while a NATS subject is
	// compared with case: an operator who spelled it in a case GitHub never used reads here the
	// subject nothing subscribes to, rather than meeting the silence later (Renames.String).
	if github := webhookCfg.GitHub; github != nil && !github.RepositoryRenames.IsZero() {
		logger.Info("github repository renames: every envelope of the current repository is published a second time under the former name",
			slog.String("renames", github.RepositoryRenames.String()))
	}

	// Phase 2: Serve on the socket the listener inherited (ENVOY_LISTEN_FD) or bind its address,
	// in the main goroutine before any NATS work begins, so /healthz is reachable as soon as Serve
	// starts, whatever the NATS connection's latency.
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
	// The profile server binds beside the API port, on its host, before either port is said to
	// listen, so a port another program holds refuses the start (profile_server.go).
	profileServer, err := startProfileServer(cfg.ProfileAddress, logger)
	if err != nil {
		fatalListener(err)
	}

	// Shared state: deps stays nil until the durable consumer binds (/healthz reads it), v1Deps
	// until /v1 opens (the list gauges read it).
	var deps, v1Deps atomic.Pointer[listenerDeps]

	// Metrics registry — /metrics available during startup (like /healthz).
	met := metrics.New()
	// An edge listener (ENVOY_EDGE_PROJECTS) holds itself to its own NATS grant from its first
	// connection on (edgeGrant): every connection names its inboxes under its machine's prefix, the
	// main client reads the stream and owns none, no role lane opens, no wake report is published,
	// and its delivery handlers keep no role message and publish no exception on a lane the grant
	// leaves out. Every other listener has none (edge nil).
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
	// What a box under load does to its sessions, counted where it happens: the records the
	// session reaper took away and the messages they still had stored, the sends this listener
	// took for a session that had stopped answering, and the fan-outs it skipped for one. A box
	// whose sessions keep stalling shows as skips and unresponsive sends long before a record
	// reaches the horizon.
	sessionsReaped := met.NewCounter("envoy_sessions_reaped_total", "Session records deleted at the gone horizon with no clean stop")
	sessionStoredAfterLastSeen := met.NewCounter("envoy_session_messages_stored_after_last_seen_total", "Messages the stream held for a reaped session, stored after its last registration; not a count of unread messages, since the listener keeps no read receipt")
	sendsToUnresponsive := met.NewCounter("envoy_sends_unresponsive_total", "Sends accepted and stored for a recipient past the live window")
	// Each refused registration by its cause, written at 0 for every cause from the start, the
	// sessions a relay found without their consumer with each recreation of one, by reason, and
	// what each delivery to a session came to (delivery_outcomes.go).
	deliverySeries := newListenerDeliverySeries(met)
	registrationRefusals := deliverySeries.refusals
	legacySubjects := met.NewCounter(legacySubjectsMetric, "Names a caller gave in their old form, without the project the rename put into them, by kind: an interest a registration named, a role a claim named, a role a publish, the role lane or a holder lookup named (role_read)")
	// The bucket writes the interest reaper and the known-session sweep send, each counted as it is
	// sent: store.Open and session.OpenKnownSessions below count them (productionCheckCounters).
	checkCounters := newProductionCheckCounters(met)
	// The start-time gauge names this listener's machine (ENVOY_MACHINE_ID) in its one label, so a
	// reader holds the page it read to the machine it meant to read: legacy-subjects-gate.sh takes
	// an outside listener's machine from the operator's --listener <machine>=<url>, and a URL
	// serving another listener would otherwise answer for it.
	startSample := []metrics.GaugeSample{{Labels: [][2]string{{"machine", cfg.MachineID}}, Value: processStart.Unix()}}
	met.NewGaugeSetFunc(startTimeMetric, "When this listener process started, in Unix seconds, under its machine: every counter on this page counts from that moment", func() []metrics.GaugeSample { return startSample })
	fanoutUnresponsiveSkips := met.NewCounter("envoy_fanout_unresponsive_skipped_total", "Topic deliveries to a session past the live window that were not made: a push not sent, or an ad-hoc topic send's receipt not waited for; the message is stored for the session either way")
	// The wake reports of no project this listener knows, each series declared at 0 from the
	// start (newWakesWithoutProjectCounter), counted by the routes and the delivery paths alike.
	wakesWithoutProject := newWakesWithoutProjectCounter(met)
	// The kept role lanes' outcomes, none labelled by role: a deployment sees unboundedly many
	// role tokens, and each would be a series of its own for the process's life.
	roleKeptExpired := met.NewCounter("envoy_role_kept_expired_total", "Kept role copies a walk dropped at the end of their keep window, whether or not a session held the role, by who kept them (kept_by: listener, Dispatch's delivery of a post through the publish route and a Legion daemon's copy kept for its keep time among them, dispatch_outbox, or dispatch_keep_for for a copy Dispatch asked a keep time for) and whether the keep window had ended more than an hour before the drop with no walk's claim on the copy (stale)")
	roleKeptExpiredUnaccounted := met.NewCounter("envoy_role_kept_expired_unaccounted_total", "Kept role copies with no sender session and no notice to Dispatch, each logged at ERROR when the walk drops it at the end of its hour, for a refused delivery mode, or at a terminal key conflict")
	roleDeadLetters := met.NewCounter("envoy_role_dead_letters_total", "Dead letters sent to the sender session of a kept role copy a walk dropped, by result: stored, or refused for good and not sent again")
	roleReceipts := met.NewCounter("envoy_role_receipts_total", "Receipts sent to the sender session of a role message, a Legion daemon's under its own session, once the holder's session answered the frame done to its relay, by result: stored, refused for good and not sent again, or not_stored at the frame's twentieth delivery")
	roleKeptExpiryNotices := met.NewCounter("envoy_role_kept_expiry_notices_total", "Expiry notices sent to Dispatch for a kept role copy Dispatch answers for (an outbox copy, a copy of its delivery of a post, or a copy kept for a time Dispatch asked; never a Legion daemon's copy) that a walk dropped at the end of its keep window, for a refused delivery mode, or at a terminal key conflict; by result: stored, or refused for good and not sent again")
	roleKeptUndecodable := met.NewCounter("envoy_role_kept_undecodable_total", "Kept role copies a walk ended because no read can decode them")
	roleKeptSweepWalked := met.NewCounter("envoy_role_kept_sweep_walked_total", "Kept role copies the kept-role sweep's walks read, one stream read each, from where the last completed pass left off through the newest kept copy at walk start")
	roleKeptSweepPasses := met.NewCounter("envoy_role_kept_sweep_passes_total", "Completed passes of the kept-role sweep: one for each pass whose bounded walk read to its end and whose context did not end, the passes that move where the next walk starts and set envoy_role_kept_sweep_hold_age_seconds. A pass whose walk failed or whose context ended counts none, though the copies its walk read count on envoy_role_kept_sweep_walked_total, so a completed pass can be told from a walk that only read copies")
	roleKeptSweepHoldAge := met.NewGauge("envoy_role_kept_sweep_hold_age_seconds", "Age in seconds, by the listener's clock, of the kept role copy the kept-role sweep's next walk starts at because a role's lane holds it unfinished (copies past its cursor, or a head read that did not answer); 0 when no copy holds the walk. Set by each completed pass")
	deliveryDuration := met.NewHistogram("envoy_delivery_duration_seconds", "Duration of message delivery attempts", metrics.DefaultBuckets)
	// The CI summary loop runs only beside the GitHub webhook route (Phase 6b2), so only a listener
	// that mounts it carries the gauge the loop sets.
	var ciLegacyHeld *metrics.Gauge
	if webhookCfg.GitHub != nil {
		ciLegacyHeld = met.NewGauge("envoy_ci_legacy_records_held", "CI records a head-gated listener left unsettled that the summary loop's last pass held back")
	}
	registerListGauges(met, &v1Deps)
	// The copied buckets this listener last found missing (missing_buckets.go), which /healthz
	// names and this gauge counts: no listener creates one, so it stays above 0 until
	// `envoy-infra buckets create` makes the bucket.
	missing := &missingBuckets{}
	met.NewGaugeFunc("envoy_kv_buckets_missing", "Copied KV buckets the listener last found missing; no listener creates one", func() int64 { return int64(missing.count()) })

	// Phase 3: Build HTTP mux.
	mux := http.NewServeMux()

	// /metrics is always reachable — NOT gated by readiness.
	mux.Handle("/metrics", met.Handler())

	// /healthz and /livez are always reachable, before NATS setup as well as after it. start is the
	// listener's start on NATS (Phase 5): /healthz answers 503 naming the last refusal of the
	// credential while the start waits it out, and /livez answers 204 throughout. Before the durable
	// binds /healthz reads the selection bucket's sentinel through startingClient, once that client
	// connects, except while the start waits for a required copied bucket, when it answers 503
	// "waiting" and reads no sentinel.
	var startingClient atomic.Pointer[bus.Client]
	start := newNATSStart(listenerCredentialWait)
	// The main client, role lane and session consumers all take these options through start.
	start.extra = dialOptions
	registerProbeRoutes(mux, &deps, missing, &startingClient, start, func(health *listenerwire.Health) { issuerHealthFields(apiAuthConfig, health) })

	// GaugeFunc for consumer pending — queries NATS at scrape time

	// The webhook and /v1 routes answer 503 "service starting" until their dependencies are open
	// (the two /v1 list reads the refilling answer, startingGate), each behind its own gate: the
	// webhooks once NATS and, for the GitHub route, the CI store are (Phase 5), /v1 once the
	// interest and session caches are too (Phase 6). Neither waits for the durable consumer, which
	// only /healthz reads. The webhook paths reach their gate bare. /v1 reaches its gate through
	// v1API, which answers the closed gate before apiAuth judges any credential, so a starting
	// listener spends no request's DPoP proof.
	webhookGate, v1Gate := newStartingGate("webhook", logger), newStartingGate("v1", logger)
	hooks := webhookRoutes(webhookCfg,
		met.NewCounter(webhookBodyRefusedMetric, "Webhook deliveries answered 503 because their body found no room in the listener's webhook body budget within the route's room wait, by route path"),
		met.NewCounter(webhookCILaneMetric, "GitHub workflow_job and workflow_run deliveries the webhook route took with ENVOY_CI_LANE on, by event, action and result: stored, duplicate or marker (stored on ENVOY_CI_EVENTS, answered 2xx), refused (a delivery id that is no GUID, answered 422), in_process (an earlier publish of the delivery stores it, answered 503) or failed (the stream confirmed no copy, answered 503; after a lost acknowledgement it may hold one)"))
	for _, hook := range hooks {
		mux.Handle(hook.path, webhookGate)
	}
	// Serve /v1/* on the listener port for local plugin registration.
	apiAuthConfig.requests = newListenerRequests(met)
	apiAuthConfig.proxyRefusals = newProxyRefusals(met)
	apiAuthConfig.directRefusals = newDirectRefusals(met)
	registerIssuerGauge(met, apiAuthConfig)
	apiAuthConfig.route = v1Gate.route
	// The /v1 gate and the auth middleware count the registrations they refuse, as the
	// registration route counts its own (listenerDeps.registrationRefusals, below).
	v1Gate.refusals, apiAuthConfig.refusals = registrationRefusals, registrationRefusals
	v1Handler := v1API(apiAuthConfig, v1Gate)
	mux.Handle("/v1", v1Handler)
	mux.Handle("/v1/", v1Handler)
	// /readyz says whether /v1 can serve: it is the path a load balancer's health check reads (the
	// edge's), so a starting pod takes no request before its /v1 can serve one, and a pod whose bus
	// is down takes none until it is back (readyzHandler). /healthz stays as it is for the probes
	// that read it.
	mux.HandleFunc("/readyz", readyzHandler(v1Gate, &v1Deps))
	handleServeError(mux, ln)

	// Phase 4: Both ports share the same server, routes, auth and shutdown.
	server := newHTTPServer(mux, storeRequestWaitOr(10*time.Second))
	fatal := make(chan error, 2)
	serve := func(listener net.Listener) {
		if err := server.Serve(listener); err != http.ErrServerClosed {
			fatal <- err
		}
	}
	go serve(ln)
	listeningAt := time.Now()
	// The address ln is bound to, whether inherited or bound here, so the line names the port a
	// kernel chose (PORT=0 or a socket a harness opened on port 0).
	logger.Info("envoy-listener listening", slog.String("addr", ln.Addr().String()))
	if proxyListener != nil {
		go serve(proxyListener)
		logger.Info("envoy-listener PROXY listening", slog.String("addr", proxyListener.Addr().String()))
	}

	// Phase 5: Connect to NATS (main goroutine — fatalListener is safe here). The shared listener
	// owns ENVOY_NOTIFICATIONS: its client ensures the stream on this
	// connect and after every reconnect, at the deployment's replica count and byte limit
	// (listenerStreamOptions), and leaves as it is a stream that a newer build stamped with a
	// higher generation (bus.ConnectOwningStream). The start waits out a refusal of its credential,
	// at the connect or at the stream's reconcile, for up to listenerCredentialWait (start), as a
	// hub that has yet to reload a new nkey refuses it: /livez answers 204 meanwhile and /healthz
	// 503 naming the refusal. An edge listener owns no stream: its start reads it in place of the
	// reconcile and waits out a refusal of the connect or of that read alike, and ends here at once
	// when the server has no stream (connectListenerBus).
	//
	// A start that fails ends the process (openListenerBus) with a line that names the step,
	// because this step and the two below it are the whole of the start-up between the listening
	// line and "webhooks open", and each one can end it with a bare error: a reader of a log that
	// holds only "context deadline exceeded" cannot tell which step timed out. The line keeps the
	// words it had before it named the credential, which a reader matches (the natslive edge test
	// reads "connect to NATS and reconcile the ... stream: "), and names the credential the hub
	// refused, an nkey user by its public key, which is what an operator looks for in the hub's
	// authorization (startFailureLine). main hands the step the log package's logger and
	// exitListener, so the line is the last the start writes, and the process exits 1 after it at
	// once.
	client, _ := openListenerBus(cfg, edge, instance, start, log.Default(), os.LookupEnv, exitListener)
	startingClient.Store(client)
	// starting is the context the bucket opens below run under, and it is context.Background() on
	// purpose: do not replace it with a context a signal ends. The opens wait on the cluster until
	// it answers them (a bucket's create, a raise's copies, a member applying a create, a stream's
	// leader: bus.EnsureKeyValue), and what bounds each bus.EnsureKeyValue call is the start's hang
	// guard (bus.WithStartHangGuard, natsStart.options): bus's startHangGuard, 36 s, in a deployed
	// build, three times the slowest wait measured under load from a raise's answer until its
	// stream had a leader and every copy was current, and storeRequestWait() in a test build that
	// sets storeRequestWaitBuild. Once it passes, the start fails naming the wait. A signal needs
	// no context here: this process installs no handler for SIGTERM or SIGINT until
	// signal.NotifyContext makes stopping below, so until then the signal's default action ends the
	// process at once, wherever the start is. Making stopping here instead would change that for
	// the whole start, the NATS connect and the cache warm-ups included, into an ordered shutdown of
	// a start not yet serving.
	starting := context.Background()
	// The spent-proof bucket, before anything of /v1 can be served. Every listener opens it,
	// whether or not it takes broker tokens, so an edge listener, whose grant creates no bucket,
	// finds the one a full listener of this build made; a listener configured to take broker
	// access tokens on a bus that cannot open it refuses to start, naming the setting, rather than
	// recording spent proofs where its own replicas cannot see them (brokerTokens.open).
	if err := brokerTokenAuth.open(starting, client.Conn, cfg.NATSReplicas, withSpentProofRequestWait(storeRequestWait()), withProofsGivenBack(len(trustedProxies) > 0)); err != nil {
		fatalListener(fmt.Sprintf("open the spent-proof bucket: %v", err))
	}
	consumer := bus.ListenerDurable(cfg.MachineID)
	// The durable is checked here, before the cache warm-ups below (up to 30 s each), so a refused
	// one ends the start within the NATS connect. No retry can bind it, and while this listener
	// starts, /healthz answers 200 "starting", so a rolling deploy waiting on it would take the task
	// for healthy and stop the one it replaces. Nothing serves yet, so the start ends at once. A
	// read the grant refuses ends it the same way (durableRefused); a lookup that fails otherwise
	// is left to the bind, which retries it. The check is no attempt of the bind, so the holder it
	// may find is no evidence of the bind's (bindAcquisition): the bind's own reads judge that.
	if _, err := listenerDurable(starting, client, consumer, nil); durableRefused(err) {
		logger.Error(durableRefusedLine, slog.String("error", err.Error()))
		client.Conn.Close()
		exitListener(1)
	} else if err != nil {
		logger.Warn("durable consumer check failed; the subscribe retries it", slog.String("consumer", consumer), slog.String("error", err.Error()))
	}
	// The copied buckets, before any store opens: no listener creates one (missing_buckets.go), so
	// a start that finds one missing waits here, every route behind its starting gate answering
	// 503 and /healthz naming the bucket, until the operator's `envoy-infra buckets` creates it -
	// every one but the known-session bucket (optionalCopiedBucket), which this wait does not read.
	// Each store below opens through openExisting, which waits here again for a bucket deleted
	// between this wait and its open, rather than ending the start.
	// No configuration makes the listener create one: a test or a dev rig provisions its own
	// server before it starts the listener (internal/bus/bustest, the fixturebuckets command).
	// The copied buckets this listener opens, which the start's wait and every self-health tick
	// read: the CI state bucket only beside the GitHub webhook route, whose CI store a start that
	// cannot open it ends (fatalListener below), so ciStore is set exactly when this names it.
	copied := listenerCopiedBuckets(webhookCfg.GitHub != nil)
	awaitBuckets := func() error {
		return awaitCopiedBuckets(starting, logger, client.JS(), copied, missing)
	}
	if err := awaitBuckets(); err != nil {
		fatalListener(fmt.Sprintf("await the copied KV buckets: %v", err))
	}
	// The process's start, by the server's clock: the time the server wrote on a stream info
	// answer, read after the initial copied-bucket wait and before /v1 opens, so a session
	// registered through this process has its consumer created after it. A later openExisting
	// wait does not move this boundary. A first bind that found no other process holding the
	// binding counts a relay's binding move when the session's consumer was created before it
	// (bindEvidence.countsMove). No local time stands in for the server's. Each successful bind
	// writes its record through the relay log, as the relays write theirs (nil, writing none,
	// unless ENVOY_RELAY_LOG=1).
	relayLog := newRelayLog(cfg.RelayLog, logger, process)
	bindings := &bindEvidenceHolder{log: relayLog}
	if at, err := client.StreamInfoTime(bus.Stream); err != nil {
		fatalListener(fmt.Sprintf("read the server's time at the listener's start: %v", err))
	} else {
		bindings.started(at)
	}
	// CI-summary aggregation state. Its WatchAll cache warms asynchronously like the registries
	// below; the summary loop tolerates an empty cache until it fills. It opens ahead of them, as the
	// one store the webhooks need, and after the durable check, so a refused start opens no bucket.
	//
	// Only the GitHub webhook route records checks in it, and the listeners that receive GitHub
	// webhooks publish every CI settlement, so a listener without the route opens no CI store and
	// runs no summary loop. It must not scan the bucket either: the watch delivers every record as
	// it starts (62 MB in production), and over a relayed link that burst holds up the replies the
	// stores below wait on past their 10 s deadline.
	var ciStore *cistore.Store
	var ciLane webhook.CILane
	var renames ghrename.Renames
	if webhookCfg.GitHub != nil {
		renames = webhookCfg.GitHub.RepositoryRenames
		verify, err := ciVerifySetting(os.Getenv(ciVerifyEnv))
		if err != nil {
			fatalListener(err)
		}
		if verify {
			logger.Info(ciVerifyEnv + "=on: a CI settlement is published only after Dispatch's CI reconcile has read the head from GitHub after the listener asked")
		} else {
			logger.Info(ciVerifyEnv + "=off: a CI settlement is published from the webhooks alone, with no GitHub read before it")
		}
		mergeWindowApp := webhookCfg.GitHub.MergeWindowAppID
		if mergeWindowApp != "" {
			logger.Info(webhook.MergeWindowAppEnvVar+" set: a merge-window check run of this App is the merge window's own, and takes no claim away from a head that waits on its verify answer", slog.String("app_id", mergeWindowApp))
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
			return cistore.Open(starting, client.Conn, logger, cistore.WithReplicas(cfg.NATSReplicas), cistore.WithTTL(bus.CIStateBucketMaxAge), cistore.WithVerify(verify), cistore.WithMergeWindowApp(mergeWindowApp), cistore.WithMergeBotApp(mergeBotApp))
		})
		if err != nil {
			fatalListener(fmt.Sprintf("open the CI store: %v", err))
		}
		// The CI lane's stream, before the webhooks open: a start that cannot read or make it ends
		// here, naming what the hub refused, rather than answering every CI-lane delivery 503.
		if webhookCfg.GitHub.CILane {
			if err := ensureCIEventsStream(starting, client.APIRequester(), client.StartHangGuard(), logger); err != nil {
				logger.Error(webhook.CILaneEnvVar+"=on: the CI events stream cannot be read or made: "+err.Error(), slog.String("error", err.Error()))
				client.Conn.Close()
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
			logger.Info(webhook.BodiesEnvVar + "=on: each non-CI envelope on GitHub's lane carries GitHub's body (github_body), or its marker (github_body_omitted) for a body too large")
		} else {
			logger.Info(webhook.BodiesEnvVar + " unset: no envelope on GitHub's lane carries GitHub's body")
		}
	} else {
		logger.Info("CI store not opened: no GitHub webhook route, so this listener records and settles no checks")
	}
	// The one publisher every envelope goes out through: the webhook routes' deliveries and the CI
	// summary loop's settlements alike, so a renamed repository's subscribers of the former name
	// hear both. It is built here, over the open client, because it publishes through it, and it
	// carries the configured pairs, which the start-up line above names; a listener with no GitHub
	// route configures none and publishes exactly what the client publishes.
	publisher := ghrename.Publishing(client, renames, logger)
	// Beside the GitHub route, deliveries that move a subscribed pull request's head or base owe a
	// merge-state read (internal/mergestate). The route's observer accepts each delivery before the
	// merge-state store opens (mergeStateReadiness), so a hub grant that lacks the bucket keeps every
	// webhook serving; the store's readiness owes the reads those deliveries would have.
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
	openWebhooks(webhookGate, hooks, publisher, ciLane, ciStore, mergeStateObserver)
	logger.Info("envoy-listener webhooks open (NATS connected)")

	// The registry and its cache watcher log through the listener's own handler, so its role-restore
	// count, its warm-up and its reaper cycles are JSON records with this machine's id. Never
	// slog.SetDefault instead: see store.WithLogger for the CloudWatch filters that breaks.
	registry, err := openExisting(awaitBuckets, func() (*store.Registry, error) {
		return store.Open(starting, client.Conn, store.WithReplicas(cfg.NATSReplicas), store.WithLogger(logger.Slog()), store.WithLegacySubjectCounter(legacySubjects), store.WithRequestWait(storeRequestWait()),
			store.WithReaperCounters(checkCounters.reaper()))
	})
	if err != nil {
		fatalListener(err)
	}
	mergeStateSubs.set(registry)

	// Wait for both of the registry's views before accepting NATS messages or HTTP requests.
	// Without this gate, real events that arrive in the warm-up window get "no matching interests"
	// even when the durable KV entry has subscribers, and the two routes that report a session's
	// roles - GET /v1/sessions and GET /v1/registry/<session_id> - answer a live client the
	// bus-unavailable 503 while the bus is healthy, because the role claim view refuses every read
	// until its watcher has delivered every claim. So the gate waits for that view to be complete,
	// not merely ready: a first scan that its idle wait ended (kvwatch.ScanIdleTimeout) releases
	// readiness, and the watcher's own re-read of the bucket ends this wait.
	//
	// Bounded at 30s: a healthy NATS cluster completes the scan in milliseconds. The wait also
	// ends before that bound with the role claim watcher's terminal error - a first start that
	// failed, a bucket recreated under it, the watcher's own end - or its stop, none of which the
	// watcher completes a scan after.
	// A warm-up that does not complete still serves, fail open: the warn below names the cache and
	// carries the cause, whichever of those it was, the registry keeps answering from whatever it
	// holds, and /healthz reports the role claim view as degraded and the buckets themselves while
	// NATS recovers.
	cacheReadyCtx, cacheReadyCancel := context.WithTimeout(context.Background(), 30*time.Second)
	if err := registry.WaitForCacheReady(cacheReadyCtx); err != nil {
		logger.Warn("interest or role claim cache warm-up did not complete; serving with possibly empty cache",
			slog.String("error", err.Error()))
	}
	cacheReadyCancel()
	// The marks name the roles the claim copy holds from here, once the warm-up has read the
	// bucket or given up on it.
	eventline.RegisterRolesHeld(registry.RolesHeld)

	// A departed session's last heartbeat is kept for the registry's own session.LastSeenMemory
	// (2 hours), which this listener does not shorten: it is the one value, declared once, and it
	// outlasts both the gone horizon, so a caller told a session is gone can still be told when
	// it last registered, and the interest reaper's allowance
	// (store.InterestReapAllowance(store.InterestReapGrace), 15 minutes), so the reaper counts a
	// departed session's grace from that heartbeat (sessionLastHeartbeat) and /v1/interests/ can
	// report it (the row's updated_at, its last write, lags it with no bound while the session
	// changes nothing, since a heartbeat that changes nothing writes no row) for the row of a
	// session that left while this listener ran, until the reaper stops the row. A stopped row,
	// which the reaper keeps for the session's life, carries as its updated_at the time that life
	// counts from: the later of its last write and its session's last heartbeat, or the stop's own
	// time where the listener knew no heartbeat.
	//
	// The windows every reader of the registry judges a record's age against. Each defaults to
	// the compiled constant (session.LiveWindow, session.GoneHorizon). The live window's is the
	// declaration contracts.SessionLiveWindow, which the Go test
	// TestDAEMONTESTTheSessionTimingRuleHoldsAtTheValuesTheBuildUses (packages/daemon/internal/daemon)
	// weighs to prove that three registration refreshes fit inside it; a deployment
	// that moves one moves what this listener runs with and nothing else. A value that is not a
	// positive duration is refused by name here rather than taken. Dispatch reads the same two
	// windows through the same helper and judges a role route's holder by them, so a deployment
	// gives both processes the same values (envconf.SessionWindows, cmd/dispatch's
	// roleHolderWindows).
	sessionLiveWindow, sessionGoneHorizon, err := envconf.SessionWindows(logger.Slog(), os.LookupEnv)
	if err != nil {
		fatalListener(err)
	}
	// The two reaper loops below run on periods of their own: what the session reaper decides is
	// what the role claim reaper waits for, but each pass costs something different and a gone
	// holder's role is not freed sooner than the deployment means it to be (the two defaults say
	// why).
	sessionReapInterval, err := envconf.PositiveDuration(logger.Slog(), os.LookupEnv, "ENVOY_SESSION_REAP_INTERVAL", defaultSessionReapInterval)
	if err != nil {
		fatalListener(err)
	}
	roleClaimReapInterval, err := envconf.PositiveDuration(logger.Slog(), os.LookupEnv, "ENVOY_ROLE_CLAIM_REAP_INTERVAL", defaultRoleClaimReapInterval)
	if err != nil {
		fatalListener(err)
	}
	// The session consumer sweep's period, the bound on how long a session that ended without
	// deregistering keeps its consumer (startSessionConsumerSweep, session_consumer_sweep.go).
	// It is neither reaper's: what it waits for is the state the session registry answers, and a
	// pass of it frees a slot of the stream's consumer cap rather than taking anything away from
	// a session.
	sessionConsumerSweepInterval, err := envconf.PositiveDuration(logger.Slog(), os.LookupEnv, "ENVOY_SESSION_CONSUMER_SWEEP_INTERVAL", defaultSessionConsumerSweepInterval)
	if err != nil {
		fatalListener(err)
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
		)
	})
	if err != nil {
		fatalListener(err)
	}

	// The margin between a client's registration refresh and this lifetime can only be checked
	// against the defaults in the source, while the live value is whatever MaxAge the bucket
	// carries once ENVOY_SESSION_MAX_AGE has been applied to it. Say it at boot, with the windows
	// beside it, so an operator can read the values in force: a maximum age below the gone
	// horizon drops a stalled session's record before the horizon can be reached, and the horizon
	// then means nothing.
	logger.Info("session record lifetime resolved; a session record is dropped this long after its last write",
		slog.String("ttl", sessions.TTL().String()),
		slog.String("live_window", sessionLiveWindow.String()),
		slog.String("gone_horizon", sessionGoneHorizon.String()),
		slog.String("reap_interval", sessionReapInterval.String()),
		slog.String("role_claim_reap_interval", roleClaimReapInterval.String()))

	// A bucket `envoy-infra buckets` creates keeps a record for 2 hours (session.BucketMaxAge, a
	// constant: the default gone horizon plus one hour), which a configured horizon of 2 hours or more
	// reaches. A bucket an older build created keeps 5 minutes until the deployment sets
	// ENVOY_SESSION_MAX_AGE. So say it once at each start, naming both values and who may raise the
	// age (bucketAgeAdvice).
	if maxAge := sessions.TTL(); maxAge <= sessionGoneHorizon {
		logger.Warn("session store keeps a record no longer than the gone horizon; a stalled session's record ends before it reads gone; "+bucketAgeAdvice(cfg.HostListener),
			slog.String("session_max_age", maxAge.String()),
			slog.String("session_gone_horizon", sessionGoneHorizon.String()))
	}

	// Wait for the session cache to finish its initial scan before we accept
	// traffic, mirroring the interest-cache gate above. Bounded at 30s: a healthy
	// cluster completes in milliseconds. On timeout we fail open — Put
	// write-through keeps locally-registered sessions visible, while /healthz
	// reports a persistently unavailable registry.
	sessionCacheReadyCtx, sessionCacheReadyCancel := context.WithTimeout(context.Background(), 30*time.Second)
	if err := sessions.WaitForCacheReady(sessionCacheReadyCtx); err != nil {
		logger.Warn("session cache warm-up timed out; serving with possibly empty cache",
			slog.String("error", err.Error()))
	}
	sessionCacheReadyCancel()

	// The Legion agent registry (internal/legionagents) keeps no cache: every read is a read of its
	// bucket, so it joins no warm-up or self-health. A listener that cannot open the bucket (a
	// missing grant is the usual cause) logs one ERROR and serves on, its registry routes answering
	// 503 while it retries the open in the background, with a backoff and at once after a reconnect
	// (legionAgentRegistry). Its reconnect hook runs after the caches' rewatch, and moves its bucket
	// handle onto a connection the bus dialled to replace a closed one; its drain hook ends the retry.
	legionAgents := openLegionAgentRegistry(client.Conn, logger, legionagents.WithReplicas(cfg.NATSReplicas), legionagents.WithLogger(logger.Slog()),
		legionagents.WithOpenWait(storeRequestWait()), legionagents.WithReadWait(storeRequestWait()))

	// The known-session store answers which sessions are known, whether or not they are
	// registered now - a session's record lives 30 days from its last write or from the sweep's
	// daily touch below - and the principal each last registered as, which a handover is held
	// to; no delivery depends on it, so it never stops a start, and, like the Legion agent
	// registry above, it opens in the background. A listener whose NATS user may not open the
	// bucket - on a hub whose grant does not carry it - keeps the store, which logs the bucket it
	// could not open once, answers no record and writes none, and asks the server again in the
	// background only once the shared ten-minute no-grant backoff has passed, a connection event
	// inside it included (session.OpenKnownSessions, KnownSessions.Rewatch), so a grant applied
	// after this start is picked up within ten minutes with no restart. A bucket the server says is
	// missing is tried again with a backoff and at once after each connection event, and an open
	// store's watcher moves to the new connection at once. Meanwhile each registration is admitted
	// with no principal recorded and a warning, and every claim's handover is refused
	// (subscribeHandler, handoverRefusal). This line is the one failure that leaves no store at
	// all, a connection that gives no JetStream context, which answers as an empty store does.
	// Its sweep touches the record of each session of this machine that is not gone once the
	// record's last_seen is a day old (knownTouchSessions), writing as last_seen the later of the
	// record's own and the session's last heartbeat, so such a session stays known while its
	// registration writes nothing.
	known, knownErr := session.OpenKnownSessions(
		starting,
		client.Conn,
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
	// A store whose open found its bucket missing serves on without it (optionalCopiedBucket): the
	// bucket is held missing from here, so /healthz answers 200 "degraded" naming it from the first
	// answer the listener serves, rather than from the self-health monitor's first tick.
	if known.BucketMissing() {
		missing.foundMissingAtStart()
	}

	// The store's watcher fills the records in the background, so wait for a read that delivered
	// every one of them before serving, as the caches above are waited for (the state
	// session.KnownSessions.Opened reads). Until that read this listener knows no stopped session
	// beyond the live entries: a send to a session with no live entry is the 404 this store exists
	// to stop answering, GET /v1/registry/<id>?include=unresponsive,stopped is that 404 too, and a
	// publish's recipient counts are left out.
	//
	// Bounded at 30s, as its neighbours are, and it fails open: the store answers from whatever the
	// watcher has delivered once a read completes, the counts stay out until Opened says the view
	// is whole, and the warn below says so. Nothing here stops a start. A store whose bucket is
	// not open, and a nil one, wait for nothing: neither has a cache to fill, and a start must not
	// spend this budget on a bucket it may not open.
	knownCacheReadyCtx, knownCacheReadyCancel := context.WithTimeout(context.Background(), 30*time.Second)
	if err := known.WaitForCacheReady(knownCacheReadyCtx); err != nil {
		logger.Warn("known-session cache warm-up did not complete; until it does a send to a session with no live entry answers 404 and a publish carries no recipient counts",
			slog.String("bucket", bus.KnownSessionBucket), slog.String("error", err.Error()))
	}
	knownCacheReadyCancel()

	// KV watchers are not bus subscriptions: tie them to the connection, so a disconnect stops each
	// copy following its bucket, every recovered connection reads each bucket again, and the drain
	// ends them before the connection's own.
	caches := listenerCaches(registry, sessions, ciStore, missing)
	hookListenerKVWatchers(client, caches)
	client.AddReconnectHook(legionAgents.reconnect)
	client.AddDrainHook(legionAgents.close)
	// The known-session store's watcher is tied to the connection the same way, outside
	// listenerCaches: the self-health monitor restarts a listener whose cache does not answer, and
	// on a hub without the bucket's grant this one never answers, so a listener there would restart
	// in a loop over a cache no delivery reads. Every hook is safe on a store whose bucket is not
	// open and on no store at all.
	//
	// A failed move is logged and the hook answers nil, for the same reason: a hook's error fails
	// the whole hook run, which the bus runs again on backoff with every other hook, reports
	// /healthz degraded after its repair grace and writes the ERROR a metric filter alarms on
	// (internal/bus/recovery.go) - over a bucket whose grant was rolled back or which was deleted
	// under its watcher, neither of which a delivery reads. What repairs it instead is the store
	// itself: a move that failed is retried in the background on the store's own backoff until
	// one succeeds, the store is stopped, or a later connection event's move makes it
	// (session.KnownSessions.Rewatch). Until a move lands, the store serves its copy for the stale
	// bound and then answers nothing (Opened), so a publish leaves its counts out rather than
	// answer from a copy that stopped following the bucket. A move whose run is over (bus.RunEnded:
	// its context ended, or the connection left CONNECTED) is no failure: this hook logs no WARN
	// for it and the store arms no retry for it, since the run is superseded and the run the next
	// connection event brings moves the store again (bus.errRunSuperseded). The store still counts
	// it a failed move, so the move that succeeds after it logs the store's INFO "back" line
	// (attemptRepair).
	client.AddDisconnectHook(known.Disconnected)
	client.AddReconnectHook(knownSessionMoveHook(known, logger))
	client.AddDrainHook(known.EndWatch)

	dedupeCache := dedupe.New[bus.MsgKey](10 * time.Minute)

	// attemptCache tracks (message key, session_id) pairs BEFORE a delivery is reported, so a
	// second copy of the same event read while the first is still being placed is a skip rather
	// than a second delivery. Keyed by the message key (bus.MsgIDKey: the dedupe key, and for a
	// Legion daemon outbox key that key with a hash of its content), not EventID, because fan-out
	// normalization can produce multiple envelopes with the same EventID but distinct DedupeKeys.
	// The existing dedupeCache records only successful deliveries (post-delivery) and cannot catch
	// that case.
	attemptCache := dedupe.New[bus.MsgKey](attemptCacheTTL)

	// The one wait a message on the agent subject of a session with no record takes before this
	// listener reports the session's wake (unplaceable_delivery.go). Zero is a value an operator
	// may mean here - no wait - so it is read through envconf.Duration and not refused.
	unplaceableRetryWindow := envconf.Duration(logger.Slog(), os.LookupEnv, "ENVOY_UNPLACEABLE_RETRY_WINDOW", defaultUnplaceableRetryWindow)

	// /healthz handler was registered early (before NATS) — no re-registration needed.

	// Wake reports the send routes raise are published off those routes, under a lifetime of the
	// listener's own — the shutdown ends every retry still running — and a cap on how many retry
	// at once (wakeReporter). An edge listener reports none: its grant may not publish the wake
	// topic (natsgrant.Edge), so its send routes report no wake, and its agent path leaves the
	// wake to the shared listeners (reportNoRecordWake).
	wakesCtx, stopWakeReports := context.WithCancel(context.Background())
	var wakes *wakeReporter
	if edge == nil {
		wakes = newWakeReporter(wakesCtx, client)
	}

	// Phase 6: Open the role lane and /v1 onto the stores, then bind the durable consumer.
	// One hand-off serves the three paths that find no session to deliver to: a send's, a role
	// publish's (both on /v1) and an agent subject's on the bus. An edge listener hands nothing
	// off, as it reports no wake: its grant may not publish the hand-off subject
	// (listenerwire.LegionHandoffSubject, natsgrant.Edge), so each of those paths answers there as
	// it did before the hand-off existed.
	var handoff *legionHandoff
	if edge == nil {
		handoff = &legionHandoff{client: client, registry: registry, sessions: sessions, agents: legionAgents, logger: logger}
	}
	deliveryConfig := listenerDeliveryHandlerConfig{
		client:                client,
		edge:                  edge,
		forwardRole:           startRoleForward(client, clock.Real()),
		registry:              registry,
		sessions:              sessions,
		known:                 known,
		machineID:             cfg.MachineID,
		dedupeCache:           dedupeCache,
		attemptCache:          attemptCache,
		logger:                logger,
		messagesReceived:      messagesReceived,
		messagesDelivered:     messagesDelivered,
		messagesNAKed:         messagesNAKed,
		deliveryDuration:      deliveryDuration,
		roleKeptExpired:       roleKeptExpired,
		outcomes:              deliverySeries.outcomes,
		roleDeadLetters:       roleDeadLetters,
		roleReceipts:          roleReceipts,
		roleKeptExpiryNotices: roleKeptExpiryNotices,
		roleKeptUndecodable:   roleKeptUndecodable,
		roleKeptSweepWalked:   roleKeptSweepWalked,
		roleKeptSweepPasses:   roleKeptSweepPasses,
		roleKeptSweepHoldAge:  roleKeptSweepHoldAge,
		publishDeadLetter:     client.PublishStoredAs,
		publishExpiryNotice:   client.PublishKeptCopyExpiry,
		keepPublish:           client.PublishStoredAckKeptFor,

		roleKeptExpiredUnaccounted: roleKeptExpiredUnaccounted,

		fanoutUnresponsiveSkips: fanoutUnresponsiveSkips,
		wakesWithoutProject:     wakesWithoutProject,

		unplaceableRetryWindow: unplaceableRetryWindow,
		// The hold a copy on a session's agent subject takes for the session's own consumer
		// (consumer_hold.go).
		consumerHold: consumerCopyHold,
		// One set of agent messages held back for the wait and for the sessions' consumers, for
		// the life of the process, shared
		// by construction by the three handlers built from this one value below - the role lane's,
		// the durable's and the one the self-health rebind builds - so a rebind after a NATS flap
		// draws on the budget the handler it replaces was holding rather than opening a second
		// one beside it (unplaceableDeferrals, unplaceable_delivery.go). Its slots and marks last
		// as long as the longer of the two waits asks (unplaceableDeferralExpiry).
		deferredUnplaceable: newUnplaceableDeferrals(max(unplaceableRetryWindow, consumerCopyHold)),
		// One guard per role for the life of the process, held for a whole handover of that
		// role's kept lane, so the handovers the claim route, a keep, a registration that makes a
		// holder live again and the sweep start never walk the lane together, and the sweep can
		// tell a lane this listener is draining already (roleKeepGuards, role_keep.go). Every
		// handler and route built from this one value shares it, as they share the set above.
		roleKeepDrains: newRoleKeepGuards(),
		followedWakes:  &followedWakeMemo{},
		handoff:        handoff,
		// One agent-subject hand-off's bound, well inside the durable's ack wait
		// (legionHandoffWindow).
		handoffGiveUpWindow: legionHandoffWindow(),
		// The listener's one clock for a kept copy's window: the keep's answer, and the
		// handovers the claim route, the keep, the registration and the sweep start
		// (role_keep.go).
		now: time.Now,
		// Whether this listener's NATS user holds the session consumers' calls, which a
		// takeover pass needs and Dispatch's user and a host's do not: the one answer every copy
		// of this configuration reads, given its source below once the session delivery is open
		// (consumerGrantAnswer).
		consumerGrant: &consumerGrantAnswer{},
	}
	// The role lane's forwards run off its handler (roleForwarder): the handler resolves each
	// role message's holder and hands the forward over, and the forwards to one holder are
	// published in order while each waits for its outcome on its own. It is wired after every
	// seam of the configuration it copies is set (wireRoleForwarder); the consumer grant's answer,
	// which needs the session delivery opened below, is a holder the copy shares and is filled in
	// there (consumerGrantAnswer).
	deliveryConfig = wireRoleForwarder(deliveryConfig)
	roleForwards := deliveryConfig.roleForwards

	// The role lane (startRoleLane), the start's second connect; an edge listener opens none.
	lane, err := startRoleLane(cfg, edge, coreNATSDeliveryHandler(deliveryConfig), roleForwards, met, logger, start)
	if err != nil {
		start.stepFailed(logger, "core role subscription failed", err, os.LookupEnv)
		client.Conn.Close()
		exitListener(1)
	}
	met.NewGaugeFunc("envoy_role_forwards_outstanding", "Role forwards queued behind their holder or waiting for their outcome", func() int64 {
		return int64(roleForwards.outstanding())
	})

	// Every session takes its messages from a session consumer this listener manages on a
	// connection of its own (bus.ConnectSessionConsumers), and its relay needs a reply inbox to
	// answer frames on. There is nothing left to fall back to, so either failure ends the start:
	// a listener that refuses every registration would stop at each session rather than at the
	// rollout, where an operator learns of it at once.
	//
	// The threshold the server removes an idle session consumer after is derived from this
	// deployment's own windows first and given to that connection, so every consumer the
	// listener creates carries one that stands above its own sweep's worst bound: the session's
	// record leaving the bucket, then one sweep interval. A deployment that keeps session
	// records for longer than the default windows would otherwise have the server remove a
	// consumer the listener's own delete had not reached, and with it the only record of where
	// that session's delivery stopped (inactiveThresholdFor, bus.ConnectSessionConsumers).
	inactiveThreshold := inactiveThresholdFor(sessions, sessionReapInterval, sessionConsumerSweepInterval)
	delivery, _ := openSessionDelivery(cfg, inactiveThreshold, client, logger, edge, start, os.LookupEnv, exitListener)
	observeSessionConsumers(delivery.consumers)
	delivery.checkCounters = checkCounters
	// The rewrites of a session's entry that a cause this listener meets, for a session another
	// listener may answer, asks for (sessionRewrites). They are built before /v1 serves, since a
	// request can meet such a cause before the key-value loops start, and run on a context of
	// their own, which the stop does not cancel: it waits for them once every work that can ask for
	// one has ended (stopListener).
	rewrites := newSessionRewrites(sessions, clock.Real(), checkCounters.SessionConsumerRepairRewrites, logger)
	delivery.rewrites = rewrites
	// A test build's registration consumer call bound (storeRequestWait); 0 in every deployed build,
	// which keeps sessionConsumerCallTimeout.
	delivery.registrationCallBudget = storeRequestWait()
	delivery.consumerCounts = deliverySeries.consumers
	delivery.outcomes = deliverySeries.outcomes
	// The answer to whether a takeover pass may run here, and whether the durable holds a copy
	// for a session's consumer, is the session delivery's, which remembers a refusal for its
	// episode (sessionDelivery.holdsConsumerGrant); its refusal episode tells the server's
	// refusal from a read with no answer (sessionDelivery.grantRefused, readsSessionConsumers).
	// The configuration and each copy made of it already hold the answer this sets.
	deliveryConfig.consumerGrant.set(delivery.holdsConsumerGrant)
	deliveryConfig.consumerGrant.setRefused(delivery.grantRefused)
	converted := func(err error) {
		logger.Error("session consumer naming stops the listener: "+err.Error(), slog.String("error", err.Error()))
		exitListener(1)
	}
	if err := startConsumerNaming(cfg.HostListener, delivery.consumers, client, met, logger, converted); err != nil {
		logger.Error("session consumer naming refuses the start: "+err.Error(), slog.String("error", err.Error()))
		delivery.close()
		client.Conn.Close()
		exitListener(1)
	}
	// ClickHouse's durable is created once here, by a listener whose user holds the session
	// consumers' calls, as its consumer-grant answer reads (ensureClickHouseDurable): not by the
	// listener beside envoy-dispatch, an edge listener or a host's. The same listener holds the
	// stream's retention durable and makes the switch to interest retention that
	// ENVOY_NOTIFICATIONS_RETENTION asks for (bus.Client.HoldRetention), and so does one that owns the
	// stream but could not read its grant at start: the durable's create is its own probe of the
	// grant, and a refusal holds the retention steps back for ten minutes at a time, where waiting
	// for the next start would leave a stream of a lower generation as it is until then.
	durableCtx, durableCancel := context.WithTimeout(context.Background(), bus.RequestTimeout)
	asked, unread := ensureClickHouseDurable(durableCtx, logger.Slog(), edge, cfg.HostListener, delivery.holdsConsumerGrant, client)
	durableCancel()
	if asked || unread {
		client.HoldRetention()
	}
	// The relay hears registrations from the moment /v1 opens, and relays once this task holds its
	// machine's durable binding (below). An edge listener's relay takes its receipts under its
	// machine's receipt family (natsgrant.EdgeRelayReplyPrefix), on which the replica serving the
	// session's relay socket publishes them.
	relays, err := startSessionRelays(delivery, deliveryConfig, bindings)
	if err != nil {
		logger.Error("session relay reply subscription failed: no relayed frame could be answered", slog.String("error", err.Error()))
		delivery.close()
		client.Conn.Close()
		exitListener(1)
	}
	// The relays write their log records through this writer, set before the first setOwned(true).
	relays.setLog(relayLog)
	// An edge listener serves its sessions' relay sockets on a NATS connection of the sockets'
	// own, as the main client's but for its name, whose slow consumers stay off the main
	// connection's last error (confirmPublished reads it); every other listener serves none.
	var sockets *relaySockets
	if edge != nil {
		options := append(edge.connectOptions(), bus.WithName("envoy-relay-sockets"), bus.WithSilentCutDetection())
		socketsClient, err := bus.Connect(cfg.NATSURLs, append(options, dialOptions...)...)
		if err != nil {
			logger.Error("relay socket connection failed: an edge listener serves its sessions' sockets on it", slog.String("error", err.Error()))
			relays.stop(context.Background())
			delivery.close()
			client.Conn.Close()
			exitListener(1)
		}
		sockets = newRelaySockets(socketsClient, brokerTokenAuth, logger)
		sockets.records = records
	}
	// An edge listener reads the repositories its projects' issues resolve to from the broker's
	// GET /v1/project-repositories, with its own broker account, and its relay holds every GitHub
	// frame to them. It is set before the relay relays anything, which only the durable binding
	// below starts.
	var repositories *edgeRepositories
	if len(cfg.EdgeProjects) > 0 {
		repositories = newEdgeRepositories(brokerConfig.BrokerURL, brokerConfig.account(), cfg.EdgeProjects, newEdgeWithheldCounter(met), logger)
		relays.repositories = repositories
		sockets.repositories = repositories
		// The first read of every project's answer is made before /v1 serves, so a relay socket
		// this replica opens judges a GitHub frame by a fresh answer from its first frame, rather
		// than waiting for the refresh loop, which starts only after the durable binding. A read
		// that fails keeps no answer, each read is bounded (edgeRepositoryReadTimeout), and a
		// socket answers a GitHub frame it cannot judge nak (relaySocket.withhold), so the relay
		// sends it again.
		repositories.refresh(context.Background())
	}
	// Every listener but an edge one holds a broker token to the private projects it names, from
	// Dispatch's list of them, read once before /v1 serves and then on each tick of its refresh
	// loop. While the bucket does not exist and this listener has never seen it exist, no project
	// is private, as before the private projects, and envoy_private_projects_absent reads 1: a
	// listener rolled out before the Dispatch that creates the bucket acts as before. Once the
	// bucket exists there is no list until a read lists it holding the writer's completion marker -
	// an unfinished bucket, a grant that refuses the read and a bucket missing after it existed
	// included - and each request that would act for a project its token does not name is answered
	// 503 until a read answers; envoy_private_projects_unknown reads 1 meanwhile. A listener that
	// connects as a static NATS user reads nothing: only the auth service grants the bucket's read,
	// and no project is private on a hub that runs none. The loop starts here, with /v1, and not
	// with the loops below that wait for the durable binding: a rolling deploy holds that binding
	// for most of a minute, longer than a list may age before the rules stop acting on it, while
	// /v1 already serves. The shutdown ends it with the other parts (stopListener).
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
		// The relay holds each session's frames of private projects to the token it registered
		// with (private_frames.go), from the first frame it relays.
		relays.private, relays.privateWithheld = private, newPrivateWithheldCounter(met)
		met.NewGaugeFunc("envoy_private_projects_unknown",
			"1 while the listener holds no list of private projects it may act on - none read yet from a bucket that exists, a bucket Dispatch's writer has not finished, a refused read, a bucket missing after it existed, or its last list older than 30 s - so it answers 503 private_projects_unknown to a broker token's act for a project the token does not name and holds frames that need the list; 0 while it holds one",
			private.unknown)
		met.NewGaugeFunc("envoy_private_projects_absent",
			"1 while the private projects' bucket does not exist and this listener has never seen it exist, so it reads no project as private, as before the private projects; 0 otherwise",
			private.absent)
	}
	// The parts a shutdown ends, gathered once: every end of a start that serves /v1 passes them
	// to shutdownListener.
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
		records:     records,
		rewrites:    rewrites,
		handovers:   deliveryConfig.roleKeepDrains,
		stopPrivate: stopPrivate,
		privateDone: privateDone,
	}

	// From here a SIGTERM or SIGINT is an ordered shutdown: /v1 serves from the next step, and the
	// bind can wait out a rolling deploy's old task for most of a minute. Before here, during the
	// NATS connect and the cache warm-ups, a signal ends the process at once, as it always has.
	stopping, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	observationStopsWith(stopping)

	// The live window the session registry runs with: what the role claim reaper weighs a
	// standing claim's renewal against, read from the registry itself so the two can never be
	// configured apart. The role routes read it from that same registry when they weigh a claim
	// (roleSetHandler, through session.SessionRegistry.Windows).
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
		records:              records,
		wakesWithoutProject:  wakesWithoutProject,
		senderLimit:          senderMessageLimit,
		dispatchPrincipal:    dispatchPrincipal,
		relaySockets:         sockets,
		repositories:         repositories,
		privateProjects:      private,
		repositoryWarnings:   &repositoryWarningCache{},
		// A test build's registration budget (storeRequestWait); 0 in every deployed build, which
		// keeps the route budget.
		registrationBudget: storeRequestWait(),

		keepRoleWithoutSourceSession: keepRoleWithoutSourceSession,
	}
	openV1Routes(v1Gate, ready, &v1Deps, cfg.MachineID, logger, listeningAt)

	// During a rolling deploy the old task still holds the durable's push binding, and nats.Bind
	// rejects a second one ("consumer is already bound"), so the bind is polled until the old task's
	// delivery interest clears. It never deletes the consumer to take the binding: that drops the
	// durable's cursor, and the durable the listener then creates starts at deliver policy new
	// (startListenerSubscription), so it skips every message the old durable had not acknowledged.
	// A durable refused here is not retried either. The bind is the only refusal when the check
	// after the connect could not read the durable (logged at WARN above), and it also catches a
	// durable made refusable since that check.
	// The observation build's listener-before-bind holds here, with /v1 open and before the first
	// bind attempt. Every attempt belongs to one acquisition of the binding, whose evidence the bind
	// publishes before it returns, so before the setOwned(true) below.
	observeBeforeBind(stopping)
	bind, err := bindListenerDurable(stopping, clock.Real(), client, consumer, jetStreamDeliveryHandler(deliveryConfig), logger, listenerDurableBindInterval, durableBindDeadline, bindings.acquire())
	// A start the bind ends shuts down in order: /v1 and the role lane already serve, the private
	// projects' refresh runs (listenerParts.stopPrivate ends it), and no loop of listenerLoops has
	// started yet. shutdownListener exits, so nothing below runs on an error.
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
	// Construct the sweep before gaining the binding so fixed-mode cleanup can reuse
	// the relays' startup list instead of issuing another list. Fresh-mode cleanup
	// needs full consumer sets, which that relay list does not retain.
	consumerSweep := newSessionConsumerSweep(edge, delivery, sessions, ready, relays, logger)
	// This task holds its machine's durable binding: among the tasks of one machine id, it alone
	// relays the session consumers. A task that loses the binding stops relaying, and one that
	// binds it again in a rebuild starts again (the self-health monitor below).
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
		// The session reaper is the one loop that deletes a session's record, and the one place
		// the bucket's maximum age is settled while the listener runs (session.ReapSessions). It
		// deletes the session consumer of each record it deletes, so the stream holds a consumer
		// for each session this deployment has rather than for each that reached the gone horizon
		// inside the consumers' inactive threshold (bus.SessionConsumerInactiveThreshold). Before
		// each delete it writes the gone session's last heartbeat into its known-session record
		// where the record holds an older last_seen (Known), since a heartbeat that changes
		// nothing writes no record, and counts each bucket write of it on KnownWrites.
		sessions.StartSessionReaper(kvLoopsCtx, sessionReapInterval, session.SessionReaper{
			Client:              client,
			Reaped:              sessionsReaped,
			StoredAfterLastSeen: sessionStoredAfterLastSeen,
			Known:               known,
			KnownWrites:         checkCounters.KnownSessionReapWrites,
			// The pass runs in a loop of its own, and the delete confirms the session is gone
			// against the leader of the session bucket's stream before it removes anything,
			// so a session that registered between the pass's decision and its delete keeps
			// the consumer that registration was answered with; one that registered on
			// another listener between that read and the delete is given its consumer back,
			// at the floor the delete recorded, from the record and the interest row the
			// bucket then holds (sessionDelivery.deleteConsumer, repairRegistered). That
			// body logs whatever became of the consumer and answers no error, which is why
			// the field carries none: the pass deletes the records behind this one either
			// way, and the reaper's own log line would say no more than the delete's. A
			// delete that failed keeps the consumer's name, and the next interval of the
			// sweep's loop deletes it by that name (retryFailedDeletes).
			DeleteConsumer: func(ctx context.Context, sessionID string) {
				delivery.deleteConsumer(ctx, ready, sessionID, nil)
			},
		}),
	}

	// Phase 6b0: Walk the kept role lanes on the stream. A handover of a role's kept lane runs in a
	// goroutine of the process that started it, and only a claim the claim route grants, that
	// route's refresh of a claimant that was not live, a keep or a registration that makes a holder
	// live again starts one, so a listener restarted or replaced mid-handover leaves the copies
	// behind its cursor for one of those, which seldom comes inside a copy's keep window: a live
	// holder claims no second time and its heartbeats start none. A role nobody holds is handed
	// nothing at all, and its copies must still end at the end of their windows, with a dead
	// letter to the sender or an expiry notice to Dispatch if the copy is owed one, while the
	// copies still young wake the role again. This is the backstop over
	// them, on the reapers' cadence and under their context, with its first pass inside its first
	// interval, at the phase its pod name gives it (sweepPhaseSeed), so the shared listeners'
	// passes stay apart however their restarts line up.
	// Each pass walks the kept copies from where its last completed pass left off, about the last
	// hour for default keeps, and reads the head of each lane it finds there; the first pass of the process walks
	// every kept copy the stream holds (startKeptRoleSweep, role_keep_sweep.go). Its cadence is the
	// interval the repeated wake report is named by (roleWakeInterval). An edge listener runs none,
	// since its grant writes no kept lane: the shared listeners' sweeps hand over the lanes of roles
	// held at the edge too.
	kvLoopsDone = append(kvLoopsDone, startKeptRoleSweep(kvLoopsCtx, deliveryConfig, roleWakeInterval,
		sweepPhase(sweepPhaseSeed("kept role sweep"), roleWakeInterval)))

	// Phase 6b0: An edge listener reads its projects' repositories again every
	// edgeRepositoryRefresh and removes the interests of a repository that left them
	// (runEdgeRepositories). It lists the interest bucket, so it stops with the reapers.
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

	// Phase 6b0a: Free the slot every session consumer whose session ended without deregistering
	// holds. The deregistration route deletes the consumer of a registration it removed, and the
	// session reaper the consumer of each record it deletes; a session whose pane closed or whose
	// box went deregisters nothing, and its record leaves the envoy_sessions bucket at the
	// reaper's first pass past the gone horizon, or at the bucket's maximum age, whichever comes
	// first. Each interval of this loop deletes by name the consumer of every session whose name
	// was kept for it (retryFailedDeletes), on every listener: one whose delete failed, and, on a
	// listener that runs the passes and has held the session consumers' grant, one whose record's
	// delete its session copy observed and it did not make (keepObserved), since the listener that
	// made it may have deleted no consumer. Then, on every listener but an edge one, it runs a pass
	// of the sweep. In the fixed naming mode a pass lists the stream's consumers only for a cause: a
	// record that lapsed with no delete (session.SessionRegistry.OnLapse), or a pass that left the
	// consumer of a gone session standing; its first pass after this task gained the binding reads
	// the list the relays made then, which is also what retires the consumers a hub already holds
	// from before the sweep existed. In the fresh naming mode every trusted pass lists, with a cause
	// or none, as that list also ends the selection bucket's replay mode and deletes retired consumer
	// names. So a consumer goes within one interval of its record leaving the bucket, since a pass
	// deletes only on a bucket that answers for the session no longer. A pass that found a cold or
	// stale copy of the session bucket would read the whole fleet as gone, so it runs only on the
	// task holding this machine's durable binding and only over a copy that is ready, servable and
	// needs no read (startSessionConsumerSweep, session_consumer_sweep.go).
	kvLoopsDone = append(kvLoopsDone, startSessionConsumerSweep(kvLoopsCtx, clock.Real(), delivery, ready, consumerSweep, sessions,
		sessionConsumerSweepInterval, sweepPhase(sweepPhaseSeed("session consumer sweep"), sessionConsumerSweepInterval)))

	// Phase 6b1: Collect the interest bucket's delete markers, which the reaper above leaves one of
	// per row it deletes, on a key that is often never reused and whose marker nothing else removes,
	// so every restart's cache warm-up replays them before it serves. The first pass runs now,
	// after the warm-up gate above, so it is off the readiness path; then on the reapers' cadence.
	// Every listener runs it and the purge is idempotent, so it needs no leader. The JetStream
	// context comes from the client at each pass, since a replaced connection reassigns it.
	kvLoopsDone = append(kvLoopsDone, registry.StartInterestMarkerCollector(kvLoopsCtx, client.JS, 5*time.Minute))

	// Phase 6b2: Start the CI summary loop, on a listener that opened the CI store. It emits one
	// pr.<n>.checks event once a commit's checks settle, for every commit of a pull request, its
	// head or not; new runs re-arm settlement. The debounce window is ENVOY_CI_DEBOUNCE (default
	// 5s). The loop runs a pass only on a tick (listenerCISummaryTick, one second) by which a cached
	// record changed or fell due. It publishes through the same publisher the webhook routes do: a
	// settlement is a GitHub envelope like any other, and a subscriber of a renamed repository's
	// former name waits on its checks as much as on its comments.
	summaryCtx, summaryCancel := context.WithCancel(context.Background())
	if ciStore != nil {
		ciDebounce := envconf.Duration(logger.Slog(), os.LookupEnv, "ENVOY_CI_DEBOUNCE", 5*time.Second)
		cistore.StartSummaryLoop(summaryCtx, ciStore, publisher, ciDebounce, listenerCISummaryTick, ciLegacyHeld, logger)
	}

	// Phase 6b2a: Open the merge-state store, retrying while the grant or the bucket is missing, then
	// publish each conflict Dispatch's reader confirmed to its sessions and scan for subscribers
	// (mergeStateReadiness.run). Its passes read the merge-state bucket, so it stops with the KV
	// loops and the shutdown waits for a pass in flight before NATS drains.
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

	// Phase 6b3: Say we are alive and reporting, now and every listenerReadyInterval, on the shared
	// wake subject alone, which every Legion daemon reads wakes of released issue pods from.
	// Without it a daemon cannot tell "the listener sends no reports" from "the listener has
	// nothing to report", so it releases nothing: this is the positive signal that lets release
	// run at all. It shares summaryCtx, which the shutdown cancels. An edge listener reports no
	// wake, so it says nothing here either.
	if edge == nil {
		startListenerReadyReports(summaryCtx, client, logger, listenerReadyInterval)
	}

	// Phase 6b4: Log the old-form counter and the start-time gauge, now and every
	// legacySubjectsLogInterval, for legacy-subjects-gate.sh's reader of a listener in a cluster,
	// who may read this pod's log and not its /metrics (startLegacySubjectsLog). It shares
	// summaryCtx, which the shutdown cancels.
	startLegacySubjectsLog(summaryCtx, logger, met, legacySubjectsLogInterval)

	// Phase 6b5: Find the owed messages the stream removed before their sessions completed them,
	// once a presenceInterval (presence_observer.go): each counts expired under stream_removed.
	// A cycle reads the stream's state once, and where the stream holds a hole the owed
	// messages' sequences, and changes no acknowledgement; the stream's identity and first sequence
	// it reads decide an unchanged heartbeat's delivery.gap (heldStreamFront). The observation build
	// steps it on its controlled clock (presenceClock). It shares summaryCtx, which the shutdown
	// cancels.
	startPresenceObserver(summaryCtx, relays, streamPresenceReads{consumers: delivery.consumers, client: client}, presenceClock(), listenerPresenceInterval, logger)

	// Phase 6c: Keep transient JetStream timeouts observable without restarting
	// the listener. Terminal watcher/consumer failures are rebuilt immediately;
	// after three failed recovery intervals, SIGTERM enters the bounded shutdown
	// path and exits non-zero for Docker to replace the listener. The durable probe and a rebuild's
	// rebind wait run under monitorCtx, each JetStream read included, so the shutdown's monitorCancel
	// cuts a read the server has not answered and the 10 s shutdown budget is held by neither.
	monitorCtx, monitorCancel := context.WithCancel(context.Background())
	probeDurable := func() error {
		err := durableProbe(monitorCtx, client, consumer)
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
				// Each tick reads whether every copied bucket still exists first, so a cache whose
				// bucket is gone is left out of the checks and the rebuild (bucketMissing), and
				// logs missingBucketLine for the alarm while it stays gone (checkMonitoredBuckets).
				checkMonitoredBuckets(monitorCtx, logger, client.JS(), copied, known, missing)
				if err := checkSelfHealth(caches, lane.client, probeDurable); err != nil {
					return err
				}
				return missing.err()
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

	// Phase 7: Block until SIGTERM/SIGINT or fatal error.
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

// openSessionDelivery opens the session-consumer connection. If it fails, it logs the error,
// closes the main connection, and calls exit(1). An error returns only if exit returns,
// so a test can drive the start clock and check the whole failure path without exiting.
func openSessionDelivery(cfg config.Service, inactiveThreshold time.Duration, client *bus.Client, logger *logging.Logger, edge *edgeGrant, start *natsStart, lookup func(string) (string, bool), exit func(int)) (*sessionDelivery, error) {
	delivery, err := startSessionDelivery(cfg, inactiveThreshold, client, logger, edge, start)
	if err != nil {
		start.stepFailed(logger, "session consumer connection failed: every session is delivered through a consumer of its own", err, lookup)
		client.Conn.Close()
		exit(1)
	}
	return delivery, err
}

// startSweep runs pass at each instant whose time since the epoch, less phase, is a whole number
// of intervals (untilPhase), which is the loop every backstop sweep of the listener runs: the kept
// role lanes' (startKeptRoleSweep) and the session consumers' (startSessionConsumerSweep). phase,
// below interval (sweepPhase), is where in each interval of the clock the sweep's passes fall, so
// two listeners pass at their own phases whenever each started, and one that restarted passes
// where it passed before; its first pass is inside its first interval. A pass that outlasts an
// interval is followed by the next instant of its phase, and the ones it overran are not made up.
// It runs under the context the listener's other KV loops run under and returns a channel closed
// once its goroutine has returned, as they do (store.Registry.StartReaper), so the shutdown ends it
// and waits for a pass in flight (listenerLoops.kvLoopsDone); a shutdown between passes runs no
// other. A pass that is still running when ctx ends is not cut short by this loop: each pass
// watches ctx itself and the shutdown waits for it, so a sweep ends between two of its own calls
// rather than inside one. It reads the time and waits for each instant on clk, the real clock in
// production and a fake a test moves past each instant (TestTwoListenersStartedTogetherSweepOutOfPhase;
// startKeptRoleSweep passes cfg.clk, the clock its configuration's bounds and pauses run on).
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

// untilPhase is how long after now the next instant comes whose time since the epoch, less phase,
// is a whole number of intervals: more than zero and at most interval. interval is above zero, as
// every sweep's is (roleWakeInterval, and envconf.PositiveDuration for the session consumers'),
// and phase is below it (sweepPhase), so one interval added makes any wait that is not above zero
// one that is.
func untilPhase(now time.Time, interval, phase time.Duration) time.Duration {
	wait := phase - time.Duration(now.UnixNano()%int64(interval))
	if wait <= 0 {
		wait += interval
	}
	return wait
}

// sweepPhase is a sweep's phase in interval (startSweep), an interval above zero as untilPhase's
// is: a share of interval read from the FNV-1a hash of seed, the listener's pod name and the
// sweep's name (sweepPhaseSeed). Two listeners' phases differ by what their names hash to,
// whenever each started, so a restart of both at the same instant leaves them as far apart as
// before; and one listener's two sweeps fall apart in its interval too.
func sweepPhase(seed string, interval time.Duration) time.Duration {
	hash := fnv.New64a()
	_, _ = hash.Write([]byte(seed))
	return time.Duration(hash.Sum64() % uint64(interval))
}

// sweepPhaseSeed is the seed of sweep's phase (sweepPhase): the host name, which in a Kubernetes
// pod is the pod's name and so new at each pod a Deployment makes, then the sweep's name. A host
// whose name cannot be read seeds from a random id instead, never from the start time.
func sweepPhaseSeed(sweep string) string {
	host, err := os.Hostname()
	if err != nil || host == "" {
		host = id.New()
	}
	return host + " " + sweep
}

// listenerLoops are the background loops main starts once the durable binds: stop ends them,
// monitorDone is closed once the self-health monitor has returned, and each of kvLoopsDone once
// one of the loops that list a KV bucket (the reapers and the interest marker collector) has. A
// start that ends before the bind has started none, and passes the zero value. beforeKVLoopsWait,
// nil in main, runs in the ordered stop just before it waits for kvLoopsDone (stopListener), so a
// test holds a key-value loop's pass until the stop has reached that wait.
type listenerLoops struct {
	stop              func()
	monitorDone       <-chan struct{}
	kvLoopsDone       []<-chan struct{}
	beforeKVLoopsWait func()
}

// listenerParts are the parts of a started listener that shut down: server is the /v1 HTTP server,
// profile the profile server (nil when ENVOY_PROFILE_PORT is unset), client the main bus
// connection, lane the role lane, delivery the session-consumer connection, relays the relay of
// its consumers (nil when it does not run), sockets an edge listener's relay sockets (nil on
// every other listener), and caches the KV caches whose watchers are retired last.
type listenerParts struct {
	server   *http.Server
	profile  *http.Server
	client   *bus.Client
	lane     roleLane
	delivery *sessionDelivery
	relays   *sessionRelays
	sockets  *relaySockets
	caches   []listenerCache
	// known is the known-session store, whose watcher is retired with the caches' but which is
	// none of them (listenerDeps.known); nil on a listener with no store, which retires nothing.
	known *session.KnownSessions
	// stopWakes ends the wake reports still retrying (wakeReporter), nil on a shutdown reached
	// before the reporter was built.
	stopWakes func()
	// records writes the census records, whose stopping record the shutdown writes after its
	// existing steps.
	records *censusRecords
	// rewrites are the session entry rewrites that the causes another listener meets ask for
	// (sessionRewrites); nil where none is built, and the ordered stop does not wait for them.
	rewrites *sessionRewrites
	// handovers counts the kept-lane handovers, which the whole stop cancels and joins before the
	// clients they write through drain: end cancels those startHandover started, and
	// listenerLoops.stop the sweep's.
	handovers *roleKeepGuards
	// stopPrivate ends the private projects' refresh loop (privateProjects.run), which starts
	// before /v1 serves, and privateDone is closed once it has returned; both nil on an edge
	// listener, which runs none.
	stopPrivate func()
	privateDone <-chan struct{}
}

// The listener's stop budget: the deadlines shutdownListener spends after SIGTERM, one after
// another. A runtime's termination grace period, less the pre-stop wait it spends before SIGTERM,
// has to cover stopBudget, and a pod of this listener grants listenerGraceMargin above it;
// TestListenerPodGracesCoverTheStopBudget holds the rendered pods to both.
const (
	// stopHTTPGrace bounds the first part of the stop: nine waits run under the one context it
	// opens, in this order - an edge listener's relay sockets' close frames (relaySockets.stop,
	// every socket at once, each write bounded at relaySocketCloseGrace), the relays' stop, the
	// HTTP server's shutdown, the consumer deletes still in flight, the session-consumer drain,
	// the wait for a self-health rebuild still running (loops.monitorDone), the wait for each
	// KV bucket pass still running (loops.kvLoopsDone, and the private projects' refresh,
	// listenerParts.privateDone), the wait for role handovers (roleKeepGuards.await) and the wait
	// for each rewrite of a session's entry still pending (sessionRewrites.await), whose retries the
	// stop has sent with no wait between them since its start (sessionRewrites.stopping). The last
	// four are the ones that most plausibly spend it on a loaded node or an unreachable bucket, so
	// whoever sizes this number reads them too.
	stopHTTPGrace = 10 * time.Second
	// stopLaneDrain is what roleLane.drain is given for the role lane's own client.
	stopLaneDrain = 3 * time.Second
	// stopLaneGrace is the role lane's whole stop, and the invariant is the two waits the drain
	// makes in order: stopLaneDrain for the lane's own client, then the wait roleLane.drain gives
	// the handed-over forwards, which is roleForwardTimeout (role_lane.go). Every pod's grace is
	// rendered from stopBudget, so a change to either wait moves the rendered grace with it.
	stopLaneGrace = stopLaneDrain + roleForwardTimeout
	// stopClientDrain bounds the main client's drain: 10 s for the deliveries in their handlers,
	// as before the drain hooks, and the hooks' 3 s on top (bus's drainHookReserve).
	stopClientDrain = 13 * time.Second
	// stopBudget is the whole stop, the three deadlines added, and is inside every runtime's
	// 30 s after the pre-stop wait. The event Log's drain at the exit takes what the three leave of
	// it and no more (shutdownListener).
	stopBudget = stopHTTPGrace + stopLaneGrace + stopClientDrain
	// listenerGraceMargin is what a pod of this listener grants above its pre-stop wait and
	// stopBudget: it covers the kubelet's own latency between the pre-stop hook's return and
	// SIGTERM, the container's teardown and a late tick on a loaded node, and never a listener
	// that runs over its own deadlines, which it cannot. It is the one place this number is
	// decided: every sentence that states the margin cites this constant, the two listener pod
	// components render their grace as their pre-stop wait plus the budget plus it, and
	// TestListenerPodGracesCoverTheStopBudget holds each rendered pod's grace less its pre-stop
	// wait less stopBudget equal to it, so a pod that grants more or less reds.
	listenerGraceMargin = 7 * time.Second
)

// stopHTTPGraceBuild is a test build's shorter first part of the stop, as time.ParseDuration reads
// it, which a test that runs the listener's binary sets with -ldflags
// "-X main.stopHTTPGraceBuild=<d>", so a step held through the shutdown outlasts it within
// seconds. It is empty in every other build, which keeps stopHTTPGrace, the value stopBudget and
// every pod's grace are rendered from.
var stopHTTPGraceBuild string

// listenerStopHTTPGrace is the first part of the stop this binary runs with.
func listenerStopHTTPGrace() time.Duration {
	return listenerBuildDuration("stopHTTPGraceBuild", stopHTTPGraceBuild, stopHTTPGrace)
}

// listenerStopBudget is the stop budget this binary runs with: stopBudget in every deployed build,
// and in a test build the first part of the stop (listenerStopHTTPGrace) and the role lane's
// forward window (listenerLaneForwardTimeout) that build waits in place of the deployed ones.
func listenerStopBudget() time.Duration {
	return listenerStopHTTPGrace() + stopLaneDrain + listenerLaneForwardTimeout + stopClientDrain
}

// shutdownListener is the ordered shutdown every end of a start that serves /v1 comes to, a
// signal, a fatal error or a bind that did not complete. It stops the listener, then writes the
// lines and census records still queued, the records that follow the stopping record among them,
// until listenerStopBudget after the stop began, and loses what is left then (eventline.StopBy):
// the exit stays within the budget every pod's grace covers, which a standard error that takes
// nothing would otherwise stretch. It exits non-zero so the runtime's restart policy restores the
// listener.
func shutdownListener(logger *logging.Logger, parts listenerParts, loops listenerLoops) {
	deadline := time.Now().Add(listenerStopBudget())
	stopListener(logger, parts, loops)
	parts.records.testHooks().exiting()
	holdExit()
	eventline.StopBy(deadline)
	os.Exit(1)
}

// exitListener ends the process with code on every exit after eventline.Start but the ordered
// shutdown's (shutdownListener), at once and with nothing still queued written, as a kill ends a
// process: the lines and census records still queued are lost, and the readings take that
// lifetime as a killed one's, while a write here would hold a failed start, or a store found
// converted, for as long as a standard error that takes nothing lets it.
func exitListener(code int) {
	os.Exit(code)
}

// fatalListener writes v to Go's default logger as log.Fatal does, then exits 1 through
// exitListener.
func fatalListener(v ...any) {
	_ = log.Output(2, fmt.Sprint(v...))
	exitListener(1)
}

// stopListener is the listener's ordered stop, which returns once every part has stopped or its
// bound has ended, so a test stops a listener's parts in-process (shutdownListener exits after
// it).
func stopListener(logger *logging.Logger, parts listenerParts, loops listenerLoops) {
	// Stop background loops before draining NATS, the wake reports retrying off their callers'
	// paths among them: each holds its goroutine for minutes otherwise, and a report published
	// into a draining connection reaches nothing. loops.stop also cancels the kept-role sweep's
	// context, which the sweep's handovers run under; parts.handovers.end then closes handover
	// admission and cancels the context of every handover startHandover started. Every admitted
	// handover is already counted and is joined below even if its goroutine starts later, while
	// its clients are still open.
	if loops.stop != nil {
		loops.stop()
	}
	// The rewrites of a session's entry still pending try again at once from here, with no wait
	// between attempts, so one waiting out its backoff spends what the stop's budget leaves rather
	// than what the waits below leave of it. They are still taken: the stop of the key-value loops
	// just above hands a delete's rewrite to them, and each work the steps below wait for can ask
	// for one.
	parts.rewrites.stopping()
	if parts.stopWakes != nil {
		parts.stopWakes()
	}
	if parts.stopPrivate != nil {
		parts.stopPrivate()
	}
	parts.handovers.end()

	// Ordered shutdown:
	// 1. Relay sockets — an edge listener closes each with 1012, on which its client opens it
	//    again at once on another replica, and refuses every upgrade after it. The HTTP server's
	//    shutdown below does not wait for a hijacked connection, so nothing else would close them.
	// 2. Session relays — stop relaying: each session relay run is cancelled
	//    and, if it was pulling, returns the messages it holds to the server with a nak
	//    (sessionRelays.release), so they are delivered again at once rather than after their ack
	//    wait, and the stop waits for the relay loop and every run within shutdownCtx. When
	//    shutdownCtx ends first, the stop warns and the shutdown goes on, and a run still going may
	//    publish a frame, have one acked on the session's done reply (onReply) or nak what it holds
	//    (sessionRelays.stop).
	// 3. HTTP servers — the profile server closes at once, cutting off a profile in flight rather
	//    than letting it delay the stop by the seconds it asked for; the /v1 server stops
	//    accepting new requests and drains in-flight.
	shutdownCtx, cancel := context.WithTimeout(context.Background(), listenerStopHTTPGrace())
	defer cancel()
	parts.sockets.stop()
	parts.relays.stop(shutdownCtx)
	if parts.profile != nil {
		_ = parts.profile.Close()
	}
	// The result is kept for the census records' stopping record: only a Shutdown that returned
	// with no error shows that every request that was not hijacked has returned.
	shutdownErr := parts.server.Shutdown(shutdownCtx)
	if shutdownErr != nil {
		logger.Warn("http shutdown error", slog.String("error", shutdownErr.Error()))
	}
	// A deregistration answers before its session consumer is deleted and leaves that delete
	// running behind it (sessionDelivery.deleteAfterAnswer), so the stop waits for those still
	// in flight once the server has stopped serving: a delete cut off here would leave its
	// consumer for the sweep, and one started after the drain below would reach a closed
	// connection.
	parts.delivery.awaitDeletes(shutdownCtx)
	// The session-consumer connection carries the consumer calls registrations make, which the HTTP
	// server has stopped serving, and the relays' acks, which its drain lets reach the server,
	// within what is left of the HTTP stop's budget.
	parts.delivery.drain(shutdownCtx)

	// 3. NATS — wait (within the HTTP deadline) for a self-health rebuild the monitor may still be
	// running and for each loop pass that lists a KV bucket, whose watcher's consumer delete would
	// otherwise race the drain. The monitor can end with its bind still in flight. A successful bind
	// that finishes before the drain starts installs a live subscription that the drain then takes;
	// one that succeeds during collection is installed for the next pass, and one after collection
	// drains itself (bus.Client.endBind). The connection's close ends a lookup still unanswered.
	// Retire every cache's KV watchers, so their end reads as the shutdown it is rather than a
	// watcher failure, and a reconnect hook still running cannot arm a new one; then drain
	// in-flight deliveries without reconnecting, end the retired watchers and delete their
	// consumers (endListenerKVWatchers, the drain hook main adds), and drain the connection, but
	// never let a blocked NATS request pin the process after its HTTP listener is gone.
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
	// Handovers write cursors and forward copies through the main client and read the caches
	// stopped below. Join them before the main client drains or the caches stop, within the same
	// shutdown budget.
	if !parts.handovers.await(shutdownCtx) {
		logger.Warn("role handovers still running at shutdown")
	}
	// Every work that can ask for a rewrite of a session's entry has ended - the HTTP server's
	// requests, the relays, the consumer deletes in flight, the key-value loops' passes and the
	// handovers - so the rewrites take no more, and the stop waits for those pending, within what
	// is left of the HTTP stop's budget, before the main client's drain closes the bucket's
	// connection they write through. A rewrite still pending at that bound ends with its line,
	// which names its session.
	parts.rewrites.close()
	parts.rewrites.await(shutdownCtx)
	// The role lane drains before the main client: a delivery still in its handler, and each role
	// forward, publishes through the main client and reads the caches stopped below. Core NATS
	// retries nothing, so a delivery still blocked at the deadline is lost, as one sent while no
	// listener runs is.
	parts.lane.drain(logger, stopLaneDrain)
	for _, c := range parts.caches {
		c.cache.StopWatch()
	}
	parts.known.StopWatch()
	if err := parts.client.Drain(stopClientDrain); err != nil {
		logger.Warn("nats drain error", slog.String("error", err.Error()))
	}

	// The census records' stopping record comes after every step above, which keep their order and
	// timing, and adds no wait but the one for the process-record ticker's own goroutine
	// (censusRecords.stopping).
	parts.records.stopping(shutdownErr, parts.sockets)
	logger.Info("envoy-listener shutdown complete")
}

// bucketAgeAdvice says who raises the session bucket's age when it keeps a record no longer than
// the gone horizon: this listener's ENVOY_SESSION_MAX_AGE, except on a host's listener, which may
// not update the bucket's stream (config.Service.HostListener) and refuses that variable, so a
// listener with a NATS user of its own raises it.
func bucketAgeAdvice(hostListener bool) string {
	if hostListener {
		return "a host's listener may not change the bucket: set ENVOY_SESSION_MAX_AGE on a listener with a NATS user of its own"
	}
	return "raise ENVOY_SESSION_MAX_AGE"
}
