package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// stopGrace is how long Dispatch's runtime lets it run after SIGTERM before killing it: ECS's
// default stop timeout, which Dispatch's task definition leaves unset, the compose file's
// stop_grace_period, and the pod the gcp:Dispatch component renders, whose grace period is its
// terminationGracePeriodSeconds input, 35 s by default, this value plus the default of its
// preStopSeconds wait (5 s), since the kubelet spends that wait inside the same period; the
// component refuses a grace period under the wait plus this value (pod_grace_period_test.go fails
// when the pod's budget stops covering it).
//
// At serving shutdown, Dispatch sets one exit deadline 25 s after shutdown starts, before the
// HTTP drain. Waits that a stalled NATS write can hold end by that deadline. Dispatch then
// waits at most 2 s each for the agent-stream connection and the publisher to close, in that
// order, leaving 1 s for process exit. Each close that reaches its bound logs the client name.
const stopGrace = 30 * time.Second

const natsExitCloseBound = 2 * time.Second

// shutdownExitReserve leaves time for both NATS closes and 1 s for exit.
const shutdownExitReserve = 2*natsExitCloseBound + time.Second

// closeNATSOnExit lets a healthy client flush as it closes, but does not wait past the bound
// for a write holding nats.go's connection lock. The process exit closes any socket left open.
func closeNATSOnExit(client string, closeClient func()) {
	timer := time.NewTimer(natsExitCloseBound)
	defer timer.Stop()
	closed := make(chan struct{})
	// Per-process shutdown worker.
	go func() {
		closeClient()
		close(closed)
	}()
	select {
	case <-closed:
	case <-timer.C:
		select {
		case <-closed:
			return
		default:
		}
		slog.Warn("dispatch: NATS close timed out at exit", "client", client, "bound", natsExitCloseBound)
	}
}

// documentShutdownTimeout is the document service's own budget: docs.Service.Drain spends up to
// its drain budget waiting for durable appends and running settlements, sized so a burst of writes
// still landing when shutdown begins has room to finish, not only the ones already queued - and
// keeps a 5 s reserve past it. That reserve is not just time to read back which settlements
// committed: docs.Service.Drain's own wait for its per-room workers (its WaitContext)
// runs under this whole timeout, not the drain budget alone, because a settlement the budget cut
// short may still be mid-render or mid-commit, which no context interrupts once the database has
// taken the query. service_test.go's own measured example - a 1 MiB document's settlement took
// 4.5 s at load 90 against a 5 s budget, a 3.4 s overrun past it - is what the reserve is sized to
// outlast; a worker still running once this whole timeout ends makes Drain return the
// settlements-unconfirmed error instead of reading back what committed.
const documentShutdownTimeout = docs.ShutdownDrainBudget + documentShutdownReserve

// documentShutdownReserve is how far past its drain budget the document service's own budget
// runs (documentShutdownTimeout says what it is for).
const documentShutdownReserve = 5 * time.Second

// httpDrainBeforeDocuments is how long the document service waits for the requests in flight to
// finish before it settles the documents owed with requests still running, so that its budget ends
// 5 s inside stopGrace. An open live socket holds none of it: HTTP shutdown never waits for a
// hijacked connection, and every live socket closes with the process context (the lifetime
// api.Register takes), which is cancelled before shutdown starts.
const httpDrainBeforeDocuments = stopGrace - shutdownExitReserve - documentShutdownTimeout

// silentProbes is how many health probes (store.HealthyOn on the health pool, each within
// silenceBounds.probeTimeout: store.HealthProbeTimeout's two seconds, or a test process's shorter
// bound) in a row must fail, with no connection of the shared, document-rooms or room-appends pool
// taken back meanwhile, before Dispatch counts the database as having stopped answering. A probe
// that answers, or a connection taken back while it ran, starts the count again: a slow database
// that is still finishing work is answering. Three is the count the load balancer waits for before
// it replaces the task.
const silentProbes = 3

// drainPollInterval is how often the last phase asks whether the requests in flight and the
// connections in use are done, and a deployment's pause between the health probes waitUntilIdle
// and closePool run (shutdownProbes); a test process's pause is shorter.
const drainPollInterval = 250 * time.Millisecond

