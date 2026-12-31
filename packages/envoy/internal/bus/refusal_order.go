package bus

import (
	"context"
	"errors"
	"slices"
	"time"
)

type orderedRefusal struct {
	err error
	at  time.Time
}

type undecidedPublish struct {
	error
	subject string
	last    error
	place   *errorWatch
}

func (p undecidedPublish) Unwrap() error { return p.error }

type refusalHearer struct {
	subject string
	last    error
	refused func(error)
}

func keepRefusal(kept []orderedRefusal, err error, at time.Time) []orderedRefusal {
	if len(kept) >= publishDenialDepth {
		kept = slices.Delete(kept, 0, len(kept)-publishDenialDepth+1)
	}
	return append(kept, orderedRefusal{err: err, at: at})
}

func refusalOf(kept []orderedRefusal, from time.Time, subject string, last error) error {
	end := slices.IndexFunc(kept, func(refusal orderedRefusal) bool { return SameError(refusal.err, last) })
	for _, refusal := range slices.Backward(kept[:end+1]) {
		if refusal.at.Before(from) {
			return nil
		}
		if publishDenial(refusal.err, subject) != nil {
			return refusal.err
		}
	}
	return nil
}

func (w *errorWatch) decideLocked() {
	if w.hearer == nil || !w.knownLocked() {
		return
	}
	if refusal := refusalOf(w.errors.handled[w.conn].refusals, w.from, w.hearer.subject, w.hearer.last); refusal != nil {
		w.hearer.refused(refusal)
		w.hearer = nil
	}
}

func (w *errorWatch) tell(hearer refusalHearer) {
	w.errors.mu.Lock()
	defer w.errors.mu.Unlock()
	w.hearer = &hearer
	w.decideLocked()
}

func releasePlace(published error) {
	if undecided := (undecidedPublish{}); errors.As(published, &undecided) {
		undecided.place.stop()
	}
}

func endedByRefusal(ctx context.Context, published error) (context.Context, func()) {
	var publish undecidedPublish
	if !errors.As(published, &publish) || publish.place == nil {
		return ctx, func() {}
	}
	bounded, end := context.WithCancelCause(ctx)
	publish.place.tell(refusalHearer{subject: publish.subject, last: publish.last, refused: func(refusal error) {
		end(deniedPublishError(publish.subject, refusal))
	}})
	return bounded, func() {
		publish.place.stop()
		end(nil)
	}
}

func refusalThatEnded(ctx context.Context) error {
	if cause := context.Cause(ctx); errors.Is(cause, ErrPublishDenied) {
		return cause
	}
	return nil
}
