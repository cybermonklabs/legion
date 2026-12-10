package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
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

// documentShutdownTimeout is the document service's own budget: docs.Service.Shutdown spends up to
// its drain budget waiting for durable appends and running settlements, sized so a burst of writes
// still landing when shutdown begins has room to finish, not only the ones already queued - and
// keeps a 5 s reserve past it. That reserve is not just time to read back which settlements
// committed: docs.Service.Shutdown's own wait for its per-room workers (service.go's waitGroup)
// runs under this whole timeout, not the drain budget alone, because a settlement the budget cut
// short may still be mid-render or mid-commit, which no context interrupts once the database has
// taken the query. service_test.go's own measured example - a 1 MiB document's settlement took
// 4.5 s at load 90 against a 5 s budget, a 3.4 s overrun past it - is what the reserve is sized to
// outlast; a worker still running once this whole timeout ends makes Shutdown return the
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

// silentProbes is how many health probes (store.Pool.HealthyOn, each within
// silenceBounds.probeTimeout: store.HealthProbeTimeout's two seconds, or a test process's shorter
// bound) in a row must fail, with no connection of the shared, document-rooms or room-appends pool
// answered meanwhile, before Dispatch counts the database as having stopped answering. A probe
// that answers, or a connection given back, made or closed for its age while it ran, starts the
// count again: a slow database that is still finishing work is answering. A connection pgx
// discards after a failure does not (silence.probe). Three is the count the load balancer waits
// for before it replaces the task.
const silentProbes = 3

// drainPollInterval is how often the last phase asks whether the requests in flight and the
// connections in use are done, and a deployment's pause between the health probes waitUntilIdle
// and closePool run (shutdownProbes); a test process's pause is shorter.
const drainPollInterval = 250 * time.Millisecond

// agentShutdown is the server's end of its agent process (api.AgentListener), which shutdown
// stops after the HTTP drain: Stop refuses claims, answers every waiting renew and closes the
// agent's standard input, and Close waits for the agent's calls in flight until its bound, by on
// c, the clock the rest of the shutdown runs on, then closes the socket. A nil agentShutdown is a
// process that listens for no agent.
type agentShutdown interface {
	Stop()
	Close(c clock.Clock, by time.Time)
}

// silenceBounds time the health probes by which waitUntilIdle and closePool learn that the
// database has stopped answering (silence): probeTimeout bounds each probe, pause is the wait
// between two, and clock is what both run on, with the store's own bound on each probe beneath
// them (store.Pool.HealthyOn arms it on the same clock). shutdownProbes builds it, every field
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
// queued-message publishes, and lets the pool stop waiting for leases held by cancelled passes.
// It is returned to main to bound the CI verify watch's end.
func serveUntilStopped(ctx context.Context, cancel context.CancelFunc, server *http.Server, listener net.Listener,
	documentService *docs.Service, pool *store.Pool, armExit func(time.Time), waitBackground, waitIntakes, deregister func(), lost <-chan error,
	outboxStopped <-chan struct{}, httpDrain time.Duration, agent agentShutdown, probes silenceBounds) (time.Time, error) {
	serveErr := make(chan error, 1)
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
	pool.ArmLeaseExit(exitDeadline)
	slog.Info("dispatch: shutting down")
	shutdown(clock.Real(), server, documentService, pool, waitBackground, waitIntakes, deregister, outboxStopped, httpDrain, exitDeadline, agent, probes)
	select {
	case err := <-serveErr:
		return exitDeadline, err
	default:
		return exitDeadline, refused
	}
}

