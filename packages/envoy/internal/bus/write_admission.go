package bus

import (
	"context"
	"errors"
	"sync/atomic"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// WriteDisposition is the publication evidence retained by BoundedWriteOn independently of its
// callback's final error. An admitted write can still reach the server after its caller ends.
type WriteDisposition uint32

const (
	WriteNotSent WriteDisposition = iota
	WriteExplicitlyRefused
	WriteAcknowledged
	WriteSentUnsettled
)

const writeAbandoned = uint32(1 << 31)

type writeAdmission struct{ state atomic.Uint32 }

type writeAdmissionKey struct{}

// BoundedWriteOn is BoundedOn for one guarded or unguarded UpdateWithin call made through the
// context it supplies. UpdateWithin admits each publication after its effective deadline check.
// Returning closes admission: a publication not yet admitted can never start afterward.
// A known nonwrite carries GuardedWriteNotAppliedError even when the callback's refusal reread
// has not returned. The callback must use the supplied context for its UpdateWithin call and
// must not make other writes.
func BoundedWriteOn[T any](ctx context.Context, kv KeyValue, write func(context.Context) (T, error)) (T, bool, WriteDisposition, error) {
	admission := &writeAdmission{}
	sends := context.WithValue(ctx, writeAdmissionKey{}, admission)
	value, answered, err := BoundedOn(ctx, kv, func() (T, error) {
		value, err := write(sends)
		admission.complete(err)
		return value, err
	})
	disposition := admission.abandon()
	if err != nil && (disposition == WriteNotSent || disposition == WriteExplicitlyRefused) {
		var notApplied *GuardedWriteNotAppliedError
		if !errors.As(err, &notApplied) {
			err = &GuardedWriteNotAppliedError{Cause: err}
		}
	}
	return value, answered, disposition, err
}

func (a *writeAdmission) admit() bool {
	for {
		state := a.state.Load()
		if state&writeAbandoned != 0 {
			return false
		}
		if a.state.CompareAndSwap(state, uint32(WriteSentUnsettled)) {
			return true
		}
	}
}

func (a *writeAdmission) complete(err error) {
	var disposition WriteDisposition
	var legacy *nats.APIError
	var modern *jetstream.APIError
	switch {
	case err == nil:
		disposition = WriteAcknowledged
	case IsCASConflict(err), errors.Is(err, jetstream.ErrKeyExists), errors.Is(err, jetstream.ErrKeyRevisionMismatch),
		errors.Is(err, ErrRefused), errors.Is(err, ErrPublishDenied), errors.As(err, &legacy), errors.As(err, &modern):
		disposition = WriteExplicitlyRefused
	default:
		return
	}
	for {
		state := a.state.Load()
		known := WriteDisposition(state &^ writeAbandoned)
		if known == WriteNotSent || known == WriteAcknowledged {
			return
		}
		if a.state.CompareAndSwap(state, state&writeAbandoned|uint32(disposition)) {
			return
		}
	}
}

func (a *writeAdmission) abandon() WriteDisposition {
	for {
		state := a.state.Load()
		if a.state.CompareAndSwap(state, state|writeAbandoned) {
			return WriteDisposition(state &^ writeAbandoned)
		}
	}
}

func admittedWrite[T any](ctx context.Context, send func() (T, error)) (T, error) {
	admission, _ := ctx.Value(writeAdmissionKey{}).(*writeAdmission)
	if admission == nil {
		return send()
	}
	if err := ctx.Err(); err != nil {
		var zero T
		return zero, err
	}
	if !admission.admit() {
		var zero T
		return zero, context.Canceled
	}
	value, err := send()
	admission.complete(err)
	return value, err
}