// silenceBounds time the health probes by which waitUntilIdle and closePool learn that the
// database has stopped answering (silence): probeTimeout bounds each probe, pause is the wait
// between two, and clock is what both run on, with the store's own bound on each probe beneath
// them (store.HealthyOn arms it on the same clock). shutdownProbes builds it, every field
// named, for every process: a deployment's is store.HealthProbeTimeout and drainPollInterval on
// the wall clock, and a test process's (bootConfig.ShutdownProbe) a shorter probe and pause on the
// wall clock, since a test whose database stops answering waits silentProbes probes out before the
// process exits. A probeTimeout can only shorten a probe: HealthyOn derives the store's deadline
// from the context it is handed, so a probe under a shorter context ends sooner, and none waits
// past the store's own bound. Two tests set another clock, each handing production's probe and
// pause on a clocktest.Fake and moving the fake through them: closePool's row hands them to
// closePool (TestClosingThePoolGivesUpOnALateConnectionOnceTheDatabaseStopsAnswering), and the stop
// with the database unanswering hands them to shutdown, on the fake its other waits run on
// (TestSIGTERMWithTheDatabaseUnansweringExitsWithinTheShutdownBudget).
type silenceBounds struct {
	clock               clock.Clock
	probeTimeout, pause time.Duration
}

// shutdownProbes is the silenceBounds a process's shutdown probes with, from its
// bootConfig.ShutdownProbe, on the wall clock. Zero, as every deployment leaves it, is
// production's, named here: each probe within store.HealthProbeTimeout and drainPollInterval
// between two. A test process's probe bounds each probe, and is never longer than
// store.HealthProbeTimeout (resolveBootConfig refuses a longer one); the pause between two keeps
// drainPollInterval's ratio to the store's two-second probe, an eighth, and is never longer than
// drainPollInterval, so the setting can only shorten the wait.
func shutdownProbes(probe time.Duration) silenceBounds {
	if probe <= 0 {
		return silenceBounds{clock: clock.Real(), probeTimeout: store.HealthProbeTimeout, pause: drainPollInterval}
	}
	return silenceBounds{clock: clock.Real(), probeTimeout: probe, pause: min(probe/8, drainPollInterval)}
}

// processPools are the database pools a server process opens, which its shutdown waits on and
// closes (closePool): the document service's own (docs.Service.ClosePools), the purpose pools main
// declares beside the shared pool for the process's features (features), the GitHub GraphQL
// lanes' (githubLanes, ratelimit.GraphQLLanes.Close), the lease pool's callers (leases,
// store.LeaseCallers.Close), the shared pool and the health probe's.
type processPools struct {
	shared      *store.Pool
	documents   *docs.Service
	features    []*store.PurposePool
	githubLanes *ratelimit.GraphQLLanes
	leases      *store.LeaseCallers
	health      *store.PurposePool
}

// use is the ConnectionUse of the shared pool and the document service's two room pools
// (docs.Service.RoomPools): the connections a request, a document load or a room's append holds.
func (p processPools) use() store.ConnectionUse {
	if p.documents == nil {
		return store.ConnectionUseOf(p.shared)
	}
	rooms, roomAppends := p.documents.RoomPools()
	return store.ConnectionUseOf(p.shared, rooms, roomAppends)
}

// processStarted is when this process started, as near as its Go code can say: the moment the
// package's variables were set, before main ran. The listening line gives the milliseconds since
// then (since_start_ms), which the fill-length check reads
// (TestTheServerFillsTheCoverageCountsAtScale): how long a start took to serve, the migrations
// included.
var processStarted = time.Now()