// shutdown stops Dispatch once its process context is cancelled. HTTP first drains the requests
// in flight without changing their handlers' contexts. A message send waits on the listener's
// receipt timeout and may also queue a copy through the publisher. The agent process is stopped
// then (agentShutdown.Stop): no claim is answered a run from then on, every renew waiting is
// answered at once, and the agent's standard input closes, so it exits. That is its stop also
// when the signal went to the server's whole process group, which the agent takes and does
// nothing with (runAgent), so the drain runs before it either way. The document service settles
// the documents owed within documentShutdownTimeout once those requests are done, or httpDrain
// after the signal with some still running. Deployments use httpDrainBeforeDocuments; a test
// process can use a shorter wait (bootConfig.HTTPDrain). The agent's calls in flight are waited
// for until exitDeadline, the latest the document service's budget can end, and the agent's
// socket closes; a call still running then has committed with its landing or not, so the next
// agent makes it once. The record of the agent's exit, the write that frees the runs it held,
// runs from the exit beside the document service and is waited for agentExitRecordWait at most
// once the agent has exited (agentSupervisor.Close): a database that does not answer holds it, so
// it is cancelled then, so that it delays the idle wait below by no more than that, and those
// runs' leases run out.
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
// waits for its finalizer to release the hold through the pool. That wait normally ends 10 s
// inside the latest the document service's budget ends (stopGrace less its 5 s reserve, 25 s
// after the signal). One exception can outlive that bound, by a span no fixed time bounds:
// Client.Close waits behind the writes on nats.go's connection lock, as delivery's
// IntakeWriteDeadline accounts for them, and then a finalizer can spend up to intakeHoldRenew
// (5 s) releasing its hold. The kubelet's kill is safe in that case: it closes the connection and
// the renewal, and the hold lapses. It comes before the pool closes because nothing else keeps the
// pool open for a handler: one waiting on GitHub holds no connection, so waitUntilIdle finds the
// pool idle and its writes would fail on the closed pool once GitHub answered, with its message
// acknowledged all the same. A hold's finalizer has already released its hold before waitIntakes
// returns.
// The database pool closes once every request has answered and no connection of the shared,
// document-rooms or room-appends pool is in use, and once the events outbox has stopped
// (outboxStopped closes when its Run returns; nil is a process with no outbox), which it waits for
// until exitDeadline: the outbox records its last batch and releases the publisher hold through
// that pool. While the database answers, nothing but the runtime's kill
// bounds the wait for the requests, so a write in flight commits and is answered if it finishes
// before the kill. Then deregister takes this process out of the registry of live server
// processes: it runs only once HTTP has drained and the wait for the outbox is over, so a draining
// process counts as live until its last request is answered, and before the pool closes. Closing
// the pool waits by the same rule (closePool): a connection taken after the pools were seen idle
// holds the close until it comes back, or until the database has stopped answering. At the
// serving exit deadline, the lease pool stops waiting for cancelled passes still in their
// callbacks, without releasing their advisory locks. A database that has stopped answering
// (silentProbes health probes in a row, each bounded, paused between and timed by probes,
// shutdownProbes': in a deployment store.HealthProbeTimeout and drainPollInterval on the wall
// clock) holds its connections forever, so Dispatch exits without them and the database rolls
// back whatever they held open. Dispatch deregisters nothing then, since the delete would wait on
// that database too, and its row's heartbeat stops with the process
// instead. The HTTP drain's share (httpDrain), the document service's timeout, the agent's share
// (agentShutdown.Close) and the wait for the outbox run on c, the wall clock in production
// (serveUntilStopped), so a test moves a fake clock through them
// (TestShutdownGivesUpOnAnOutboxThatNeverStopsByTheExitDeadline); the health probes and the
// pauses between them (waitUntilIdle, closePool) run on probes.clock, which every process sets to
// the wall clock (shutdownProbes), and which the stop's row sets to the same fake as c
// (TestSIGTERMWithTheDatabaseUnansweringExitsWithinTheShutdownBudget).
func shutdown(c clock.Clock, server *http.Server, documentService *docs.Service, pool *store.Pool, waitBackground, waitIntakes, deregister func(),
	outboxStopped <-chan struct{}, httpDrain time.Duration, exitDeadline time.Time, agent agentShutdown, probes silenceBounds) {
	drained := make(chan struct{})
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
	if agent != nil {
		agent.Stop()
	}
	documentCtx, cancelDocuments := c.WithTimeout(context.Background(), documentShutdownTimeout)
	defer cancelDocuments()
	if err := documentService.Shutdown(documentCtx); err != nil {
		slog.Warn("dispatch: shutdown document service", "error", err)
	}
	if agent != nil {
		agent.Close(c, exitDeadline)
	}
	waitBackground()
	waitIntakes()
	if waitUntilIdle(drained, pool, probes) {
		waitForOutbox(c, outboxStopped, exitDeadline)
		deregister()
		closePool(pool, probes)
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
// room-appends pool is in use (store.Pool.Use), and reports whether that happened. It gives up only
// once the database has stopped answering, when the connections in use never come back: closing
// the pool would wait on them. bounds times its health probes and the pause after each
// (silenceBounds), both on bounds.clock.
func waitUntilIdle(drained <-chan struct{}, pool *store.Pool, bounds silenceBounds) bool {
	silent := silence{bounds: bounds}
	for {
		before := pool.Use()
		select {
		case <-drained:
			if before.InUse == 0 {
				return true
			}
		default:
		}
		if silent.probe(pool, before) {
			return false
		}
		<-bounds.clock.After(bounds.pause)
	}
}

// closePool closes the pool (store.Pool.Close) and returns once it has closed, or once the
// database has stopped answering. waitUntilIdle saw no connection in use, but work shutdown does
// not stop can take one after that - ygo's persistence worker compacting a room as it exits, which
// takes its connection with no deadline - and Close waits for every connection in use to come
// back. So the close waits by waitUntilIdle's rule: for as long as the database answers, and no
// longer once silentProbes probes in a row have failed with no connection answered meanwhile,
// when Dispatch exits with Close still waiting. bounds times those probes and the pause before
// each, on bounds.clock, as it does waitUntilIdle's. At the serving exit deadline
// store.Pool.Close detaches sessions held by cancelled lease callbacks, but still joins ordinary
// connections. It closes the health probe's pool last, so the probe answers while the other pools
// close.
func closePool(pool *store.Pool, bounds silenceBounds) {
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		pool.Close()
	}()
	silent := silence{bounds: bounds}
	for {
		before := pool.Use()
		select {
		case <-closed:
			return
		case <-bounds.clock.After(bounds.pause):
		}
		if silent.probe(pool, before) {
			return
		}
	}
}

// silence counts the health probes in a row that have failed with no connection of the shared,
// document-rooms or room-appends pool answered meanwhile; silentProbes of them mean the database
// has stopped answering. bounds is what each probe runs within and on (silenceBounds.probeTimeout
// and clock): the bounds of waitUntilIdle or closePool, which built it.
type silence struct {
	failed int
	bounds silenceBounds
}

// probe runs one health probe and reports whether the database has stopped answering, logging
// that Dispatch exits without the connections still in use when it has. before is the pools'
// ConnectionUse read before the wait this probe ends, so a connection the database answered
// during that wait or the probe - given back, made, or closed for its age - starts the count
// again, as an answered probe does. A connection pgx discards after a failure does not
// (store.ConnectionUse.Answered): its pool takes it back only once pgx gives up the cancel request
// it sends, 15 s after the failure, so one that failed when the database stopped answering - the
// registry heartbeat's, as early as 17 s in - would start the count again with nothing answered.
// The probe runs within s.bounds.probeTimeout on s.bounds.clock, and store.Pool.HealthyOn arms
// the store's own bound on that clock beneath it: on the wall clock at store.HealthProbeTimeout,
// a deployment's, the two end together, and a test process's shorter bound ends the probe sooner.
// On a clocktest.Fake the probe ends where the test moves the fake, and no bound on the wall clock
// runs beneath it.
func (s *silence) probe(pool *store.Pool, before store.ConnectionUse) bool {
	probing, cancel := s.bounds.clock.WithTimeout(context.Background(), s.bounds.probeTimeout)
	defer cancel()
	_, err := pool.HealthyOn(probing, s.bounds.clock)
	after := pool.Use()
	if err == nil || after.Answered > before.Answered {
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
