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
// census and the floor counting commit to, with what opens it once the listener's durable is bound
// and its grant is known to carry the bucket, and what retires it at a shutdown, the census's
// series, which it registers on the listener's registry at that same moment, and the census's
// frontier engine, which it runs from then on. It is telemetry: no delivery reads it, it is in no
// listenerCaches, so the self-health monitor never restarts a listener over it, and nothing it
// meets ends the start.
type censusStore struct {
	store *censusstate.Store
	// met is the listener's registry, which series registers on once the grant's evidence came.
	met *metrics.Registry
	// series is the census's series (registerStreamCensusSeries), nil until openOnceGranted
	// registers them, before it opens the store.
	series *streamCensusSeries
	// frontier is the census's frontier engine (census_frontier.go), which openOnceGranted runs
	// once it has opened the store, and which a shutdown drains before the connections that
	// carry its commit and its acknowledgements (drain).
	frontier *censusFrontier
	// floor is the floor counting (floor_count.go), which the engine runs at each of its reads of
	// the consumer list, after the census's own classification, and releases each time it stops
	// holding the count (censusFrontier.atLoss), and whose series openOnceGranted registers beside
	// the census's.
	floor *floorCounter
	// delivery is the listener's session delivery, whose grant to the session consumers' calls the
	// open waits for (openOnceGranted).
	delivery *sessionDelivery
	// stop ends the wait for the grant's evidence, the first open and the engine's run, and keeps a
	// start after it from starting them (startAfterBind); stopOnce closes it once.
	stop     chan struct{}
	stopOnce sync.Once
}

// censusGrantProbeInterval is the wait between the census store's probes of the session consumers'
// grant (sessionDelivery.holdsConsumerGrant) while none has answered yes. Within a refusal episode
// the probe answers from the episode with no call (noGrantBackoff), so a listener whose user lacks
// the grant is asked once per episode; a probe the server did not answer is made again after this.
const censusGrantProbeInterval = 30 * time.Second

// startCensusStore builds the census store of the listener beside relays on the main bus
// connection of their configuration and ties it to that connection - a disconnect stops its copy
// following the bucket, a reconnect moves it, and the connection's drain ends its watcher - with
// no request: no hook asks the server anything for a store that has not opened
// (censusstate.Store.Rewatch), and the store sends its first request only once startAfterBind
// starts it, which main does once the listener's first bind of its own durable has succeeded. So a
// listener whose bind fails makes no census call, the probe below included. Once started, the
// store opens in the background only once the listener gives its sessions consumer delivery: a
// session consumer call of the listener succeeded (sessionDelivery.consumerGrantReady), or the
// store's own bounded probe of that grant did (sessionDelivery.holdsConsumerGrant), which the
// store makes at its start and again every censusGrantProbeInterval until one answers yes. The
// server's answer to a session consumer call is the evidence that the NATS user holds a listener
// grant (natsgrant.Listener), which alone carries the census bucket's calls (natsgrant.Census). So
// a listener connecting as a host or Dispatch user never asks for the bucket, and never registers
// it with its keeper. The same evidence registers every census series on met
// (registerStreamCensusSeries), so such a listener serves no line of any of them, and starts the
// census's frontier engine (censusFrontier.run), so such a listener neither makes nor pulls the
// census durable. The engine pulls that durable on the relays' session-consumer connection, reads
// the stream's stored messages and commits through the main connection, judges each batch on the
// listener's own copies, the interest registry and the known-session store of the relays'
// configuration, and reads the stream's consumer list every listInterval. The store
// registers the bucket with the client's one keeper (bus.Client.KeepBucket) each time an attempt
// of its own opens it, so the keeper reads the bucket only once the grant has let the store open
// it, and the keeper the connect started is the only one. A bucket that does not open is logged
// once and attempted again in the background and at each connection event
// (censusstate.Store.Open). An edge listener, whose grant holds none of the bucket's calls
// (natsgrant.Edge), gets nil, a store that does not run and whose start and stop do nothing; so
// does a connection that gives no JetStream context, logged at ERROR.
// Neither registers a census series or runs the census.
func startCensusStore(relays *sessionRelays, replicas int, listInterval time.Duration, met *metrics.Registry, options ...censusstate.Option) *censusStore {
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
	copies := &listenerDeps{registry: relays.cfg.registry, known: relays.cfg.known}
	c := &censusStore{store: store, met: met, delivery: relays.delivery, stop: make(chan struct{}), frontier: newCensusFrontier(censusFrontierConfig{
		store:     store,
		consumers: relays.delivery.consumers,
		client:    client,
		judge: func(ctx context.Context, durables *censusDurables, batch []bus.CensusMessage) ([]censusCount, error) {
			return judgeCensusBatch(ctx, copies, durables, batch)
		},
		logger:       logger,
		pinnedTTL:    listenerCensusPinnedTTL,
		listInterval: listInterval,
		requestWait:  storeRequestWaitOr(bus.RequestTimeout),
		retryWait:    censusRetryWait,
	})}
	c.floor = newFloorCounter(floorConfig{
		store: store, consumers: relays.delivery.consumers, client: client, logger: logger,
		bound: listenerFloorPendingBound, readBound: floorReadBound, requestWait: storeRequestWaitOr(bus.RequestTimeout),
	})
	classify := c.frontier.atListRead
	c.frontier.atListRead = func(ctx context.Context, list bus.ConsumerList) {
		classify(ctx, list)
		c.floor.tick(ctx, c.frontier.pin, list)
	}
	c.frontier.atLoss = c.floor.release
	observeCensusStore(store)
	client.AddDisconnectHook(store.Disconnected)
	client.AddReconnectHook(censusStoreMoveHook(store, logger))
	client.AddDrainHook(store.EndWatch)
	return c
}

