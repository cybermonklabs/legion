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
