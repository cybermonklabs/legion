package envoybus

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

// CIRecordWrite is one live put from the CI record watch.
type CIRecordWrite struct {
	Key      string
	Value    []byte
	Revision uint64
	Created  time.Time
}

// WatchCIRecords follows CI puts on the publisher's current connection. attached runs after the
// watch is attached and before its first write is handled. A replaced connection ends this watch
// so the caller can attach it again and repeat its recovery marking.
func (p *Publisher) WatchCIRecords(ctx context.Context, attached func(maxAge time.Duration) error, write func(CIRecordWrite) error) error {
	return bus.WatchDispatchCIRecords(ctx, p.client, attached, func(key string, value []byte, revision uint64, created time.Time) error {
		return write(CIRecordWrite{Key: key, Value: value, Revision: revision, Created: created})
	})
}
