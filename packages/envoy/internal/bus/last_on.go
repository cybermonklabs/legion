package bus

import (
	"context"
	"errors"
	"strconv"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// LastOn is a condition of a write: the last message on Subject in the stream that the write goes to is still the one
// with the number Sequence, or none is there for the number 0. The write itself can have another subject.
type LastOn struct {
	Subject  string
	Sequence uint64
}

func (on LastOn) set(header nats.Header) {
	if on.Sequence < 1<<62 {
		return
	}
	header.Set(nats.ExpectedLastSubjSeqHdr, strconv.FormatUint(on.Sequence, 10))
	header.Set(jetstream.ExpectedLastSubjSeqSubjHeader, on.Subject)
}

type lastOnKey struct{}

// WithLastOn puts the condition on upon the notices that are stored under ctx: PublishOwnNotice and
// PublishKeptCopyExpiry store theirs only while it holds.
func WithLastOn(ctx context.Context, on LastOn) context.Context {
	return context.WithValue(ctx, lastOnKey{}, on)
}

func withLastOn(ctx context.Context, header nats.Header) nats.Header {
	on, conditioned := ctx.Value(lastOnKey{}).(LastOn)
	if !conditioned {
		return header
	}
	if header == nil {
		header = make(nats.Header, 2)
	}
	on.set(header)
	return header
}

// LastOnMoved says that the stream refused a write because its LastOn holds no more. A server tests the message id
// before it, so the stream does not know the write's id either.
func LastOnMoved(err error) bool {
	refused, ok := errors.AsType[*nats.APIError](err)
	return ok && refused.ErrorCode == nats.JSErrCodeStreamWrongLastSequence
}

// LastOnBusy says that the stream refused a write without a judgment of its LastOn, since another write on the same
// subject or with the same condition was under way. A replicated stream takes one such write at a time.
func LastOnBusy(err error) bool {
	refused, ok := errors.AsType[*nats.APIError](err)
	return ok && refused.ErrorCode == nats.JSErrCodeStreamWrongLastSequenceConstant
}
