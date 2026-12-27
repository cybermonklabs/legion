package bus

import (
	"context"
	"errors"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// SessionConsumerReads is what one call learned of a session's consumer, and it holds that also
// where the call failed. Found is the creation time of each consumer that the call read as the
// session's, in the order of the reads. Made is the creation time of the consumer that a create of
// the call was answered with. Began is the replacement that a restart began, with the facts of the
// consumer it replaces, and Sent says that its create may have reached the server unanswered; Began
// then names the stream and the last sequence read before that create.
type SessionConsumerReads struct {
	Found []time.Time
	Made  time.Time
	Began *SessionConsumerStart
	Sent  bool

	restart bool
}

type sessionConsumerReadsKey struct{}

// WithConsumerReads is ctx collecting what the one call made with it reads (SessionConsumerReads).
func WithConsumerReads(ctx context.Context) (context.Context, *SessionConsumerReads) {
	reads := &SessionConsumerReads{}
	return context.WithValue(ctx, sessionConsumerReadsKey{}, reads), reads
}

func consumerReads(ctx context.Context) *SessionConsumerReads {
	if reads, ok := ctx.Value(sessionConsumerReadsKey{}).(*SessionConsumerReads); ok {
		return reads
	}
	return &SessionConsumerReads{}
}

func (r *SessionConsumerReads) found(info *jetstream.ConsumerInfo) {
	if info != nil {
		r.Found = append(r.Found, info.Created)
	}
}

func (r *SessionConsumerReads) replaces(prior *jetstream.ConsumerInfo) {
	began := SessionConsumerStart{Created: true}.replacing(prior)
	r.Began, r.Sent = &began, false
}

func (r *SessionConsumerReads) creates(planned SessionConsumerStart) {
	if !r.restart {
		return
	}
	if began := r.Began; began != nil {
		planned.Redeliver, planned.PriorDelivered, planned.PriorCreated, planned.PriorSent = began.Redeliver, began.PriorDelivered, began.PriorCreated, began.PriorSent
	}
	r.Began, r.Sent = &planned, true
}

func (r *SessionConsumerReads) created(info *jetstream.ConsumerInfo, err error) {
	var refused *jetstream.APIError
	switch {
	case err == nil:
		r.Made = info.Created
	case errors.As(err, &refused) && !errors.Is(err, ErrConsumerWriteUnconfirmed):
		r.Sent = false
	}
}
