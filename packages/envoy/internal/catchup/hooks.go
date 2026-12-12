package catchup

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
)

// hooks are the points at which a test of this package watches a replica's work or holds it, so a
// test makes a reader busy, a read slow or an answer late on purpose rather than by timing luck. The
// package's own tests set them on a Config (export_test.go); in production every function is nil
// and retentionTTL is zero, and the service runs as if none were there. Each function is called on
// the run's own goroutine, with the run's context, which a stop ends, or with the narrower bound
// its point runs under; a hook that holds the run returns once that context ends.
type hooks struct {
	// started is called once a run has passed its queue-age check and taken its reader, before
	// its first read.
	started func(ctx context.Context, request listenerwire.CatchupQueuedRequest)
	// captured is called once a read has captured the mailbox stream's identity, its tail and the
	// service's time together, with that tail, before its reader is made. A read that starts again
	// after an identity change is called again. ctx carries the read bound D.
	captured func(ctx context.Context, request listenerwire.CatchupQueuedRequest, tail uint64)
	// framed is called after each frame is published, with the frame's mailbox sequence. ctx
	// carries the read bound D.
	framed func(ctx context.Context, request listenerwire.CatchupQueuedRequest, seq uint64)
	// answering is called before a run's answer is published. ctx carries the minute after the
	// reads end in which the answer is published or given up.
	answering func(ctx context.Context, request listenerwire.CatchupQueuedRequest)
	// answered is called after a run's answer is published and before the request is
	// acknowledged.
	answered func(ctx context.Context, request listenerwire.CatchupQueuedRequest)
	// readWaits is called when a stored read or a daemon read that found nothing to answer is
	// about to subscribe the subject it reads for its wait, with that subject. A publish there
	// before the subscription takes is heard by no notification, so a test publishes here to see
	// the read find it all the same.
	readWaits func(ctx context.Context, subject string)
	// readSubscribed is called when such a read holds its subscription and has read the store
	// again, still finding nothing, with the subject it reads: from here only a notification
	// wakes it before its wait ends.
	readSubscribed func(ctx context.Context, subject string)
	// recordWriting is called before each conditional write of a context record or a dead-letter
	// record, after the reads the write is conditional on, with the record's subject: a write
	// stored here lands after those reads, so the service's write is refused and decides again on
	// it.
	recordWriting func(ctx context.Context, subject string)
	// noticePublishing is called once a dead-letter record that names a notice is durable, before
	// the service publishes the notice under the nonce that record holds, with the dead-letter
	// subject: a message stored here under that nonce is one the notice's publish is answered as a
	// duplicate of.
	noticePublishing func(ctx context.Context, subject string)
	// retentionTTL takes the place of a session copy's TTL in the retention rule, so a test
	// shortens the 72 hours to what the copies it writes carry; zero keeps native.FanoutCopyTTL.
	retentionTTL time.Duration
}

func (h hooks) runStarted(ctx context.Context, request listenerwire.CatchupQueuedRequest) {
	if h.started != nil {
		h.started(ctx, request)
	}
}

func (h hooks) tailCaptured(ctx context.Context, request listenerwire.CatchupQueuedRequest, tail uint64) {
	if h.captured != nil {
		h.captured(ctx, request, tail)
	}
}

func (h hooks) framePublished(ctx context.Context, request listenerwire.CatchupQueuedRequest, seq uint64) {
	if h.framed != nil {
		h.framed(ctx, request, seq)
	}
}

func (h hooks) answerDue(ctx context.Context, request listenerwire.CatchupQueuedRequest) {
	if h.answering != nil {
		h.answering(ctx, request)
	}
}

func (h hooks) answerPublished(ctx context.Context, request listenerwire.CatchupQueuedRequest) {
	if h.answered != nil {
		h.answered(ctx, request)
	}
}

func (h hooks) readWaiting(ctx context.Context, subject string) {
	if h.readWaits != nil {
		h.readWaits(ctx, subject)
	}
}

func (h hooks) readNotifiedOnly(ctx context.Context, subject string) {
	if h.readSubscribed != nil {
		h.readSubscribed(ctx, subject)
	}
}

func (h hooks) recordWrites(ctx context.Context, subject string) {
	if h.recordWriting != nil {
		h.recordWriting(ctx, subject)
	}
}

func (h hooks) noticeDue(ctx context.Context, subject string) {
	if h.noticePublishing != nil {
		h.noticePublishing(ctx, subject)
	}
}
