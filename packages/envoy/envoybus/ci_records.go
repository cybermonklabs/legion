package envoybus

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cistore"
)

// CIRecords reads the stored bytes of CI head records on its publisher's connection.
type CIRecords struct {
	reader *cistore.ClientReader
}

// CIRecords selects the exact repository spelling, or every matching spelling for a settler.
// The scan uses c when non-nil and otherwise the real clock.
func (p *Publisher) CIRecords(settler bool, c clock.Clock) *CIRecords {
	options := []cistore.ReaderOption{cistore.WithReaderClock(c)}
	if settler {
		options = append(options, cistore.WithSettlerLookup())
	}
	return &CIRecords{reader: cistore.NewClientReader(p.client, options...)}
}

// Head reads undecoded leader records for one head and the age limit applied to them.
func (r *CIRecords) Head(ctx context.Context, owner, repo, number, sha string) ([]cievidence.StoredRecord, time.Duration, error) {
	return r.reader.HeadRecords(ctx, owner, repo, number, sha)
}
