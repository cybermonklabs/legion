package envoybustest

import (
	"context"
	"log/slog"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
)

type Entry = kvwatch.Entry

const ScanIdleTimeout = kvwatch.ScanIdleTimeout

func ScanExistingKeys(ctx context.Context, kv KeyValue, keys string, what string, idle time.Duration, log *slog.Logger, visitLive func(Entry) error, opts ...kvwatch.ScanOption) (kvwatch.KeyScan, error) {
	return kvwatch.ScanExistingKeys(ctx, kv, keys, what, idle, log, visitLive, opts...)
}

func ScanMetaOnly() kvwatch.ScanOption {
	return kvwatch.ScanMetaOnly()
}
