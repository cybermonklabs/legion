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

const stopGrace = 30 * time.Second

const natsExitCloseBound = 2 * time.Second

const shutdownExitReserve = 2*natsExitCloseBound + time.Second

func closeNATSOnExit(clk clock.Clock, client string, closeClient func()) {
	timer := clk.NewTimer(natsExitCloseBound)
	defer timer.Stop()
	closed := make(chan struct{})
	go func() {
		closeClient()
		close(closed)
	}()
	select {
	case <-closed:
	case <-timer.C():
		select {
		case <-closed:
			return
		default:
		}
		slog.Warn("dispatch: NATS close timed out at exit", "client", client, "bound", natsExitCloseBound)
	}
}

const documentShutdownTimeout = docs.ShutdownDrainBudget + documentShutdownReserve

const documentShutdownReserve = 5 * time.Second

const httpDrainBeforeDocuments = stopGrace - shutdownExitReserve - documentShutdownTimeout

const silentProbes = 3

const drainPollInterval = 250 * time.Millisecond

type silenceBounds struct {
	clock               clock.Clock
	probeTimeout, pause time.Duration
}

func shutdownProbes(probe time.Duration) silenceBounds {
	if probe <= 0 {
		return silenceBounds{clock: clock.Real(), probeTimeout: store.HealthProbeTimeout, pause: drainPollInterval}
	}
	return silenceBounds{clock: clock.Real(), probeTimeout: probe, pause: min(probe/8, drainPollInterval)}
}

type processPools struct {
	shared      *store.Pool
	documents   *docs.Service
	features    []*store.PurposePool
	githubLanes *ratelimit.GraphQLLanes
	leases      *store.LeaseCallers
	health      *store.HealthProbe
}

func (p processPools) use() store.ConnectionUse {
	if p.documents == nil {
		return store.ConnectionUseOf(p.shared)
	}
	rooms, roomAppends := p.documents.RoomPools()
	return store.ConnectionUseOf(p.shared, rooms, roomAppends)
}

var processStarted = time.Now()

func startServing(cancel context.CancelFunc, server *http.Server, listener net.Listener) <-chan error {
	serveErr := make(chan error, 1)
	go func() {
		slog.Info("dispatch: listening", "addr", listener.Addr().String(), "since_start_ms", time.Since(processStarted).Milliseconds())
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("dispatch: serve", "error", err)
			serveErr <- err
			cancel()
		}
	}()
	return serveErr
}

func serveUntilStopped(ctx context.Context, cancel context.CancelFunc, server *http.Server, serveErr <-chan error,
	pools processPools, armExit func(time.Time), waitBackground, waitIntakes, deregister func(), lost <-chan error, outboxStopped <-chan struct{}, httpDrain time.Duration, probes silenceBounds) (time.Time, error) {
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

func shutdown(c clock.Clock, server *http.Server, pools processPools, waitBackground, waitIntakes, deregister func(), outboxStopped <-chan struct{}, httpDrain time.Duration, exitDeadline time.Time, probes silenceBounds) {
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

func waitForOutbox(c clock.Clock, outboxStopped <-chan struct{}, by time.Time) {
	if outboxStopped == nil {
		return
	}
	deadline, cancel := c.WithDeadline(context.Background(), by)
	defer cancel()
	select {
	case <-outboxStopped:
	case <-deadline.Done():
		select {
		case <-outboxStopped:
			return
		default:
		}
		slog.Warn("dispatch: close the pool with the events outbox still stopping", "deadline", by)
	}
}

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

func closePool(pools processPools, bounds silenceBounds) {
	closed := make(chan struct{})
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
		pools.health.Close()
	}()
	silent := silence{bounds: bounds}
	for {
		before := pools.use()
		select {
		case <-closed:
			return
		case <-bounds.clock.After(bounds.pause):
		}
		if silent.probe(pools, before) {
			return
		}
	}
}

type silence struct {
	failed int
	bounds silenceBounds
}

func (s *silence) probe(pools processPools, before store.ConnectionUse) bool {
	probing, cancel := s.bounds.clock.WithTimeout(context.Background(), s.bounds.probeTimeout)
	defer cancel()
	_, err := pools.health.SchemaVersionOn(probing, s.bounds.clock)
	after := pools.use()
	if err == nil || after.Returned > before.Returned {
		s.failed = 0
		return false
	}
	if s.failed++; s.failed < silentProbes {
		return false
	}
	if errors.Is(err, store.ErrPoolClosed) {
		slog.Warn("dispatch: exit with the health probe's close still waiting for its pool's connections or a failed health connection's cleanup",
			"failed_probes", s.failed)
		return true
	}
	slog.Warn("dispatch: exit with database connections still in use once the database stopped answering",
		"in_use", after.InUse, "failed_probes", s.failed, "error", err)
	return true
}
