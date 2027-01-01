package envoybustest

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch/kvwatchtest"
)

type (
	Entry          = kvwatch.Entry
	HeldStreamRead = kvwatchtest.HeldStreamRead
)

const (
	ScanIdleTimeout        = kvwatch.ScanIdleTimeout
	BackoffScanIdleTimeout = kvwatch.BackoffScanIdleTimeout
)

func ScanExistingKeys(ctx context.Context, kv KeyValue, keys string, what string, idle time.Duration, log *slog.Logger, visitLive func(Entry) error, opts ...kvwatch.ScanOption) (kvwatch.KeyScan, error) {
	return kvwatch.ScanExistingKeys(ctx, kv, keys, what, idle, log, visitLive, opts...)
}

func NewHeldStreamRead(t testing.TB, streams jetstream.JetStream) *HeldStreamRead {
	t.Helper()
	return kvwatchtest.NewHeldStreamRead(t, streams)
}

func ScanMetaOnly() kvwatch.ScanOption {
	return kvwatch.ScanMetaOnly()
}
