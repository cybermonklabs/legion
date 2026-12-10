package main

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/censusstate"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
)

// censusStore is the listener's census store (internal/censusstate), the private bucket the stream
// census and the floor counting commit to, with what opens it once the listener's grant is known
// to carry it and what retires it at a shutdown, and the census's series, which it registers on the
// listener's registry at that same moment. It is telemetry: no delivery reads it, it is in no
// listenerCaches, so the self-health monitor never restarts a listener over it, and nothing it
// meets ends the start.
type censusStore struct {
	store *censusstate.Store
	// met is the listener's registry, which series registers on once the grant's evidence came.
	met *metrics.Registry
	// series is the census's series (registerStreamCensusSeries), nil until openOnceGranted
	// registers them, before it opens the store.
	series *streamCensusSeries
	// stop ends the wait for the grant's evidence and the first open; stopOnce closes it once.
	stop     chan struct{}
	stopOnce sync.Once
}

// censusGrantProbeInterval is the wait between the census store's probes of the session consumers'
// grant (sessionDelivery.holdsConsumerGrant) while none has answered yes. Within a refusal episode
// the probe answers from the episode with no call (noGrantBackoff), so a listener whose user lacks
// the grant is asked once per episode; a probe the server did not answer is made again after this.
const censusGrantProbeInterval = 30 * time.Second

// startCensusStore builds the census store of the listener beside relays on the main bus
// connection of their configuration, ties it to that connection - a disconnect stops its copy
// following the bucket, a reconnect moves it, and the connection's drain ends its watcher - and
// opens it in the background only once the listener gives its sessions consumer delivery: a
// session consumer call of the listener succeeded (sessionDelivery.consumerGrantHeld), or the
// store's own bounded probe of that grant did (sessionDelivery.holdsConsumerGrant), which the
// store makes at once and again every censusGrantProbeInterval until one answers yes. The server's
// answer to a session consumer call is the evidence that the NATS user holds a listener grant
// (natsgrant.Listener), which alone carries the census bucket's calls (natsgrant.Census). So a
// listener connecting as a host or Dispatch user never asks for the bucket, and never registers it
// with its keeper. The same evidence registers every census series on met
// (registerStreamCensusSeries), so such a listener serves no line of any of them. The store
// registers the bucket with the client's one keeper (bus.Client.KeepBucket) each time an attempt
// of its own opens it, so the keeper reads the bucket only once the grant has let the store open
// it, and the keeper the connect started is the only one. A bucket that does not open is logged
// once and attempted again in the background and at each connection event
// (censusstate.Store.Open). An edge listener, whose grant holds none of the bucket's calls
// (natsgrant.Edge), gets nil, a store that does not run and whose stop does nothing; so does a
// connection that gives no JetStream context, logged at ERROR.
// Neither registers a census series.
func startCensusStore(relays *sessionRelays, replicas int, met *metrics.Registry, options ...censusstate.Option) *censusStore {
	if relays.cfg.edge != nil {
		return nil
	}
	client, logger := relays.cfg.client, relays.cfg.logger
	store, err := censusstate.New(client.Connection(), append([]censusstate.Option{
		censusstate.WithReplicas(replicas),
		censusstate.WithLogger(logger.Slog()),
		censusstate.WithOpenWait(storeRequestWait()),
		censusstate.WithServeWait(storeRequestWait()),
		censusstate.WithOpened(func() { client.KeepBucket(bus.CensusBucket) }),
	}, options...)...)
	if err != nil {
		logger.Error("the census store was not built; this listener commits and serves no census record for its life",
			slog.String("bucket", bus.CensusBucket), slog.String("error", err.Error()))
		return nil
	}
	c := &censusStore{store: store, met: met, stop: make(chan struct{})}
	client.AddDisconnectHook(store.Disconnected)
	client.AddReconnectHook(censusStoreMoveHook(store, logger))
	client.AddDrainHook(store.EndWatch)
	go c.openOnceGranted(relays.delivery)
	return c
}

// openOnceGranted registers the census series and opens the store once delivery holds the session
// consumers' grant, unless the listener stops first: it probes the grant at once, each probe
// bounded by bus.RequestTimeout, and again at each censusGrantProbeInterval until a probe or another
// consumer call of the listener answers yes. The stop also ends a probe and the open's first attempt.
func (c *censusStore) openOnceGranted(delivery *sessionDelivery) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		select {
		case <-c.stop:
			cancel()
		case <-ctx.Done():
		}
	}()
	if awaitConsumerGrant(ctx, delivery) {
		c.series = registerStreamCensusSeries(c.met, c.store)
		c.store.Open(ctx)
	}
}

// awaitConsumerGrant waits until delivery holds the session consumers' grant, as openOnceGranted
// says, and reports whether it does; it answers false once ctx ends.
func awaitConsumerGrant(ctx context.Context, delivery *sessionDelivery) bool {
	granted := delivery.consumerGrantHeld()
	for {
		probe, probed := context.WithTimeout(ctx, bus.RequestTimeout)
		holds := delivery.holdsConsumerGrant(probe)
		probed()
		if holds {
			return true
		}
		wait := time.NewTimer(censusGrantProbeInterval)
		select {
		case <-ctx.Done():
			wait.Stop()
			return false
		case <-granted:
			wait.Stop()
			return true
		case <-wait.C:
		}
	}
}

// censusStoreMoveHook is the census store's reconnect hook: it moves the store to conn
// (censusstate.Store.Rewatch) and answers nil, logging a WARN for a move that failed while its run
// was live, as knownSessionMoveHook does for the known-session store: a hook's error would fail
// the whole hook run and report the bus degraded over a bucket no delivery reads, and the store
// retries a failed move itself.
func censusStoreMoveHook(store *censusstate.Store, logger *logging.Logger) func(context.Context, *nats.Conn) error {
	return func(ctx context.Context, conn *nats.Conn) error {
		if err := store.Rewatch(ctx, conn); err != nil && !bus.RunEnded(ctx, conn) {
			logger.Warn("the census store did not move to the recovered connection; the store retries the move on its own backoff",
				slog.String("bucket", bus.CensusBucket), slog.String("error", err.Error()))
		}
		return nil
	}
}

// stopWatch retires the store for a shutdown, before the main client's drain, whose drain hook
// then ends its watcher (censusstate.Store.EndWatch): no open is made after it, and a first open
// still waiting for the grant's evidence never begins. A nil store, an edge listener's, stops
// nothing.
func (c *censusStore) stopWatch() {
	if c == nil {
		return
	}
	c.stopOnce.Do(func() { close(c.stop) })
	c.store.StopWatch()
}
