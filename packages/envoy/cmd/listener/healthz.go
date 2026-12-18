package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
)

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

// healthzDeadline bounds one /healthz answer. A dependency that has not answered when it passes
// makes the answer 503, so a readiness probe whose own timeout is longer always gets an answer.
const healthzDeadline = 5 * time.Second

// healthAnswer is one /healthz answer: its HTTP status and its JSON body.
type healthAnswer struct {
	code int
	body listenerwire.Health
}

// healthzHandler is the listener's /healthz, the readiness answer of every pod of a machine id,
// except while the start waits out a refusal of its NATS credential, when natsStart.healthz
// answers 503 in its place. Before main publishes deps it answers 503 "waiting" while the start
// waits for a required copied bucket it found missing (waitingForBuckets), which it does before it
// opens the stores, so waiting is answered before not_ready and starting. It answers 503 "starting"
// until main publishes deps, which it does once NATS is connected, the webhook and /v1 gates are
// open and the receive loop has started, and until the interest copy has completed its first read
// of its bucket since the process started (interestCopyRead), which a later read of it does not
// undo. In the fresh consumer naming mode a pod that would answer "starting" while its selection
// state refuses every call answers 503 "not_ready" instead, naming the selection bucket and why
// (startingHealth, startingSelectionHealth).
// Then it answers 200 "healthy" once every dependency answers, naming this pod's "role": "active"
// while it receives the durable (it holds the lease and is subscribed, or it runs without a lease
// and receives), with the durable's lag (num_pending, num_ack_pending), or "standby" otherwise,
// naming the holder in "active_instance" when the lease record names one and, while it holds the
// lease but does not receive yet, what it waits for in "receive". A pod that is the machine's
// deliverer and does not receive yet - it holds the lease, or runs without one, or has read no
// holder at all - is 200 "degraded" rather than healthy, however well its dependencies answer:
// nothing of the durable reaches a session until it receives. It stays ready, since a readiness
// probe that takes any 200 keeps routing /v1 to it, as it does to a standby. A standby of another
// holder is ready and healthy: it serves /v1, the webhooks and the role lane, and takes over
// delivery when the lease comes free. A listener without the lease's grant says so in "lease"
// (listenerwire.LeaseUnavailable) until it joins the lease (joinDeliveryLease). It answers 503
// "unhealthy" when NATS is unavailable, the role lane's own client is not connected or holds no
// valid core subscription, since no role message
// is forwarded then, a cache's watcher has stopped, a bus check did not answer within
// healthzBudget, or on the active pod when its subscription is inactive, the durable consumer is
// gone, or the durable consumer is "not bound to this listener's subscription" because it was
// recreated server-side and now delivers elsewhere; and 200
// "degraded" for a copied bucket a running listener finds missing (missingBucketHealth, which
// carries only its status, error and missing_buckets, after every 503 check), a transient KV
// failure the self-health monitor and the NATS reconnect retry, an
// active pod's durable lag that could not be read, a KV watch rebuild stalled past
// bus.RepairGrace (below), or, in the fresh naming mode, a selection state that refuses every
// registration (sessionSelectionHealth). The healthy answer, and every degraded one that keeps its
// fields, names the configured naming mode in "consumer_names", and an active pod whose read of the
// durable failed names it "UNKNOWN", with why in "consumer_names_unknown". A pod that holds the
// lease, or runs without one, and fails to read, create, correct or subscribe to the durable answers
// 200 "degraded" with the failure in "error" and how long it has failed in "receive_failing_ms",
// and 503 "unhealthy" once that has lasted the alarm bound (durableTakeoverAlarmAfter): a holder
// gives the lease up then and is a standby again. A failure that is the NATS grant's refusal of
// the durable's read, create or correction answers 503 "unhealthy" from the first refused try for
// as long as the refusal lasts, and the holder keeps the lease through it
// (durableReceiver.prepare); /livez answers 204 throughout.
// A listener that mounts no GitHub webhook route keeps no CI cache, and its answer
// carries "ci_cache": "not_applicable". The checks run under one healthzDeadline, and an answer
// they have not reached by then is 503 "unhealthy".
//
// Below every 503 check, the 200 answers carry the reports okAnswer adds, each a 200 "degraded"
// for the reasons it gives: the role claim view, the role claim copy's repair under
// "role_claim_repair", the session consumers' selection state in the fresh naming mode, and a
// rebuild of the KV watches stalled past bus.RepairGrace. Every check that can answer 503 has
// passed by then, so none of them stands in for a worse fault: a durable consumer that is gone,
// unbound, or whose info read did not answer, a subscription that is not valid and a takeover
// that has failed past durableTakeoverAlarmAfter are each still 503.
//
// The checks that go to the bus share one healthzBudget taken from that deadline and armed on d's
// clock (d.clk(), the real clock in production): the flush, each cache's KV ping and the active
// pod's durable consumer info read. A ping or that read that has not answered when it ends
// (healthzPing) is 503 unhealthy naming the dependency and the context's deadline, so a stall in
// JetStream alone, which the flush's core PING does not see, fails the container health check
// inside the budget, as the 10 s JetStream wait it replaces failed it by running past the check's
// timeout. A check that answered with a failure keeps its answer.
//
// Every answer, including waiting, carries the fields issuers sets: the identity token issuers'
// "oidc" and "google" (issuerHealthFields). Nil leaves both null. They never decide the status.
//
// The route serves this handler behind the start's own answer (registerProbeRoutes): while the
// listener's start waits out a refusal of its NATS credential, /healthz answers 503 naming the
// refusal before this handler is asked (natsStart.healthz). Before the start's first refusal and
// once the connect that met it has got in (natsStart.admitted), this handler answers until deps is
// set: 503 "waiting" while the start waits for a required copied bucket it found missing, else in
// the fresh naming mode the 503 "not_ready" above, else 503 "starting" until the pod can serve
// (listenerHealth). It decides between waiting and the rest from one read of the required buckets
// missing (missingBuckets.required), so a bucket created while it answers cannot turn a due
// not_ready into starting. starting is the client the start holds once it connects, whose
// selection state that answer reads.
func healthzHandler(deps *atomic.Pointer[listenerDeps], missing *missingBuckets, starting *atomic.Pointer[bus.Client], issuers func(*listenerwire.Health)) http.HandlerFunc {
	// The latch of the interest copy's first read (interestCopyRead): main builds this handler once,
	// so it lasts as long as the process.
	var interestsRead atomic.Bool
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), healthzDeadline)
		defer cancel()
		answered := make(chan healthAnswer, 1)
		go func() {
			d := deps.Load()
			if d == nil {
				if names := missing.required(); len(names) > 0 {
					answered <- waitingForBuckets(names)
					return
				}
			}
			answered <- startingHealth(ctx, listenerHealth(ctx, d, missing, &interestsRead), starting)
		}()
		var answer healthAnswer
		select {
		case answer = <-answered:
		case <-ctx.Done():
			answer = healthAnswer{http.StatusServiceUnavailable, listenerwire.Health{
				Status: listenerwire.HealthUnhealthy,
				Error:  "health checks did not finish within " + healthzDeadline.String(),
			}}
		}
		w.Header().Set("Content-Type", "application/json")
		writeHealth(w, answer, issuers)
	}
}