// A failed durable bind must send no census request. main therefore calls startAfterBind only
// after that bind succeeds. ClickHouse's durable create probes the session consumers' grant
// before the bind (ensureClickHouseDurable); while that answer is cached, the census's first
// request opens its bucket, not another grant probe. A self-health rebind does not restart it.
func (c *censusStore) startAfterBind() {
	if c == nil {
		return
	}
	select {
	case <-c.stop:
		return
	default:
	}
	go c.openOnceGranted()
}

// openOnceGranted registers the census series, opens the store and runs the census's frontier
// engine once the listener's delivery holds the session consumers' grant, unless the listener
// stops first: it probes the grant at once, each probe bounded by bus.RequestTimeout, and again at
// each censusGrantProbeInterval until a probe or another consumer call of the listener answers
// yes. The stop also ends a probe, the open's first attempt and the engine's run, which this
// goroutine makes after the open, so the engine reads the series this goroutine registered.
func (c *censusStore) openOnceGranted() {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		select {
		case <-c.stop:
			cancel()
		case <-ctx.Done():
		}
	}()
	if awaitConsumerGrant(ctx, c.delivery) {
		c.series = registerStreamCensusSeries(c.met, c.store)
		c.floor.series = registerFloorSeries(c.met, c.store)
		c.store.Open(ctx)
		c.frontier.run(ctx, c.series)
	}
}

// awaitConsumerGrant waits until delivery holds the session consumers' grant, as openOnceGranted
// says, and reports whether it does; it answers false once ctx ends.
func awaitConsumerGrant(ctx context.Context, delivery *sessionDelivery) bool {
	granted := delivery.consumerGrantReady()
	for {
		probe, probed := context.WithTimeout(ctx, bus.RequestTimeout)
		holds, err := delivery.holdsConsumerGrant(probe)
		probed()
		if holds {
			return true
		}
		if err != nil && ctx.Err() == nil {
			delivery.logger.LogEvent(slog.LevelDebug, "the census store could not read the session consumers' grant; it asks again at its next probe",
				slog.String("error", err.Error()))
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

// stopCounting cancels the census fetch in flight at the start of a shutdown, without cancelling
// its commits; it waits for nothing. A nil store, an edge listener's, stops nothing.
func (c *censusStore) stopCounting() {
	if c == nil {
		return
	}
	c.frontier.stopPulling()
}

// drain waits for the census to record what it owes before the stop (censusFrontier.drain): a batch
// it counted, committed and acknowledged, and the messages of one whose commit could not be made,
// so the listener that takes the count next counts none of them. It waits for no fetch in flight,
// which holds nothing counted. The wait has no deadline of its own and ends once that record
// lands, once the census no longer holds the count, or with the process. A shutdown calls it
// before it drains the session-consumer connection, which carries the batch's acknowledgements,
// and before the main client's drain and the store's retirement (stopWatch), which carry its
// commits and end the engine's context. A nil store, an edge listener's, drains nothing.
func (c *censusStore) drain() {
	if c == nil {
		return
	}
	c.frontier.drain()
}

// stopWatch retires the store for a shutdown, before the main client's drain, whose drain hook
// then ends its watcher (censusstate.Store.EndWatch): no open is made after it, a store the first
// bind has not started yet never starts (startAfterBind), a first open still waiting for the
// grant's evidence never begins, and the census's engine ends at its next step. A nil store, an
// edge listener's, stops nothing.
func (c *censusStore) stopWatch() {
	if c == nil {
		return
	}
	c.stopOnce.Do(func() { close(c.stop) })
	c.store.StopWatch()
}
