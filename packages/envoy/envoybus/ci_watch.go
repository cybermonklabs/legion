package envoybus

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
)

// CIRecordWrite is one put of a CI record, as the CI record watch reads it.
type CIRecordWrite struct {
	Key      string
	Value    []byte
	Revision uint64
	Created  time.Time
}

// WatchCIRecords follows CI puts on the publisher's current connection. Once the watch is attached,
// held takes each record the bucket holds, then attached runs, then write takes each live put, one
// put after another. A put made between the two reads reaches both held and write. A replaced
// connection ends this watch, so the caller can attach it again and repeat its recovery marking.
func (p *Publisher) WatchCIRecords(ctx context.Context, held func(CIRecordWrite) error, attached func(maxAge time.Duration) error, write func(CIRecordWrite) error) error {
	return bus.WatchDispatchCIRecords(ctx, p.client, ciRecordWrite(held), attached, ciRecordWrite(write))
}

func ciRecordWrite(take func(CIRecordWrite) error) func(string, []byte, uint64, time.Time) error {
	return func(key string, value []byte, revision uint64, created time.Time) error {
		return take(CIRecordWrite{Key: key, Value: value, Revision: revision, Created: created})
	}
}

// CIRecordRevisions samples the version of CI records from a watch of their metadata, so that a
// caller validates a kept answer without a read of the bucket.
type CIRecordRevisions struct {
	revisions *cistore.RecordRevisions
}

// CIRecordRevisions is the sampler over the publisher's connection. It answers nothing until its
// Run has read every record. It reads the time on c, and on the real clock when c is nil.
func (p *Publisher) CIRecordRevisions(c clock.Clock) *CIRecordRevisions {
	if c == nil {
		c = clock.Real()
	}
	return &CIRecordRevisions{revisions: cistore.NewRecordRevisions(p.client, c)}
}

// Run watches the records until ctx ends, and attaches again after its connection changes.
func (r *CIRecordRevisions) Run(ctx context.Context) { r.revisions.Run(ctx) }

// Revisions samples the version of the records of keys and the watch's generation together.
// watched is false while the watch has not read every record.
func (r *CIRecordRevisions) Revisions(keys []string) (version string, generation uint64, watched bool) {
	return r.revisions.Revisions(keys)
}