// serveUntilStopped serves on listener until ctx ends, then stops Dispatch (shutdown, with
// httpDrain as its drain before the document service and probes timing the health probes that
// learn whether the database has stopped answering), deregistering it once HTTP has drained. It
// logs the address listener is bound to, whether main bound it or inherited it
// (DISPATCH_LISTEN_FD), so the line names the port a kernel chose, and the milliseconds since the
// process started (processStarted). Two things end
// serving before the signal does, each logged at ERROR and returned once shutdown has run, so main
// exits 1 and a supervisor never reads either as a clean stop: serving failed, or the registry
// refused to count this process as live again beside a live process whose signing keys it does not
// share (lost, processes.Registration.Lost). Either cancels ctx, so the stop is the one a signal
// makes: the listener closes at once, the requests in flight are answered, the intakes stop, and
// the registry's row is deleted. The exit deadline bounds agent-stream subscription joins and
// queued-message publishes, and lets the lease pool stop waiting for leases held by cancelled
// passes (store.LeaseCallers.ArmExit). It is returned to main to bound the CI verify watch's end.
func serveUntilStopped(ctx context.Context, cancel context.CancelFunc, server *http.Server, listener net.Listener,
	pools processPools, armExit func(time.Time), waitBackground, waitIntakes, deregister func(), lost <-chan error, outboxStopped <-chan struct{}, httpDrain time.Duration, probes silenceBounds) (time.Time, error) {
	serveErr := make(chan error, 1)
	// Per-process worker.
	go func() {
		slog.Info("dispatch: listening", "addr", listener.Addr().String(), "since_start_ms", time.Since(processStarted).Milliseconds())
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("dispatch: serve", "error", err)
			serveErr <- err
			cancel()
		}
	}()
	var refused error
	select {
	case <-ctx.Done():
	case refused = <-lost:
		slog.Error("dispatch: this server process no longer shares its signing keys with a live server process", "error", refused)
		cancel()
	}
	exitDeadline := time.Now().Add(stopGrace - shutdownExitReserve)
	armExit(exitDeadline)
	if pools.leases != nil {
		pools.leases.ArmExit(exitDeadline)
	}
	slog.Info("dispatch: shutting down")
	shutdown(clock.Real(), server, pools, waitBackground, waitIntakes, deregister, outboxStopped, httpDrain, exitDeadline, probes)
	select {
	case err := <-serveErr:
		return exitDeadline, err
	default:
		return exitDeadline, refused
	}
}

