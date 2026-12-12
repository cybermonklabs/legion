package catchup

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
)

// Hooks are the points a test of this package watches or holds a replica's work at (hooks), each
// nil for none.
type Hooks struct {
	// Started is called once a run has passed its queue-age check and taken its reader.
	Started func(ctx context.Context, request listenerwire.CatchupQueuedRequest)
	// Captured is called once a read has captured identity, tail and time, with the tail.
	Captured func(ctx context.Context, request listenerwire.CatchupQueuedRequest, tail uint64)
	// Framed is called after each frame is published, with its mailbox sequence.
	Framed func(ctx context.Context, request listenerwire.CatchupQueuedRequest, seq uint64)
	// Answering is called before a run's answer is published, under the answer's minute.
	Answering func(ctx context.Context, request listenerwire.CatchupQueuedRequest)
	// Answered is called after a run's answer is published and before its acknowledgement.
	Answered func(ctx context.Context, request listenerwire.CatchupQueuedRequest)
	// ReadWaits is called when a stored or daemon read that found nothing is about to subscribe
	// the subject it reads for its wait, with that subject.
	ReadWaits func(ctx context.Context, subject string)
	// ReadSubscribed is called when such a read holds its subscription and has read the store
	// again, finding nothing, with the subject it reads.
	ReadSubscribed func(ctx context.Context, subject string)
	// RecordWriting is called before each conditional write of a context record or a dead-letter
	// record, after its reads, with the record's subject.
	RecordWriting func(ctx context.Context, subject string)
	// NoticePublishing is called once a dead-letter record that names a notice is durable, before
	// its notice is published, with the dead-letter subject.
	NoticePublishing func(ctx context.Context, subject string)
	// RetentionTTL is the session copy TTL the retention rule reads, zero for 72 hours.
	RetentionTTL time.Duration
}

// SetHooks gives cfg the hooks h, which the service New makes of cfg calls.
func SetHooks(cfg *Config, h Hooks) {
	cfg.hooks = hooks{
		started:          h.Started,
		captured:         h.Captured,
		framed:           h.Framed,
		answering:        h.Answering,
		answered:         h.Answered,
		readWaits:        h.ReadWaits,
		readSubscribed:   h.ReadSubscribed,
		recordWriting:    h.RecordWriting,
		noticePublishing: h.NoticePublishing,
		retentionTTL:     h.RetentionTTL,
	}
}
