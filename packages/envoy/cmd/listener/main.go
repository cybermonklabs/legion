package main

import (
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
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/census"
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
// atomic.Pointer that stays nil until main has started the receive loop; the list gauges read it
// through another that openV1Routes publishes when /v1 opens (registerListGauges).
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
	// receiver is the durable's receive loop, whose role and lag /healthz reports.
	receiver *durableReceiver
	// wakes publishes the wake reports a role send with no holder and a send to a session with no
	// record raise, off those paths and under the listener's own lifetime (wakeReporter); nil in a
	// test that builds the deps without it, and in edge mode, either of which reports no wake.
	wakes              *wakeReporter
	streamName         string
	streamInfo         streamInfoLookup
	repositoryWarnings *repositoryWarningCache
	// delivery is the config main hands the delivery handlers (the role lane and the durable),
	// wired once, so the publish route forwards through its forwardRole, records each session it
	// confirms in its delivery ledger (so no lane forwards that key to the session again, on this
	// pod or any other of the machine), and writes each send's delivery line and delivery_status
	// count through its logger and messagesDelivered, reading as the role lane's do, beside the
	// route's own request record (request_record.go). The route never reads that ledger for its
	// own dedupe answer: the ledger records what this machine delivered, a forward this pod
	// published, which is not this route's own forward to the holder.
	delivery *listenerDeliveryHandlerConfig
	// confirmed is the publish route's own record of each (dedupe key, session) the route stored a
	// forward for, which only the route writes, and which this pod alone holds (README, "State the
	// pods share"). A send skips a holder or recipient recorded there, so envoy-client's retry of
	// a send does not forward again to one the first attempt already had the stream store the
	// message for.
	confirmed *dedupe.Cache
	// sendsToUnresponsive counts the sends POST /v1/messages/send took for a recipient past the
	// live window and stored for it (sendHandler). It is how a box's operator sees that a growing
	// share of its traffic is going to sessions that have stopped answering, before any of them
	// reaches the gone horizon.
	sendsToUnresponsive *metrics.Counter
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
	// afterRegistrationUnlock runs in POST /v1/interests/subscribe once the registration's pass
	// that answers has released the session's lock (registerPass) and before the route builds and
	// writes its answer, given the session's id; beforeUnsubscribeAnswer runs in POST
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
// UpdatedAt of the entry the session copy holds for it, in any state, else the last heartbeat
// still reported for a departed session (session.SessionRegistry.LastSeen: the last-seen bucket's
// record, read within ctx, or without that bucket this process's own), else 0, where this
// listener knows none (lastSeenOf). It reads the entry first, so a session the copy still holds,
// a gone one included, costs no read of the last-seen bucket. ctx is the context the reaper runs
// under, the receive term's.
func sessionLastHeartbeat(ctx context.Context, sessions *session.SessionRegistry) func(string) int64 {
	return func(id string) int64 {
		entry, _ := sessions.Get(id)
		return lastSeenOf(ctx, sessions, id, entry)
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
// consumer gone or not delivering to this listener's subscription, subscribes the durable again
// (resubscribe), creating it when it is gone. The resubscribe reports success once its core
// subscribe to the durable's deliver subject on the client's connection succeeds, and waits for no
// report from the server that this listener is bound (durableReceiver.resubscribe). The probe that
// follows a rebuild compares the durable's deliver subject, as the server reports it, with the
// subscription's, and reads a mismatch again durableProbeConfirm later before it reports the
// durable unbound, since a read can land while a resubscribe replaces the subscription
// (durableReceiver.probe). Only the receiving pod's probe reports the consumer gone or unbound; a
// standby's never does, so a standby's rebuild touches nothing but the caches.
//
// Nothing here touches relay ownership: the receive term alone elects the pod that relays its
// machine's session consumers (durableReceiver.begin and durableReceiver.end,
// sessionRelays.setOwned). A resubscribe reports success for a pod with no term as well
// (durableReceiver.resubscribe), so a rebuild that set the flag would have a standby relay beside
// the holder.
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
				// cancel cut as success (durableReceiver.probe). Either is the shutdown, not the
				// rebuild's outcome, and an ordered shutdown writes no ERROR, so the monitor stops
				// here.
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
// lacks the role lane waits at its subscribe with /v1 closed (startRoleLane, openStartConnection).
// So every probe while the lane stays inactive logs its WARN, `self-health probe failed`, and the
// first healthy one logs `self-health recovered`. Each pod, the lease holder and each standby,
// probes its own lane: a lane follows no lease.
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
// durable consumer, so /v1 serves on every pod of a machine, the lease holder and each standby
// alike, and callers that resolve the listener's name reach any of them, so a list /v1 answers
// then has its sample.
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
// route, which opens none: the keeper skips a bucket that does not exist. The listener state
// bucket is not named here but added once the lease has opened it (bus.Client.KeepBucket, main),
// so a pod whose NATS user lacks the grant for it is not refused on it every period. main and the
// tests that start the listener's stream both take them from here.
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
// (listenerBuildDialOptions), so a test that restarts its NATS server finds the listener back
// within milliseconds rather than on nats.go's next 1 s ReconnectWait.
// silentCutPingIntervalBuild sets the interval between pings for every client that detects
// silent cuts (bus.WithSilentCutPingInterval).
var (
	promptReconnectBuild       string
	silentCutPingIntervalBuild string
)

// listenerBuildDialOptions returns the test build's switches every NATS connection of the listener
// takes: bus.WithPromptReconnect where promptReconnectBuild is 1, and bus.WithSilentCutPingInterval
// where the build sets that interval. A build that set promptReconnectBuild to anything else is a
// broken build, and stops. Every other build gets none. The delivery lease's own connection, which
// bus.Dial makes, takes these alone (dialLease); every bus client takes them through
// listenerDialOptions.
func listenerBuildDialOptions() []bus.DialOption {
	var options []bus.DialOption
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
	return options
}

// listenerDialOptions returns the test build's switches (listenerBuildDialOptions) and
// bus.WithRequestWait where the build's route budget is above production
// (listenerRequestWaitOptions). main hands them to every bus client the listener connects: the
// main client, the role lane and the session-consumer connection through its start
// (natsStart.extra), and an edge listener's relay-socket client.
func listenerDialOptions() []bus.ConnectOption {
	var options []bus.ConnectOption
	for _, option := range listenerBuildDialOptions() {
		options = append(options, option)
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
	// The binary's one command besides serving, read off its first argument before anything of
	// the listener's own start, config.Load included: envoy-listener raise-holder-epochs
	// (runRaiseHolderEpochs).
	if len(os.Args) > 1 && os.Args[1] == raiseHolderEpochsCommand {
		os.Exit(runRaiseHolderEpochs(os.Args[2:], os.Stdout, os.Stderr))
	}
	instance, err := listenerInstance()
	if err != nil {
		log.Fatal(err)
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
		log.Fatal(err)
	}
	// An edge listener admits a broker token alone, so it refuses to start beside any other
	// credential, beside Dispatch's principal, beside webhooks, and without the broker-token
	// settings (validateEdgeMode), before any of them is read below.
	if err := validateEdgeMode(cfg.EdgeProjects, os.Environ()); err != nil {
		log.Fatal(err)
	}
	logger := logging.New(cfg.MachineID, logging.WithInstance(instance))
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
	keepRoleWithoutSourceSession := os.Getenv("ENVOY_KEEP_ROLE_WITHOUT_SOURCE_SESSION") == "1"
	logger.Info("listener role publish compatibility", slog.Bool("keep_role_without_source_session", keepRoleWithoutSourceSession))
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
	// Dispatch's own principal is read beside the bearers it is proved by, so a value no
	// credential this listener takes could prove refuses the start.
	dispatchPrincipal, err := resolveListenerDispatchPrincipal(os.Getenv, oidcIssuer, oidcAccounts, googleAccounts)
	if err != nil {
		log.Fatal(err)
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
	// The operator's limit on the messages each agent session sends, read beside the API auth
	// settings so a value it refuses stops the start before the listener connects to NATS, and
	// stated in one line either way (sender_limit.go).
	senderMessageLimit, err := parseSenderLimit(os.Getenv)
	if err != nil {
		log.Fatal(err)
	}
	logger.Info(describeSenderLimit(senderMessageLimit))

	// Load webhook config (fast — env var reads only).
	webhookCfg, err := webhook.LoadWebhookConfig()
	if err != nil {
		log.Fatal(err)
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
		log.Fatal(err)
	}
	var proxyListener net.Listener
	if port, set := os.LookupEnv("ENVOY_PROXY_PORT"); set {
		proxyListener, err = listenProxyHTTP(ln.(*net.TCPListener), port, logger)
		if err != nil {
			log.Fatal(err)
		}
	}

	// Shared state: deps stays nil until the durable consumer binds (/healthz reads it), v1Deps
	// until /v1 opens (the list gauges read it).
	var deps, v1Deps atomic.Pointer[listenerDeps]

	// Metrics registry — /metrics available during startup (like /healthz).
	met := metrics.New()
	censusConfig, err := absenceCensusSetting(os.Getenv(absenceCensusEnv))
	if err != nil {
		log.Fatal(err)
	}
	absence := census.New(met, logger.Slog(), censusConfig, absenceCensusTestOptions()...)
	logger.Info("listener absence census", slog.Bool("enabled", censusConfig.Enabled), slog.Any("machines", censusConfig.Machines))
	// An edge listener (ENVOY_EDGE_PROJECTS) holds itself to its own NATS grant from its first
	// connection on (edgeGrant): every connection names its inboxes under its machine's prefix, the
	// main client reads the stream and owns none, no delivery lease and no role lane open, no wake
	// report is published, and its delivery handlers keep no role message and publish no exception
	// on a lane the grant leaves out. Every other listener has none (edge nil).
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
	messagesDelivered := met.NewCounter("envoy_messages_delivered_total", "Total message delivery attempts")
	messagesNAKed := met.NewCounter("envoy_messages_naked_total", "Total messages NAK'd for retry")
	// What a box under load does to its sessions, counted where it happens: the records the
	// session reaper took away and the messages they still had stored, the sends this listener
	// took for a session that had stopped answering, and the fan-outs it skipped for one. A box
	// whose sessions keep stalling shows as skips and unresponsive sends long before a record
	// reaches the horizon.
	sessionsReaped := met.NewCounter("envoy_sessions_reaped_total", "Session records deleted at the gone horizon with no clean stop")
	sessionStoredAfterLastSeen := met.NewCounter("envoy_session_messages_stored_after_last_seen_total", "Messages the stream held for a reaped session, stored after its last registration; not a count of unread messages, since the listener keeps no read receipt")
	sendsToUnresponsive := met.NewCounter("envoy_sends_unresponsive_total", "Sends accepted and stored for a recipient past the live window")
	legacySubjects := met.NewCounter(legacySubjectsMetric, "Names a caller gave in their old form, without the project the rename put into them, by kind: an interest a registration named, a role a claim named, a role a publish, the role lane or a holder lookup named (role_read)")
	// The bucket writes the interest reaper and the known-session sweep send, each counted as it is
	// sent: store.Open and session.OpenKnownSessions below count them (productionCheckCounters).
	checkCounters := newProductionCheckCounters(met)
	// The start-time gauge names this listener's machine (ENVOY_MACHINE_ID) in its one label, so a
	// reader holds the page it read to the machine it meant to read: legacy-subjects-gate.sh takes
	// an outside listener's machine from the operator's --listener <machine>=<url>, and a URL
	// serving another listener would otherwise answer for it. Both are this pod's own: the counter
	// counts the names this pod read, and the gauge is this process's start, so the active pod and
	// each standby of one machine serve pages of their own under the same machine label.
	startSample := []metrics.GaugeSample{{Labels: [][2]string{{"machine", cfg.MachineID}}, Value: processStart.Unix()}}
	met.NewGaugeSetFunc(startTimeMetric, "When this listener process started, in Unix seconds, under its machine: every counter on this page counts from that moment", func() []metrics.GaugeSample { return startSample })
	fanoutUnresponsiveSkips := met.NewCounter("envoy_fanout_unresponsive_skipped_total", "Topic fan-outs skipped for a session past the live window; the message is stored for the session either way")
	// Routes and delivery paths count wakes whose project cannot be resolved.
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
	// The CI summary loop runs only beside the GitHub webhook route (holderLoops starts it), so
	// only a listener that mounts it carries the gauge the loop sets.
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
	// credential while the start waits it out, 503 "waiting" while the start waits for a required
	// copied bucket, and otherwise 503 "starting" until the listener is ready and its interest copy
	// has completed its first read; /livez answers 204 throughout. Every /healthz answer carries the
	// identity token issuers' fields (issuerHealthFields), which never decide its status
	// (registerProbeRoutes). While the pod is starting and no required copied bucket is missing,
	// /healthz reads the selection bucket's sentinel through startingClient, once that client
	// connects (startingHealth).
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
	v1Handler := v1API(apiAuthConfig, v1Gate)
	mux.Handle("/v1", v1Handler)
	mux.Handle("/v1/", v1Handler)
	// /readyz says whether /v1 can serve: it is the path a load balancer's health check reads (the
	// edge's), so a starting pod takes no request before its /v1 can serve one, and a pod whose bus
	// is down takes none until it is back (readyzHandler). /healthz stays as it is for the probes
	// that read it.
	mux.HandleFunc("/readyz", readyzHandler(v1Gate, &v1Deps))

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

	// Phase 5: Connect to NATS, for as long as NATS takes to answer. The shared listener owns
	// ENVOY_NOTIFICATIONS: its client ensures the stream on this connect and after every
	// reconnect, at the deployment's replica count and byte limit (listenerStreamOptions), and
	// leaves as it is a stream that a newer build stamped with a higher generation
	// (bus.ConnectOwningStream). The start waits out a refusal of its credential at the connect for
	// up to listenerCredentialWait (start), as a hub that has yet to reload a new nkey refuses it:
	// /livez answers 204 meanwhile and /healthz 503 naming the refusal. An edge listener owns no
	// stream: its start reads it in place of the reconcile, waits out a refusal of the connect or of
	// that read alike, and tries the read again, live and not ready, while the server holds no
	// stream, refuses the read under the grant past that wait or does not answer it
	// (connectListener, streamReader.present). From here until /v1 serves, each failure of the start
	// ends it, waits out the cluster's state, the grant, the account's or the server's state or the
	// credential, or waits for NATS by the start rule (cmd/listener/README.md, "Start").
	client := connectListener(cfg, edge, instance, logger, start)
	startingClient.Store(client)
	// starting is the context the bucket opens below run under, and it is context.Background() on
	// purpose: do not replace it with a context a signal ends. Each open waits on the cluster until
	// it answers (a bucket's create, a raise's copies, a member applying a create, a stream's
	// leader: bus.EnsureKeyValue), and what bounds one open is the start's hang guard per
	// bus.EnsureKeyValue call: bus's startHangGuard, 36 s, in a deployed build, three times the
	// slowest wait measured under load from a raise's answer until its stream had a leader and
	// every copy was current, and storeRequestWait() on the start's client (bus.WithStartHangGuard,
	// natsStart.options) in a test build that sets storeRequestWaitBuild. An open the guard ends
	// failed for want of NATS (natsConnectionError reads the guard's context.DeadlineExceeded), so
	// openSpentProofBucket, openStartStore and openDeliveryLease try it again every startRetry while
	// /healthz answers 503 "starting", and one the server answers from its cluster's state after
	// the start rule's backoff (start_rule.go). A signal needs no context here: this process
	// installs no handler for SIGTERM or SIGINT until signal.NotifyContext makes stopping below, so
	// until then the signal's default action ends the process at once, wherever the start is.
	// Making stopping here instead would change that for the whole start, the NATS connect and the
	// cache warm-ups included, into an ordered shutdown of a start not yet serving.
	starting := context.Background()
	// The spent-proof bucket, before anything of /v1 can be served. Every listener opens it,
	// whether or not it takes broker tokens, so an edge listener, whose grant creates no bucket,
	// finds the one a full listener of this build made. The start waits here until the bucket is
	// open, and never exits while NATS does not answer its open, answers it from the cluster's
	// state or refuses it under the grant (openSpentProofBucket): /healthz answers 503 "starting"
	// and /livez 204 meanwhile, /v1 stays unopened, and every broker-token presentation is answered
	// 503 by the closed /v1 gate before its credential is read (v1API: "service starting", or
	// "refilling" to the two list reads), so no token is accepted without the check of its proof,
	// and no spent proof is recorded anywhere this listener's other replicas cannot see it.
	openSpentProofBucket(starting, client, logger, grantName(edge), brokerTokenAuth, cfg.NATSReplicas, len(trustedProxies) > 0)
	consumer := bus.ListenerDurable(cfg.MachineID)
	// The durable is checked here, before the cache warm-ups below (up to 30 s each), so a refused
	// one ends the start within the NATS connect: no pod could receive from it, and nothing serves
	// yet, so the start ends at once. A lookup that fails is left to the receive loop, which retries
	// it, a read the NATS grant refuses included: that loop names the refusal at ERROR on each retry
	// and keeps the pod unready while it lasts (durableReceiver.prepare).
	if _, err := listenerDurable(starting, client, consumer); errors.Is(err, errListenerDurableRefused) {
		logger.Error(durableRefusedLine, slog.String("error", err.Error()))
		client.Conn.Close()
		os.Exit(1)
	} else if err != nil {
		logger.Warn("durable consumer check failed; the receive loop retries it", slog.String("consumer", consumer), slog.String("error", err.Error()))
	}
	// The delivery lease makes one pod of this machine id its deliverer and every other a standby
	// (lease.go). It is created here, after the durable check so a refused start opens no bucket,
	// and started once /v1 serves and the shutdown can release it. A pod that opened the bucket
	// has the grant for it, so its keeper raises that bucket to the deployment's copies every
	// period too (bus.Client.KeepBucket): naming it at the connect would have a pod whose grant
	// lacks it, which delivers without a lease, refused on it every period instead. Such a pod
	// keeps the way to open the bucket on the lease's connection and joins the lease once a grant
	// lets it open the bucket (joinDeliveryLease, below); podLease is the lease from whichever of
	// the two, and what reads the lease outside the receive loop reads it there, so it follows the
	// join (durableReceiver.lease has the order a join publishes its lease in).
	//
	// An edge listener opens no lease and dials no lease connection: its grant holds no call of the
	// listener state bucket (natsgrant.Edge), so every request of that connection would be refused,
	// and none is ever granted to join on. It delivers as a listener without a lease does, the
	// machine's one deliverer, receiving from the durable only while no other subscriber holds it,
	// with its ledger and last-seen times in process: one edge pod runs per machine id.
	var deliveryLease *lease
	var leaseOpen leaseBucketOpen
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
	// The copied buckets, before any store opens: no listener creates one (missing_buckets.go), so
	// a start that finds one missing waits here, every route behind its starting gate answering
	// 503 and /healthz naming the bucket, until the operator's `envoy-infra buckets` creates it -
	// every one but the known-session bucket (optionalCopiedBucket), which this wait does not read.
	// Each store below opens through openExisting, which waits here again for a bucket deleted
	// between this wait and its open, rather than ending the start.
	// No configuration makes the listener create one: a test or a dev rig provisions its own
	// server before it starts the listener (internal/bus/bustest, the fixturebuckets command).
	// The copied buckets this listener opens, which the start's wait and every self-health tick
	// read: the CI state bucket only beside the GitHub webhook route, the one route whose start
	// opens the CI store below, so ciStore is set exactly when this names it.
	copied := listenerCopiedBuckets(webhookCfg.GitHub != nil)
	awaitBuckets := func() error {
		return awaitCopiedBuckets(starting, logger, client.JS(), copied, missing)
	}
	if err := awaitBuckets(); err != nil {
		log.Fatalf("await the copied KV buckets: %v", err)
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
			log.Fatal(err)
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
		ciStore = openStartStore(client, logger, grantName(edge), "CI store", []string{bus.CIStateBucket}, cfg.NATSReplicas, func(conn *nats.Conn) (*cistore.Store, error) {
			return openExisting(awaitBuckets, func() (*cistore.Store, error) {
				return cistore.Open(starting, conn, logger, cistore.WithReplicas(cfg.NATSReplicas), cistore.WithTTL(bus.CIStateBucketMaxAge), cistore.WithVerify(verify), cistore.WithMergeWindowApp(mergeWindowApp), cistore.WithMergeBotApp(mergeBotApp))
			})
		})
		// The CI lane's stream, before the webhooks open, by the start rule (openCIEventsStream):
		// the start waits here while NATS does not answer its read or create, or the grant, the
		// cluster's state or the hub refuses it, rather than answering every CI-lane delivery 503.
		// A topology table that declares no such stream is the listener's code, and ends it.
		if webhookCfg.GitHub.CILane {
			row, declared := ciLaneRow()
			if !declared {
				logger.Error(webhook.CILaneEnvVar+"=on: the topology table declares no "+topology.CIEventsStream+" stream", slog.String("stream", topology.CIEventsStream))
				client.Conn.Close()
				os.Exit(1)
			}
			openCIEventsStream(starting, client.APIRequester(), row, logger)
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
		mergeStateReady = newMergeStateReadiness()
		mergeStateObserver = mergeStateReady
	}
	openWebhooks(webhookGate, hooks, publisher, ciLane, ciStore, mergeStateObserver)
	logger.Info("envoy-listener webhooks open (NATS connected)")

	// The registry and its cache watcher log through the listener's own handler, so its warm-up
	// and its reaper cycles are JSON records with this machine's id. Never slog.SetDefault
	// instead: see store.WithLogger for the CloudWatch filters that breaks. A role claim's grace
	// counts from the machine's service start, the delivery lease record's service_since, which
	// every pod reads alike; a listener with no lease takes its own start (store.WithServiceSince),
	// until it joins the lease. Each old-form name a caller gives the registry is counted on
	// legacySubjects (store.WithLegacySubjectCounter).
	registryOptions := []store.OpenOption{store.WithReplicas(cfg.NATSReplicas), store.WithLogger(logger.Slog()), store.WithLegacySubjectCounter(legacySubjects),
		store.WithRequestWait(storeRequestWait()),
		store.WithReaperCounters(checkCounters.reaper()),
		store.WithServiceSince(func() time.Time {
			if l := podLease.Load(); l != nil {
				return l.Status().ServiceSince
			}
			return time.Time{}
		})}
	registry := openStartStore(client, logger, grantName(edge), "interest registry", []string{bus.InterestBucket, bus.RoleClaimBucket}, cfg.NATSReplicas, func(conn *nats.Conn) (*store.Registry, error) {
		return openExisting(awaitBuckets, func() (*store.Registry, error) {
			return store.Open(starting, conn, registryOptions...)
		})
	})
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
	// holds, and /v1 opens for the routes that do not need the interest copy. /healthz answers
	// "starting" until that copy's first read completes (interestCopyRead), so the pod is not Ready
	// meanwhile, and then reports the role claim view as degraded and the buckets themselves while
	// NATS recovers.
	cacheReadyCtx, cacheReadyCancel := context.WithTimeout(context.Background(), 30*time.Second)
	if err := registry.WaitForCacheReady(cacheReadyCtx); err != nil {
		logger.Warn("interest or role claim cache warm-up did not complete; serving with possibly empty cache",
			slog.String("error", err.Error()))
	}
	cacheReadyCancel()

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
		log.Fatal(err)
	}
	// The two reaper loops below run on periods of their own: what the session reaper decides is
	// what the role claim reaper waits for, but each pass costs something different and a gone
	// holder's role is not freed sooner than the deployment means it to be (the two defaults say
	// why). Both run on the pod holding the delivery lease alone (holderLoops).
	sessionReapInterval, err := envconf.PositiveDuration(logger.Slog(), os.LookupEnv, "ENVOY_SESSION_REAP_INTERVAL", defaultSessionReapInterval)
	if err != nil {
		log.Fatal(err)
	}
	roleClaimReapInterval, err := envconf.PositiveDuration(logger.Slog(), os.LookupEnv, "ENVOY_ROLE_CLAIM_REAP_INTERVAL", defaultRoleClaimReapInterval)
	if err != nil {
		log.Fatal(err)
	}
	// The session consumer sweep's period, the bound on how long a session that ended without
	// deregistering keeps its consumer (startSessionConsumerSweep, session_consumer_sweep.go).
	// It is neither reaper's: what it waits for is the state the session registry answers, and a
	// pass of it frees a slot of the stream's consumer cap rather than taking anything away from
	// a session. Like them it runs on the pod holding the delivery lease alone (holderLoops).
	sessionConsumerSweepInterval, err := envconf.PositiveDuration(logger.Slog(), os.LookupEnv, "ENVOY_SESSION_CONSUMER_SWEEP_INTERVAL", defaultSessionConsumerSweepInterval)
	if err != nil {
		log.Fatal(err)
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
	}
	sessions := openStartStore(client, logger, grantName(edge), "session registry", []string{bus.SessionBucket}, cfg.NATSReplicas, func(conn *nats.Conn) (*session.SessionRegistry, error) {
		return openExisting(awaitBuckets, func() (*session.SessionRegistry, error) {
			return session.OpenSessionRegistry(starting, conn, sessionOptions...)
		})
	})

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

	// The last-seen bucket (bus.LastSeenBucket) holds every session's `seen.` record, the one
	// answer every pod of the fleet gives for a lapsed session's last_seen. Its open follows the
	// registry, whose TTL its age follows (lastSeenAge), and runs on the bus client's connection
	// in a loop of its own that never ends the process and holds back nothing of the lease: the
	// lease's open above came first and the lease join waits on no try of it. Each try the NATS
	// grant, the cluster's state or the account's state refuses, and each other failure, is tried
	// again after its own wait (startLastSeenBucket); the try that opens it gives the registry the
	// bucket (session.SessionRegistry.SetLastSeenBucket) and has the keeper keep it
	// (bus.Client.KeepBucket), so a pod whose grant lacks it is not refused on it every period.
	// Until then the registry keeps last-seen times in its own process. The start waits for the
	// first try to end before /v1 opens (lastSeenTried, below), which lastSeenOpenBound bounds, so
	// a healthy start has the bucket before the first registration, and a pod whose first try
	// failed serves all the same. The loop runs under a context the shutdown ends
	// (listenerParts.stopLastSeen).
	//
	// An edge listener opens none: its grant holds no call of the bucket (natsgrant.Edge), so it
	// keeps last-seen times in process, as it keeps its ledger.
	lastSeenCtx, stopLastSeen := context.WithCancel(context.Background())
	var lastSeenTried <-chan struct{}
	if edge == nil {
		lastSeenTried = startLastSeenBucket(lastSeenCtx, client, cfg.NATSReplicas, sessions, logger)
	} else {
		logger.Info(lastSeenNotOpenedLine, slog.String("bucket", bus.LastSeenBucket))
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
		session.WithKnownSessionCensusView(censusConfig.Enabled),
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
	censusCtx, stopCensus := context.WithCancel(context.Background())
	go absence.Run(censusCtx, sessions, known)
	client.AddDrainHook(func(context.Context) { stopCensus() })

	ledger, joining := newDeliveryLedger(deliveryLease, cfg.MachineID, deliveryHandlingLimit)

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

	// Phase 6: Open the role lane and /v1 onto the stores, then start the lease and the durable's
	// receive loop.
	// One hand-off serves the three paths that find no session to deliver to: a send's, a role
	// publish's (both on /v1) and an agent subject's on the bus. An edge listener hands nothing
	// off, as it reports no wake: its grant may not publish the hand-off subject
	// (listenerwire.LegionHandoffSubject, natsgrant.Edge), so each of those paths answers there as
	// it did before the hand-off existed.
	var handoff *legionHandoff
	if edge == nil {
		handoff = &legionHandoff{client: client, registry: registry, sessions: sessions, agents: legionAgents, logger: logger}
	}
	// The durable lane's wait for the ledger's connection reads the lease the pod holds or stands
	// by under now (podLease), so it follows the join and each connection the lease dials again
	// (ledgerConnected). An edge listener opens no lease, and its ledger stays in process, so it
	// waits for none.
	var leaseNow func() *lease
	if edge == nil {
		leaseNow = podLease.Load
	}
	deliveryConfig := listenerDeliveryHandlerConfig{
		client:                client,
		edge:                  edge,
		forwardRole:           startRoleForward(client, clock.Real()),
		registry:              registry,
		sessions:              sessions,
		known:                 known,
		machineID:             cfg.MachineID,
		ledger:                ledger,
		ledgerReconnected:     ledgerConnected(leaseNow),
		logger:                logger,
		messagesReceived:      messagesReceived,
		messagesDelivered:     messagesDelivered,
		messagesNAKed:         messagesNAKed,
		deliveryDuration:      deliveryDuration,
		roleKeptExpired:       roleKeptExpired,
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
		// the life of the process, shared by construction by every handler built from this one
		// value below - the role lane's and the durable's, which the receive loop keeps across
		// every resubscribe and every take-over of the lease - so no handler opens a second budget
		// beside the first (unplaceableDeferrals, unplaceable_delivery.go). Its slots and marks
		// last as long as the longer of the two waits asks (unplaceableDeferralExpiry).
		deferredUnplaceable: newUnplaceableDeferrals(max(unplaceableRetryWindow, consumerCopyHold)),
		// One guard per role for the life of the process, held for a whole handover of that
		// role's kept lane, so the handovers the claim route, a keep, a registration that makes a
		// holder live again and the sweep start never walk the lane together, and the sweep can
		// tell a lane this listener is draining already (roleKeepGuards, role_keep.go). Every
		// handler and route built from this one value shares it, as they share the set above.
		roleKeepDrains:      newRoleKeepGuards(),
		followedWakes:       &followedWakeMemo{},
		handoff:             handoff,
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

	// Every session takes its messages from a session consumer this listener manages on a
	// connection of its own (bus.ConnectSessionConsumers), and its relay needs a reply inbox to
	// answer frames on. There is nothing left to fall back to, so the start waits until both are
	// open, by the start rule (openStartConnection): a listener that served without them would
	// refuse every registration. They open before the role lane, so a nats-server release the
	// listener refuses, which the connection asks of its server as it opens, leaves the pod
	// delivering nothing at all: no role message is forwarded, no frame relayed, and /v1 stays
	// closed. An edge listener's connection names its inboxes under the edge's prefix and reads
	// its buckets by stream message gets (edgeGrant.connectOptions).
	//
	// The threshold the server removes an idle session consumer after is derived from this
	// deployment's own windows first and given to that connection, so every consumer the
	// listener creates carries one that stands above its own sweep's worst bound: the session's
	// record leaving the bucket, then one sweep interval. A deployment that keeps session
	// records for longer than the default windows would otherwise have the server remove a
	// consumer the listener's own delete had not reached, and with it the only record of where
	// that session's delivery stopped (inactiveThresholdFor, bus.ConnectSessionConsumers).
	inactiveThreshold := inactiveThresholdFor(sessions, sessionReapInterval, sessionConsumerSweepInterval)
	// A failed attempt closes the consumer connection because the next relay uses a new inbox.
	var delivery *sessionDelivery
	rewrites := newSessionRewrites(sessions, clock.Real(), checkCounters.SessionConsumerRepairRewrites, logger)
	relays := openStartConnection(logger, start, "session consumer connection failed; retrying",
		"session consumer connection failed: every session is delivered through a consumer of its own", relayRepliesRefusedLine,
		func() (*sessionRelays, error) {
			var err error
			if delivery, err = startSessionDelivery(cfg, inactiveThreshold, client, logger, edge, start); err != nil {
				return nil, err
			}
			delivery.checkCounters = checkCounters
			delivery.rewrites = rewrites
			delivery.registrationCallBudget = storeRequestWait()
			relays, err := startSessionRelays(delivery, deliveryConfig)
			if err != nil {
				delivery.close()
			}
			return relays, err
		})
	deliveryConfig.consumerGrant.set(delivery.holdsConsumerGrant)
	deliveryConfig.consumerGrant.setRefused(delivery.grantRefused)
	// A relay of this pod restarts a session's consumer at its ack floor only once a former holder
	// that released the lease has had its settle bound (lease.FormerSettleWait): until then that pod
	// may still be acking a frame the session answered, which this one would otherwise publish
	// again. Nor, while a term that subscribed beside a binding has not read the standby mark of a
	// pod that delivered without a lease there, or besideCap has not passed (lease.BesideWait): that
	// pod's relays may still act on the consumer. A pod without a lease waits for nothing until it
	// joins one.
	relays.restartWait = func() time.Duration { return relayRestartWait(podLease.Load()) }
	// The consumer naming mode's start steps run once the session consumers have connected and
	// before any receive term creates, corrects or subscribes to the durable (startConsumerNaming):
	// in the fixed mode they gate the session consumers' connection and the main client on the
	// selection bucket's cutover marker, and a reconnect that finds the store converted ends the
	// process (converted).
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
	// An edge listener serves its sessions' relay sockets on a NATS connection of the sockets'
	// own, as the main client's but for its name, whose slow consumers stay off the main
	// connection's last error (confirmPublished reads it), opened by the start rule
	// (openStartConnection) as the session consumers' is; every other listener serves none.
	var sockets *relaySockets
	if edge != nil {
		socketsClient := openStartConnection(logger, start, "relay socket connection failed; retrying", "relay socket connection failed", relaySocketsRefusedLine, func() (*bus.Client, error) {
			return bus.Connect(cfg.NATSURLs, append(append(edge.connectOptions(), bus.WithName("envoy-relay-sockets"), bus.WithSilentCutDetection()), start.options()...)...)
		})
		sockets = newRelaySockets(socketsClient, brokerTokenAuth, logger)
	}
	// An edge listener reads the repositories its projects' issues resolve to from the broker's
	// GET /v1/project-repositories, with its own broker account, and its relay holds every GitHub
	// frame to them. It is set before the relay relays anything, which it does only once this task
	// serves its machine's receive term (below).
	var repositories *edgeRepositories
	if len(cfg.EdgeProjects) > 0 {
		repositories = newEdgeRepositories(brokerConfig.BrokerURL, brokerConfig.account(), cfg.EdgeProjects, newEdgeWithheldCounter(met), logger)
		relays.repositories = repositories
		sockets.repositories = repositories
		// The first read of every project's answer is made before /v1 serves, so a relay socket
		// this replica opens judges a GitHub frame by a fresh answer from its first frame, rather
		// than waiting for the refresh loop, which starts only with this task's receive term
		// (holderLoops). A read that fails keeps no answer, each read is bounded
		// (edgeRepositoryReadTimeout), and a socket answers a GitHub frame it cannot judge nak
		// (relaySocket.withhold), so the relay sends it again.
		repositories.refresh(context.Background())
	}

	lane := startRoleLane(cfg, edge, coreNATSDeliveryHandler(deliveryConfig), roleForwards, met, logger, start)
	met.NewGaugeFunc("envoy_role_forwards_outstanding", "Role forwards queued behind their holder or waiting for their outcome", func() int64 {
		return int64(roleForwards.outstanding())
	})

	// Each pod serves /v1 before it holds the durable. Its authorization view cannot wait for a term.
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
	// The parts a shutdown ends, gathered once: every end of a start that serves /v1 passes them
	// to shutdownListener.
	parts := listenerParts{
		server:       server,
		client:       client,
		lane:         lane,
		delivery:     delivery,
		relays:       relays,
		sockets:      sockets,
		caches:       caches,
		known:        known,
		stopWakes:    stopWakeReports,
		stopLastSeen: stopLastSeen,
		rewrites:     rewrites,
		handovers:    deliveryConfig.roleKeepDrains,
		stopPrivate:  stopPrivate,
		privateDone:  privateDone,
	}

	// From here a SIGTERM or SIGINT is an ordered shutdown: /v1 serves from the next step, and the
	// lease is released on the way out. Before here, during the NATS connect and the cache
	// warm-ups, a signal ends the process at once.
	stopping, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	// The live window the session registry runs with: what the role claim reaper weighs a
	// standing claim's renewal against, read from the registry itself so the two can never be
	// configured apart. The role routes read it from that same registry when they weigh a claim
	// (roleSetHandler, through session.SessionRegistry.Windows).
	sessionLive, _ := sessions.Windows()

	ciDebounce := envconf.Duration(logger.Slog(), os.LookupEnv, "ENVOY_CI_DEBOUNCE", 5*time.Second)
	receiver := newDurableReceiver(durableReceiverOptions{
		client:   client,
		consumer: consumer,
		handle:   jetStreamDeliveryHandler(deliveryConfig),
		// The term elects the pod that relays its machine's session consumers: that ends with it.
		relays: relays,
		// The copies the handler holds for their sessions' consumers, which a settle hold counts as
		// in hand while their hold runs: the durable path delivers them to nobody.
		consumerHolds: func(since time.Time) []uint64 {
			return deliveryConfig.deferredUnplaceable.consumerHoldsWaiting(since, deliveryConfig.copyHold())
		},
		// A durable refused after the check above (an operator changed it since) can never be
		// received from, so the listener stops, as that check stops a start.
		refused: func(err error) {
			logger.Error(durableRefusedLine, slog.String("error", err.Error()))
			_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
		},
		logger: logger,
		timing: productionReceiveConfig(),
	}, deliveryLease)
	// A replaced connection invalidates the subscription; the receive loop subscribes again on the
	// connection the client now holds.
	client.AddReconnectHook(receiver.reconnected)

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
		receiver:      receiver,
		streamName:    bus.Stream,
		wakes:         wakes,
		delivery:      &deliveryConfig,
		confirmed:     dedupe.New(10 * time.Minute),

		sendsToUnresponsive: sendsToUnresponsive,
		wakesWithoutProject: wakesWithoutProject,
		senderLimit:         senderMessageLimit,
		dispatchPrincipal:   dispatchPrincipal,
		relaySockets:        sockets,
		repositories:        repositories,
		privateProjects:     private,
		repositoryWarnings:  &repositoryWarningCache{},
		// A test build's registration budget (storeRequestWait); 0 in every deployed build, which
		// keeps the route budget.
		registrationBudget: storeRequestWait(),

		keepRoleWithoutSourceSession: keepRoleWithoutSourceSession,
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
	var kvLoopsDone []<-chan struct{}
	if mergeStateReady != nil {
		go mergeStateReady.open(wakesCtx, mergeState, func(ctx context.Context) error {
			return mergestate.Open(ctx, client, cfg.NATSReplicas)
		}, logger.Slog())
		kvLoopsDone = append(kvLoopsDone, mergeStateReady.opened)
		loops.mergeState = mergeStateReady
	}
	// A healthy first open lets registrations write shared last-seen times immediately.
	// If it fails, keep serving from the process cache while the open retries.
	if lastSeenTried != nil {
		<-lastSeenTried
	}
	openV1Routes(v1Gate, ready, &v1Deps, cfg.MachineID, logger, listeningAt)

	if deliveryLease != nil {
		deliveryLease.Start(context.Background(), receiver.receiveUp)
	}
	receiver.Start(loops.start)
	// A pod whose grant refused the listener state bucket at its start delivers without a lease,
	// and joins its machine's lease once a grant lets it open the bucket (startLeaseJoin). An edge
	// listener, which dialled no lease connection, joins none.
	if joining != nil && leaseOpen != nil {
		startLeaseJoin(receiver, leaseOpen, client, &podLease, joining, cfg.NATSReplicas, cfg.MachineID, instance, logger)
	}
	deps.Store(ready)
	logger.Info("envoy-listener ready (NATS connected)")

	if edge == nil {
		startListenerReadyReports(wakesCtx, client, logger, listenerReadyInterval)
	}

	// Phase 6b4: Log the old-form counter and the start-time gauge, now and every
	// legacySubjectsLogInterval, for legacy-subjects-gate.sh's reader of a listener in a cluster,
	// who may read this pod's log and not its /metrics (startLegacySubjectsLog). Every pod of the
	// machine logs its own, the standby included, since each counts only the names it read. It
	// runs under the wake reports' lifetime, which the shutdown ends (parts.stopWakes).
	startLegacySubjectsLog(wakesCtx, logger, met, legacySubjectsLogInterval)

	// Phase 6c: Keep transient JetStream timeouts observable without restarting
	// the listener. Terminal watcher/consumer failures are rebuilt immediately;
	// after three failed recovery intervals, SIGTERM enters the bounded shutdown
	// path and exits non-zero for Docker to replace the listener. Only the pod receiving the
	// durable checks it. Every pod's probe checks its caches and its own role lane
	// (checkSelfHealth; an edge listener holds none), so a standby runs on for as long as its
	// caches answer: a role lane fault restarts no pod. The durable probe and a rebuild's
	// resubscribe run under monitorCtx, each JetStream read included, so the shutdown's
	// monitorCancel cuts a read the server has not answered and the 10 s shutdown budget is held
	// by neither.
	monitorCtx, monitorCancel := context.WithCancel(context.Background())
	probeDurable := func() error { return receiver.probe(monitorCtx) }
	monitorDone := make(chan struct{})
	go func() {
		defer close(monitorDone)
		runSelfHealthMonitor(
			monitorCtx,
			clock.Real(),
			logger,
			func() error {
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
				return rebuildListenerDependencies(monitorCtx, client, caches, probeDurable, receiver.resubscribe)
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
		stop:        monitorCancel,
		monitorDone: monitorDone,
		receiver:    receiver,
		kvLoopsDone: kvLoopsDone,
	})
}

// startSweep runs pass at each instant whose time since the epoch, less phase, is a whole number
// of intervals (untilPhase), which is the loop every backstop sweep of the listener runs: the kept
// role lanes' (startKeptRoleSweep) and the session consumers' (startSessionConsumerSweep). phase,
// below interval (sweepPhase), is where in each interval of the clock the sweep's passes fall, so
// two listeners pass at their own phases whenever each started, and one that restarted, or whose
// receive term began again, passes where it passed before; its first pass is inside its first
// interval. A pass that outlasts an interval is followed by the next instant of its phase, and the
// ones it overran are not made up. It runs under the context the holder-only loops run under and
// returns a channel closed once its goroutine has returned, as they do (store.Registry.StartReaper),
// so the end of this pod's receive term ends it and waits for a pass in flight (holderLoops,
// waitLoops); a term that ends between passes runs no other. A pass that is still running when ctx
// ends is not cut short by this loop: each pass watches ctx itself and the term's end waits for it,
// up to holderLoopsStopWait, so a sweep ends between two of its own calls rather than inside one.
// It reads the time and waits for each instant on clk, the real clock in production and a fake a
// test moves past each instant (TestTwoListenersStartedTogetherSweepOutOfPhase; startKeptRoleSweep
// passes cfg.clk, the clock its configuration's bounds and pauses run on).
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

// The receiver joins work from the active delivery term before stopListener drains NATS.
type listenerLoops struct {
	stop              func()
	monitorDone       <-chan struct{}
	receiver          *durableReceiver
	kvLoopsDone       []<-chan struct{}
	beforeKVLoopsWait func()
}

// listenerParts are the parts of a started listener that shut down: server is the /v1 HTTP server,
// client the main bus connection, lane the role lane, delivery the session-consumer connection,
// relays the relay of its consumers (nil when it does not run), sockets an edge listener's relay
// sockets (nil on every other listener), caches the KV caches whose watchers are retired last,
// stopWakes ends the wake reports still retrying, the liveness report and the old-form counter's
// log line (wakeReporter, startListenerReadyReports, startLegacySubjectsLog), and stopLastSeen
// ends the last-seen bucket's open while it still tries the bucket (startLastSeenBucket).
type listenerParts struct {
	server   *http.Server
	client   *bus.Client
	lane     roleLane
	delivery *sessionDelivery
	relays   *sessionRelays
	sockets  *relaySockets
	caches   []listenerCache
	// known is the known-session store, whose watcher is retired with the caches' but which is
	// none of them (listenerDeps.known); nil on a listener with no store, which retires nothing.
	known        *session.KnownSessions
	stopWakes    func()
	stopLastSeen func()
	rewrites     *sessionRewrites
	// handovers counts the kept-lane handovers, which the whole stop cancels and joins before the
	// clients they write through drain: end cancels those startHandover started, and the receive
	// stop cancels the holder-only sweep's context.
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
	// The receiver and HTTP stop share this bound; the hand-back can use it all.
	// The edge socket close can add a second, covered by the edge's unused role-lane drain.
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
	// 30 s after the pre-stop wait.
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

// shutdownListener is the ordered shutdown every end of a start that serves /v1 comes to: a
// SIGTERM or SIGINT (stopping), the listener's own SIGTERM included, or a fatal error, the HTTP
// server's Serve failing (fatal). The listener sends itself SIGTERM for a durable refused after
// the start (durableReceiverOptions.refused), and the self-health monitor sends it once it gives
// up: a terminal failure still there after threshold rebuilds, or a client read as disconnected
// for disconnectedFailureThreshold probes in a row (runSelfHealthMonitor's terminate). It exits
// non-zero so the runtime's restart policy restores the listener.
func shutdownListener(logger *logging.Logger, parts listenerParts, loops listenerLoops) {
	stopListener(logger, parts, loops)
	os.Exit(1)
}

// stopListener is the listener's ordered stop, which returns once every part has stopped or its
// bound has ended, so a test stops a listener's parts in-process (shutdownListener exits after
// it).
func stopListener(logger *logging.Logger, parts listenerParts, loops listenerLoops) {
	// 1. Stop the self-health monitor, the wake reports retrying off their callers' paths, and the
	// last-seen bucket's tries: each holds its goroutine for minutes otherwise, and a report or a
	// bucket open sent into a draining connection reaches nothing. Each is a context cancel and
	// waits on nothing, so none spends any of the budget below. Close handover admission and
	// cancel the context of every handover startHandover started. The receive stop below cancels
	// the holder-only sweep's context. Every admitted handover is already counted and is joined
	// below, even if its goroutine starts later, while its clients are still open.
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
	if parts.stopLastSeen != nil {
		parts.stopLastSeen()
	}
	if parts.stopPrivate != nil {
		parts.stopPrivate()
	}
	parts.handovers.end()

	// 2. Stop receiving the durable, inside stopHTTPGrace, the budget the relays and the HTTP stop share:
	// the term's end stops this pod's session relays (durableReceiver.end), the holder-only
	// loops stop, the handler takes no more messages, the message in hand gets inflightGrace
	// (3 s) before its handling is cancelled and it is NAKed, with a second for the handler to
	// return, every message not handled is NAKed with a delay for the next holder, and the lease
	// is marked released, so a standby takes the lease at its next poll; the subscription then
	// stays until the standby receives, at least 1.25 s after the release (lingerUntaken and a
	// poll, the floor that holds the deliver subject while the standby subscribes) and up to
	// lingerMax (3 s) after the NAKs, then drains (2 s) and, when the whole hand-over went
	// through, writes the lease's clean-hand-back mark, one bucket call of 2 s at most, which
	// ends the standby's settle hold at 3 s (durableReceiver.handBack): 11 s at most, and
	// 12.25 s (handBackMax) when the flush (1 s) and the release (2 s) both run to their bounds
	// and leave that floor past the cap. The relays' own settle is not in that sum: the term's
	// end only cancels them, and step 3 below waits for it. This budget bounds none of those
	// waits: it is how long this shutdown waits for the receive stop. Past it the shutdown goes
	// on to the relays and the HTTP stop with no time left, then to the NATS drains below and
	// os.Exit(1), while the hand-back may still be running. The listener's own shutdown, not the
	// runtime's kill, cuts that hand-back off: client.Drain ends the subscription of a hand-back
	// still lingering or draining, and os.Exit(1) ends only a mark write still in flight on the
	// lease's own connection. So a longer grace period in the runtime keeps no mark, and the next
	// holder then holds until its messages settle or its 7 s cap, as it does after any stop that
	// wrote none. HTTP keeps serving meanwhile.
	shutdownCtx, cancel := context.WithTimeout(context.Background(), stopHTTPGrace)
	defer cancel()
	loops.receiver.Stop(shutdownCtx)

	// 3. The session relays: publish no frame and ack nothing more. Each relay the term's end stopped
	// first gives the frame it had unanswered relaySettleGrace (0.75 s) to be answered and acks it
	// (sessionRelays.settleStoppedFrames), so the pod taking over does not publish it again; this step
	// waits for that, out of what the receive stop left of the budget. Each relay then returns to the
	// server, with a nak, every message it still holds (sessionRelays.release), the frames the settle
	// left in doubt among them, so the machine's pod that receives the durable next is delivered them
	// at once, not after their ack wait. The naks go out only until that pod may act on a session's
	// consumer: the wait it keeps after this pod's release (sessionRelays.handOverLeft,
	// lease.UntilHandedOver); what they leave, its restart at the ack floor sends once more. The
	// settle's acks of what the session answers done go out whatever that bound says. Past the
	// budget the stop warns and the shutdown goes on, and a run still going may publish, have a
	// frame acked or nak what it holds (sessionRelays.stop).
	parts.relays.stop(shutdownCtx)
	// An edge listener's relay sockets close next, each with 1012, on which its client opens it
	// again at once on another replica, and every upgrade after it is refused. They stay open
	// through the relays' settle above, since an edge session answers its frames over its socket
	// alone, and close before the HTTP server's shutdown, which does not wait for a hijacked
	// connection, so nothing else would close them. The close takes no context: it waits up to
	// relaySocketCloseGrace whatever the steps above left of stopHTTPGrace (stopHTTPGrace says
	// what that costs).
	parts.sockets.stop()

	// 4. HTTP server - stop accepting new requests, drain in-flight, within what is left of the
	// budget.
	if err := parts.server.Shutdown(shutdownCtx); err != nil {
		logger.Warn("http shutdown error", slog.String("error", err.Error()))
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

	// 5. NATS — wait (within the same deadline) for a self-health rebuild the monitor may still be
	// running, so nothing re-subscribes or re-watches during the drain. Retire every cache's KV
	// watchers, so their end reads as the shutdown it is rather than a watcher failure, and a
	// reconnect hook still running cannot arm a new one; then drain in-flight deliveries without
	// reconnecting, end the retired watchers and delete their consumers (endListenerKVWatchers, the
	// drain hook main adds), and drain the connection, but never let a blocked NATS request pin the
	// process after its HTTP listener is gone.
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
	// 10 s for the deliveries in their handlers and the hooks' 3 s on top (bus's drainHookReserve):
	// with the 10 s the receive stop, the relays' settle and the HTTP stop share and the role
	// lane's 5 s side by side, 28 s, inside every runtime's 30 s.
	if err := parts.client.Drain(stopClientDrain); err != nil {
		logger.Warn("nats drain error", slog.String("error", err.Error()))
	}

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