// shutdown stops Dispatch once its process context is cancelled. HTTP first drains the requests
// in flight without changing their handlers' contexts. A message send waits on the listener's
// receipt timeout and may also queue a copy through the publisher. The document service settles
// the documents owed within documentShutdownTimeout once those requests are done, or httpDrain
// after the signal with some still running. Deployments use httpDrainBeforeDocuments; a test
// process can use a shorter wait (bootConfig.HTTPDrain).
// waitBackground then waits for the delivery hub, every live socket and their subscriptions to
// finish their lifetime-driven shutdown. The exit deadline ends agent-stream joins and any
// queued-message publish still waiting on NATS; the wait still joins delivery's database work.
// waitIntakes waits for the intakes to finish their stop (the GitHub intakes'
// delivery.StartIntakes stop and the Legion state
// intake's legion.StartIntake stop, both held durables), which began at the signal beside the HTTP
// drain and document shutdown. A message in its handler finishes and is acknowledged, or is
// given up and handed back to NATS, delivery's intakeStopBudget (15 s) after the signal at the latest.
// A hand-back still pending then is settled when waitIntakes closes each intake's NATS client
// through its durable, sent in its close flush or dropped with the connection; waitIntakes then
// waits for its finalizer to release the hold through the pool. That wait normally ends
// 10 s inside the latest the document service's budget ends (stopGrace less its 5 s reserve, 25 s
// after the signal). One exception can outlive that bound, by a span no fixed time bounds:
// Client.Close waits behind the writes on nats.go's connection lock, as delivery's
// IntakeWriteDeadline accounts for them, and then a finalizer can spend up to intakeHoldRenew
// (5 s) releasing its hold. The kubelet's kill is safe in that case: it closes the connection and
// the renewal, and the hold lapses. It comes before the
// pool closes because nothing else keeps the pool open for a handler: one waiting on GitHub holds
// no connection, so waitUntilIdle finds the pool idle and its writes would fail on the closed pool
// once GitHub answered, with its message acknowledged all the same. A hold's finalizer has already
// released its hold before waitIntakes returns.
// The database pools close once every request has answered and no connection of the shared,
// document-rooms or room-appends pool is in use, and once the events outbox has stopped
// (outboxStopped closes when its Run returns; nil is a process with no outbox), which it waits for
// until exitDeadline: the outbox records its last batch and releases the publisher hold through
// its pool. While the database answers, nothing but the runtime's kill bounds the wait for the
// requests, so a write in flight commits and is answered if it finishes before the kill. The
// document service drains (docs.Service.Drain) and keeps its pools open till then, so a request
// still in flight past the drain reads its documents. Then deregister takes this process out of
// the registry of live server processes: it runs only once HTTP has drained and the wait for the
// outbox is over, so a draining process counts as live until its last request is answered, and
// before the pools close. Closing the pools waits by the same rule (closePool): a connection taken
// after the pools were seen idle holds the close until it comes back, or until the database has
// stopped answering. At the serving exit deadline, the lease pool stops waiting for cancelled
// passes still in their callbacks, without releasing their advisory locks
// (store.LeaseCallers.Close). A database that has stopped answering
// (silentProbes health probes in a row, each bounded, paused between and timed by probes,
// shutdownProbes': in a deployment store.HealthProbeTimeout and drainPollInterval on the wall
// clock) holds its connections forever, so Dispatch exits without them and the database rolls
// back whatever they held open. Dispatch deregisters nothing then, since the delete would wait on
// that database too, and its row's heartbeat stops with the process
// instead. The HTTP drain's share (httpDrain), the document service's timeout and the wait for
// the outbox run on c, the wall clock in production (serveUntilStopped), so a test moves a fake
// clock through them (TestShutdownGivesUpOnAnOutboxThatNeverStopsByTheExitDeadline); the health
// probes and the pauses between them (waitUntilIdle, closePool) run on probes.clock, which every
// process sets to the wall clock (shutdownProbes), and which the stop's row sets to the same fake as
// c (TestSIGTERMWithTheDatabaseUnansweringExitsWithinTheShutdownBudget).
func shutdown(c clock.Clock, server *http.Server, pools processPools, waitBackground, waitIntakes, deregister func(), outboxStopped <-chan struct{}, httpDrain time.Duration, exitDeadline time.Time, probes silenceBounds) {
	drained := make(chan struct{})
	// Per-process shutdown worker.
	go func() {
		defer close(drained)
		if err := server.Shutdown(context.Background()); err != nil {
			slog.Warn("dispatch: shutdown", "error", err)
		}
	}()
	select {
	case <-drained:
	case <-c.After(httpDrain):
		slog.Warn("dispatch: settle documents with requests still in flight")
	}
	documentCtx, cancelDocuments := c.WithTimeout(context.Background(), documentShutdownTimeout)
	defer cancelDocuments()
	if err := pools.documents.Drain(documentCtx); err != nil {
		slog.Warn("dispatch: shutdown document service", "error", err)
	}
	waitBackground()
	waitIntakes()
	if waitUntilIdle(drained, pools, probes) {
		waitForOutbox(c, outboxStopped, exitDeadline)
		deregister()
		closePool(pools, probes)
	}
}

// waitForOutbox waits until outboxStopped closes or by passes on c, whichever comes first; a nil
// outboxStopped is no outbox, and nothing to wait for.
func waitForOutbox(c clock.Clock, outboxStopped <-chan struct{}, by time.Time) {
	if outboxStopped == nil {
		return
	}
	deadline, cancel := c.WithDeadline(context.Background(), by)
	defer cancel()
	select {
	case <-outboxStopped:
	case <-deadline.Done():
		// If both are ready, a stopped outbox does not need a warning.
		select {
		case <-outboxStopped:
			return
		default:
		}
		slog.Warn("dispatch: close the pool with the events outbox still stopping", "deadline", by)
	}
}

