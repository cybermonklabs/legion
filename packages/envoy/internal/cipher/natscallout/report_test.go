//go:build unix

package natscallout

import (
	"context"
	"fmt"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type countingHandler struct {
	slog.Handler
	inFlight, most *atomic.Int32
}

func newCountingHandler(inner slog.Handler) countingHandler {
	return countingHandler{Handler: inner, inFlight: &atomic.Int32{}, most: &atomic.Int32{}}
}

func (h countingHandler) Handle(ctx context.Context, record slog.Record) error {
	n := h.inFlight.Add(1)
	defer h.inFlight.Add(-1)
	for most := h.most.Load(); n > most && !h.most.CompareAndSwap(most, n); most = h.most.Load() {
	}
	return h.Handler.Handle(ctx, record)
}

func (h countingHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return countingHandler{Handler: h.Handler.WithAttrs(attrs), inFlight: h.inFlight, most: h.most}
}

func (h countingHandler) WithGroup(name string) slog.Handler {
	return countingHandler{Handler: h.Handler.WithGroup(name), inFlight: h.inFlight, most: h.most}
}

func (t *tally) count(key string) int64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.counts[key]
}

//nolint:paralleltest // the hub must read each refusal within its deployed authorization timeout (testnats.CalloutAuthTimeout).
func TestAStalledLogHoldsOneWriteAndCountsTheRest(t *testing.T) {
	keys := testnats.NewCalloutKeys(t)
	server, url := startDebugCalloutServer(t, keys)
	log := newStalledLog()
	handler := newCountingHandler(slog.NewTextHandler(log, nil))
	service := startWithStalledLogger(t, url, keys, Deps{Log: slog.New(handler)}, log)
	stallWithALine(t, server, url, log, noCredentialReason)

	const moreRefusals = 50
	for i := range moreRefusals {
		requireRefusedAtOnce(t, server, url, fmt.Sprintf("#%d after the log stalled", i+1), noCredentialReason)
	}
	refusals := service.answer.refusals
	testwait.Until(t, "all fifty refusals in the tally while the log is stalled", func() (int64, bool) {
		count := refusals.count(labelNoCredential)
		return count, count == moreRefusals
	})
	require.LessOrEqual(t, handler.most.Load(), int32(1), "more than the reporter's one record was logged at once on the stalled log")
	refusals.mu.Lock()
	defer refusals.mu.Unlock()
	require.LessOrEqual(t, len(refusals.counts), 1, "the refusals since the last line are kept by more than their one label: %v", refusals.counts)
}

func TestLoginLevelLoopGoesOnWhileTheLogIsStalled(t *testing.T) {
	t.Parallel()
	keys := testnats.NewCalloutKeys(t)
	_, url := startQuickCalloutServer(t, keys)
	log := newStalledLog()
	log.stalled.Store(true)
	service := startTuned(t, url, keys, Deps{Log: slog.New(slog.NewTextHandler(log, nil))}, Decide, replicaLiveness(10*time.Millisecond, 10*time.Second))
	log.releaseAtCleanup(t)
	log.awaitStuck(t)

	before, _, _ := service.hub.Connection()
	require.NoError(t, hubConn(t, service).ForceReconnect())
	testwait.Until(t, "the service to connect again", func() (uint64, bool) {
		epoch, connected, _ := service.hub.Connection()
		return epoch, connected && epoch > before
	})
	require.NoError(t, service.Ready(testwait.Context(t)), "the service did not ask the hub again while the log was stalled")
}

func TestTheDropMetricMovesWhileTheLogIsStalled(t *testing.T) {
	t.Parallel()
	keys := testnats.NewCalloutKeys(t)
	_, url := startQuickCalloutServer(t, keys)
	registry := metrics.New()
	log, _ := startWithStalledLog(t, url, keys, Deps{Metrics: NewMetrics(registry)}, replicaWaitingBound(0), replicaRefusingBound(0))
	log.stalled.Store(true)

	giveUp := testwait.UntilGiveUp(t)
	for attempt := 1; attempt <= 2; attempt++ {
		go func() {
			if nc, err := nats.Connect(url, nats.NoReconnect(), nats.Timeout(giveUp)); err == nil {
				nc.Close()
			}
		}()
		testwait.Until(t, fmt.Sprintf("drop %d in the metric with the log stalled", attempt), func() (int, bool) {
			drops := droppedFor(t, registry, dropPastBounds)
			return drops, drops == attempt
		})
		if attempt == 1 {
			log.awaitStuck(t)
		}
	}
}

func TestAClosingReplicaCountsWhatNatsDroppedSinceItsLastTick(t *testing.T) {
	t.Parallel()
	hold := newDeliveryHold()
	keys := testnats.NewCalloutKeys(t)
	_, url := startQuickCalloutServer(t, keys)
	registry := metrics.New()
	service := startTuned(t, url, keys, Deps{Metrics: NewMetrics(registry)}, Decide,
		replicaWaitingBound(0), replicaRefusingBound(0), replicaLiveness(time.Hour, 2*time.Hour), replicaHoldDelivery(hold))
	t.Cleanup(hold.release)
	hold.arm()

	giveUp := testwait.UntilGiveUp(t)
	connect := func() {
		if nc, err := nats.Connect(url, nats.NoReconnect(), nats.Timeout(giveUp)); err == nil {
			nc.Close()
		}
	}
	go connect()
	testwait.Receive(t, "the first delivery held outside the subscription", hold.entered)
	for range 3 {
		go connect()
	}
	testwait.Until(t, "nats.go dropping the two past the one that the subscription holds", func() (int, bool) {
		dropped := service.hub.countDropped()
		return dropped, dropped == 2
	})
	hold.release()
	testwait.Returns(t, "the replica to close and count the drops", service.Close)
	require.Contains(t, scrape(t, registry), `broker_nats_callout_dropped_total{reason="`+dropLabels[dropPendingLimit]+`"} 2`, "the drops since the last tick never reached the metric")
}
