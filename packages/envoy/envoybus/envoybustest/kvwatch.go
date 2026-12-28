package envoybustest

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
)

type (
	Entry    = kvwatch.Entry
	ReadWait = kvwatchtest.ReadWait
)

const ScanIdleTimeout = kvwatch.ScanIdleTimeout

func ScanExistingKeys(ctx context.Context, kv KeyValue, keys string, what string, idle time.Duration, log *slog.Logger, visitLive func(Entry) error, opts ...kvwatch.ScanOption) (kvwatch.KeyScan, error) {
	return kvwatch.ScanExistingKeys(ctx, kv, keys, what, idle, log, visitLive, opts...)
}

func ScanMetaOnly() kvwatch.ScanOption {
	return kvwatch.ScanMetaOnly()
}

func NewWindowWatch(kv jetstream.KeyValue) *kvwatchtest.WindowWatch {
	return kvwatchtest.NewWindowWatch(kv)
}

func FinishHeldRead(t testing.TB, window *kvwatchtest.WindowWatch, waits *ReadWait, w *kvwatch.Watcher) {
	t.Helper()
	kvwatchtest.FinishHeldRead(t, window, waits, w)
}
