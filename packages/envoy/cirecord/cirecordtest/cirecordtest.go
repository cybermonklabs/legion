// Package cirecordtest is the test kit of cirecord: the listener's CI store (internal/cistore),
// its options, its summary loop and the options of a CI record's watch (internal/kvwatch), for
// the tests of code outside Envoy's tree that run against the CI state bucket, such as Dispatch's
// CI results tests. It holds only aliases and forwarders, so internal/cistore stays the one place
// the store is described and changed.
package cirecordtest

import (
	"context"
	"testing"
	"time"

	nats "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cistore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch/kvwatchtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/listenertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

type (
	Store     = cistore.Store
	Option    = cistore.Option
	Publisher = cistore.Publisher
)

func Open(ctx context.Context, nc *nats.Conn, logger *logging.Logger, opts ...Option) (*Store, error) {
	return cistore.Open(ctx, nc, logger, opts...)
}

// OpenStore forwards to internal/listenertest.OpenCIStore: the store stops its watcher when the
// test ends.
func OpenStore(t testing.TB, conn *nats.Conn, opts ...Option) *Store {
	t.Helper()
	return listenertest.OpenCIStore(t, conn, opts...)
}

func WithReplicas(n int) Option {
	return cistore.WithReplicas(n)
}

func WithTTL(d time.Duration) Option {
	return cistore.WithTTL(d)
}

func WithClock(c clock.Clock) Option {
	return cistore.WithClock(c)
}

func WithVerify(on bool) Option {
	return cistore.WithVerify(on)
}

func WithMergeWindowApp(id string) Option {
	return cistore.WithMergeWindowApp(id)
}

func WithVerdictApp(id string) Option {
	return cistore.WithVerdictApp(id)
}

func SettlementReady(st cistore.State) bool {
	return cistore.SettlementReady(st)
}

func StartSummaryLoop(ctx context.Context, store *Store, pub Publisher, debounce time.Duration, tick time.Duration, held *metrics.Gauge, logger *logging.Logger) <-chan struct{} {
	return cistore.StartSummaryLoop(ctx, store, pub, debounce, tick, held, logger)
}

// The options of a CI record's watch (cirecord.NewVerifyWatch).
type (
	WatchOption = kvwatch.Option
	WatchTimer  = kvwatch.Timer
)

func WithWatchAfterFunc(after kvwatch.AfterFunc) WatchOption {
	return kvwatch.WithAfterFunc(after)
}

func WithWatchScanIdleAfterFunc(after kvwatch.AfterFunc) WatchOption {
	return kvwatch.WithScanIdleAfterFunc(after)
}

func WithWatchNow(now func() time.Time) WatchOption {
	return kvwatch.WithNow(now)
}

func WithoutWatchStreamProbe() WatchOption {
	return kvwatchtest.WithoutStreamProbe()
}