// startingHealth is answer, or in the fresh consumer naming mode, while answer is "starting" and the
// selection state of the client starting holds refuses every call, the 503 "not_ready" naming the
// selection bucket and why (startingSelectionHealth), read within healthzBudget: a pod over such a
// state serves no registration, so its answer says so rather than only that it is starting. starting
// is nil in a handler built without the start's client, and holds nil until that client connects.
func startingHealth(ctx context.Context, answer healthAnswer, starting *atomic.Pointer[bus.Client]) healthAnswer {
	if answer.body.Status != listenerwire.HealthStarting || starting == nil {
		return answer
	}
	ctx, cancel := context.WithTimeout(ctx, healthzBudget)
	defer cancel()
	if body := startingSelectionHealth(ctx, starting.Load()); body != nil {
		return healthAnswer{http.StatusServiceUnavailable, *body}
	}
	return answer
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

// listenerHealth runs /healthz's checks over d, nil until main publishes it, within ctx, its bus
// checks within healthzBudget of it, armed on d's clock (d.clk()). missing holds the copied buckets
// the listener last found missing, and interestsRead is the handler's latch of the interest copy's
// first read (interestCopyRead).
func listenerHealth(ctx context.Context, d *listenerDeps, missing *missingBuckets, interestsRead *atomic.Bool) healthAnswer {
	if d == nil || !interestCopyRead(d, interestsRead) {
		return healthAnswer{http.StatusServiceUnavailable, listenerwire.Health{Status: listenerwire.HealthStarting}}
	}
	unhealthy := func(body listenerwire.Health) healthAnswer {
		body.Status = listenerwire.HealthUnhealthy
		return healthAnswer{http.StatusServiceUnavailable, body}
	}
	ctx, cancel := clock.WithShownTimeout(d.clk(), ctx, storeRequestWaitOr(healthzBudget))
	defer cancel()
	if err := busAnswers(ctx, d); err != nil {
		return unhealthy(listenerwire.Health{Error: "nats unavailable"})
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
	response := listenerwire.Health{Status: listenerwire.HealthHealthy, ConsumerNames: string(d.client.ConsumerNames()), SessionCache: sessionHealthFields(d.sessions)}
	if d.ciStore == nil {
		response.CICache = "not_applicable"
	}
	report := d.receiver.report()
	if report.NoLease {
		// The listener delivers without a lease, as the machine's one deliverer, receiving only
		// while no other subscriber holds the durable, and tries the bucket again with the start
		// rule's wait for a refusal until a grant lets it open it (joinDeliveryLease): from then
		// on it is in the lease protocol, as the holder or a standby (durableReceiver.joinTerm),
		// and says this no more. An edge listener says it for as long as it runs: its grant never
		// holds the bucket (natsgrant.Edge), so it opens no lease, never tries the bucket and never
		// joins one.
		response.Lease = listenerwire.LeaseUnavailable
	}
	if report.State != receiveActive {
		response.Role = listenerwire.RoleStandby
		response.ActiveInstance = report.Lease.ActiveInstance
		if report.State != receiveStandby {
			response.Receive = report.State.String()
		}
		if report.Deliverer {
			// This pod is the machine's deliverer and does not receive yet (receiveReport.Deliverer):
			// nothing of the durable reaches a session until that changes, which no answer of this
			// pod may call healthy. It stays 200, as a standby does, so a readiness probe keeps
			// sending it /v1.
			response.Status = listenerwire.HealthDegraded
		}
		if report.Failing > 0 {
			response.Error = "durable consumer unavailable: " + report.FailingReason
			failing := report.Failing.Milliseconds()
			response.ReceiveFailingMS = &failing
			if report.Stuck || report.Refused {
				return unhealthy(response)
			}
			response.Status = listenerwire.HealthDegraded
		}
		return okAnswer(ctx, response, d, held)
	}
	response.Role = listenerwire.RoleActive
	if !report.SubscriptionValid {
		return unhealthy(listenerwire.Health{Role: listenerwire.RoleActive, Error: "subscription inactive"})
	}
	consumerInfo, err := durableInfo(ctx, d.client, d.receiver.consumer)
	var unknown listenerwire.Health
	if err != nil {
		// Whether the durable the server holds is named as this process names it is unknown then,
		// so consumer_names says so, and why, beside the configured mode.
		unknown = listenerwire.Health{ConsumerNames: "UNKNOWN", ConsumerNamesUnknown: fmt.Sprintf(
			"the durable consumer's read failed, so the %s naming mode this process runs is unconfirmed on the server: %v",
			d.client.ConsumerNames(), err)}
		response.ConsumerNames, response.ConsumerNamesUnknown = unknown.ConsumerNames, unknown.ConsumerNamesUnknown
	}
	switch {
	case errors.Is(err, nats.ErrConsumerNotFound):
		return dependencyHealthWith("durable consumer", err, true, unknown)
	case err != nil && (ctx.Err() != nil || errors.Is(err, bus.ErrRequestLostWithConnection)):
		// A read ctx ended did not answer, the info read's own form of healthzPing's unanswered,
		// and a read the loss of the client's connection cut off is terminal as the KV ping's is:
		// the client's JetStream context (bus.Client.JS) takes the connection's watch, so a drop,
		// or the close of a running client's connection, under the read answers
		// bus.ErrRequestLostWithConnection. A read made while the connection reconnects is named as
		// the reconnect it is by that context (bus.ErrReconnecting), and answers degraded below.
		return dependencyHealthWith("durable consumer", err, true, unknown)
	case err != nil:
		response.Status = listenerwire.HealthDegraded
		response.Error = "durable consumer unavailable: " + err.Error()
	case !report.deliversHere(consumerInfo):
		// One read and no confirming second one, unlike the self-health probe's: the endpoint
		// reports the fault the moment a request finds it, and a request landing in a
		// resubscribe's own gap simply answers 503 until the next one.
		return dependencyHealth("durable consumer", errDurableUnbound, true)
	default:
		response.DurableLag = &listenerwire.DurableLag{NumAckPending: consumerInfo.NumAckPending, NumPending: consumerInfo.NumPending}
	}
	return okAnswer(ctx, response, d, held)
}

// interestCopyRead reports whether d's interest copy has completed its first read of the interest
// bucket, which /healthz answers "starting" until. /v1 opening does not say so: the start waits at
// most 30 s for the interest watcher and opens /v1 when that bound runs out too, and the watcher
// counts as ready after a first scan that timed out (store.Registry.WaitForCacheReady), so /v1 can
// be open while GET /v1/interests/ answers its refilling 503 (store.Registry.Servable). That
// fail-open stays: the routes that do not need the copy serve from then on, and only readiness
// waits for the read.
//
// Only the first read gates. The first time the registry answers Servable nil, read records it,
// and from then on this answers true without asking again, so a later read of the copy - after a
// reconnect, a scan that timed out, or a stale episode past its bound - does not make a pod that
// has been Ready "starting" again, while the routes that need the copy answer their own refilling
// 503. Readiness that followed the copy at all times would turn a NATS blip, which makes every pod
// of a machine read its buckets again at once, into a Service with no endpoints, and every route
// would fail, not only the list. read is the handler's own (healthzHandler). A deps built without
// a registry, which only a test builds, has no copy to wait for.
func interestCopyRead(d *listenerDeps, read *atomic.Bool) bool {
	if read.Load() {
		return true
	}
	if d.registry != nil && d.registry.Servable() != nil {
		return false
	}
	read.Store(true)
	return true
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

// okAnswer is /healthz's 200 answer over response, and the last thing the endpoint decides. Only
// the 200 answers come through here, below every 503 check, so no report it adds ever stands in
// for a worse fault.
//
// It answers for the copied buckets the checks found missing (held) before anything else, and
// with that report alone (missingBucketHealth: status, error and missing_buckets): a running
// listener still serves the routes that need no missing bucket, and only the operator brings one
// back, so that answer names what the operator must do and nothing the listener repairs itself.
//
// Otherwise it reads the role claim view first (store.Registry.RoleViewErr): until its watcher's
// first scan has delivered every claim the view answers no read, so the two routes that report a
// session's roles - GET /v1/sessions and GET /v1/registry/<session_id> - answer 503 while every
// other check passes, and the report reads the very state those routes read. Every pod of a
// machine serves them (openV1Routes), so an active pod's answer and a standby's each carry it.
// Degraded and not unhealthy, because that view fills itself through its watcher's own rescan and
// a 503 would take a serving listener out of a load balancer for a state that repairs itself: a
// readiness check runs curl -f or -sf against /healthz, which a 200 passes. For the same reason the
// view is no part of Ping or WatchErr, whose terminal failures the self-health monitor
// self-terminates the listener over: a restart completes no scan that keeps timing out.
//
// Then the role claim copy's repair (store.Registry.RoleClaimRepair), read once and after the
// view, so the "role_claim_repair" field (listenerwire.RoleClaimRepair) and its report are one
// reading, and a view that answers already has a completed whole read in that reading. Every
// answer through here carries the field, so a reader and an alert see how stale the copy is; the
// answers dependencyHealth gives carry only status and error, since they report a fault below the
// copy, not its freshness. A repair past its bound (store.RoleClaimRepairReport.Err) is reported
// only while the view answers, since a view that cannot answer is what every read of the copy is
// refused by. Degraded and never unhealthy, whatever the age: the dispatch-listener's readiness
// probe runs curl -fsS against /healthz and would take that pod out of service in about ten
// seconds on a 503, and every listener runs this one binary. A late repair is the scheduled read's
// to repair, while the grant guard (roleOwnSessionVerdict) refuses to give a role away from its
// holder meanwhile, and GET /v1/sessions keeps answering the copy, which it refuses only when the
// view cannot be served.
//
// Then, in the fresh consumer naming mode and only while the view answers and its repair is in
// bound, the session consumers' selection state (sessionSelectionHealth): a bucket, a sentinel or a
// key missing, or a cutover not run, refuses every registration while the pod's other routes serve.
//
// Then the rewatch: a rewatch of the KV caches that keeps failing after a reconnect ends no
// watcher and clears no cache, so every other check answers while the caches follow buckets they
// no longer watch; this reads the client's HookStall, how long the bus's reconnect hooks have been
// due without a run that succeeded, for exactly that. A stall that has reached bus.RepairGrace
// names the "KV watch rebuild", or the "cutover marker read" with the selection bucket and the
// sentinel's key when the fixed naming mode's read of the marker is its last failure
// (hookStallHealth): that hook is registered after the cache rewatch, so such a stall has rebuilt
// the watches, and neither the answer nor the paging alarm sends an operator to watchers that are
// fine. Degraded and not unhealthy, because the probes act on /healthz: the ECS container health
// check is curl -sf /healthz, every 30 s with 3 retries (infra/aws/rendering/listener.go, the
// healthCheck entry of ListenerContainerDefinitions), and GKE's readiness probe reads it too
// (infra/gcp/dispatch_kube.go, readyProbe). A 503 would unroute, or replace, a pod whose caches
// still hold what they warmed up with, and its replacement rebuilds into the same failing rewatch
// with cold caches that warm up empty, whose fanout then acknowledges general-topic messages as
// unmatched and loses them (delivery.go, fanoutDelivery); a standby taken out of service this way
// is also one pod less to take the lease over. The paging signal for this state is the bus's ERROR
// "envoy nats reconnect hooks have not succeeded" (internal/bus/recovery.go, reportHookFailure),
// which the AWS rendering counts as a log metric filter (infra/aws/rendering/metricfilters.go). A
// shorter stall is reported nowhere: the bus runs the hooks again within seconds of a failure
// (internal/bus/recovery.go, recoverUntilHealthy), so a rebuild under the bound is being repaired
// and a listener would otherwise read as degraded over every reconnect. The stall is one
// bus.Client's, naming no cache, so a listener that keeps no CI cache needs no branch of its own.
//
// Each report makes the answer "degraded" and is carried beside, not instead of, one the pod
// already has - a standby's failing takeover, an active pod's durable lag that could not be read,
// the role claim view or its late repair - in the order they are read here (carryReport): every
// one of them is this same 200 "degraded", and an operator reading the answer wants the whole of
// what is wrong, not whichever part the endpoint found last.
func okAnswer(ctx context.Context, response listenerwire.Health, d *listenerDeps, held []string) healthAnswer {
	if len(held) > 0 {
		slices.Sort(held)
		return missingBucketHealth(held)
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
	stall, hookErr := d.client.HookStall()
	if stall < bus.RepairGrace {
		return healthAnswer{http.StatusOK, response}
	}
	dependency, stalled, extra := hookStallHealth(stall, hookErr)
	carryReport(&response, dependency, stalled)
	if extra.Bucket != "" {
		response.Bucket, response.Key = extra.Bucket, extra.Key
	}
	return healthAnswer{http.StatusOK, response}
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