// waitUntilIdle waits until HTTP has drained and no connection of the shared, document-rooms or
// room-appends pool is in use (processPools.use), and reports whether that happened. It gives up
// only once the database has stopped answering, when the connections in use never come back:
// closing the pools would wait on them. bounds times its health probes and the pause after each
// (silenceBounds), both on bounds.clock.
func waitUntilIdle(drained <-chan struct{}, pools processPools, bounds silenceBounds) bool {
	silent := silence{bounds: bounds}
	for {
		before := pools.use()
		select {
		case <-drained:
			if before.InUse == 0 {
				return true
			}
		default:
		}
		if silent.probe(pools, before) {
			return false
		}
		<-bounds.clock.After(bounds.pause)
	}
}

// closePool closes the process's pools and returns once they have closed, or once the database
// has stopped answering. It closes the document service's pools, the feature pools, the GitHub
// GraphQL lanes' and the lease pool at once, each owner's refusing new work from the moment its
// close begins, so none takes work while another waits for a held connection; then the shared
// pool, and the health probe's last, once every other pool has closed, so the probe answers while
// they close. waitUntilIdle saw no connection in use, but work shutdown does not stop can take one
// after that - ygo's persistence worker compacting a room as it exits, which takes its connection
// with no deadline - and a close waits for every connection in use to come back. So the close
// waits by waitUntilIdle's rule: for as long as the database answers, and no longer once
// silentProbes probes in a row have failed with no connection taken back meanwhile, when Dispatch
// exits with the close still waiting. bounds times those probes and the pause before each, on
// bounds.clock, as it does waitUntilIdle's. At the serving exit deadline the lease pool's close
// detaches sessions held by cancelled lease callbacks (store.LeaseCallers.Close), but every close
// still joins ordinary connections.
func closePool(pools processPools, bounds silenceBounds) {
	closed := make(chan struct{})
	// Per-process shutdown worker.
	go func() {
		defer close(closed)
		var owners sync.WaitGroup
		if pools.documents != nil {
			owners.Go(pools.documents.ClosePools)
		}
		owners.Go(func() { store.ClosePurposePools(pools.features...) })
		if pools.githubLanes != nil {
			owners.Go(pools.githubLanes.Close)
		}
		if pools.leases != nil {
			owners.Go(pools.leases.Close)
		}
		owners.Wait()
		pools.shared.Close()
	}()
	silent := silence{bounds: bounds}
	for {
		before := pools.use()
		select {
		case <-closed:
			pools.health.Close()
			return
		case <-bounds.clock.After(bounds.pause):
		}
		if silent.probe(pools, before) {
			return
		}
	}
}

// silence counts the health probes in a row that have failed with no connection of the shared,
// document-rooms or room-appends pool taken back meanwhile; silentProbes of them mean the database
// has stopped answering. bounds is what each probe runs within and on (silenceBounds.probeTimeout
// and clock): the bounds of waitUntilIdle or closePool, which built it.
type silence struct {
	failed int
	bounds silenceBounds
}

// probe runs one health probe on the health pool and reports whether the database has stopped
// answering, logging that Dispatch exits without the connections still in use when it has. before
// is the pools' ConnectionUse read before the wait this probe ends, so a connection taken back
// during that wait or the probe starts the count again, as an answered probe does. The probe runs
// within s.bounds.probeTimeout on s.bounds.clock, and store.HealthyOn arms the store's own bound on
// that clock beneath it: on the wall clock at store.HealthProbeTimeout, a deployment's, the two
// end together, and a test process's shorter bound ends the probe sooner. On a clocktest.Fake the
// probe ends where the test moves the fake, and no bound on the wall clock runs beneath it.
func (s *silence) probe(pools processPools, before store.ConnectionUse) bool {
	probing, cancel := s.bounds.clock.WithTimeout(context.Background(), s.bounds.probeTimeout)
	defer cancel()
	_, err := store.HealthyOn(probing, pools.health, s.bounds.clock)
	after := pools.use()
	if err == nil || after.Returned > before.Returned {
		s.failed = 0
		return false
	}
	if s.failed++; s.failed < silentProbes {
		return false
	}
	slog.Warn("dispatch: exit with database connections still in use once the database stopped answering",
		"in_use", after.InUse, "failed_probes", s.failed, "error", err)
	return true
}
