package bus

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
)

type orderedRefusal struct {
	subject string
	err     error
	at      time.Time
}

type refusalOrder struct {
	mu      sync.Mutex
	read    []orderedRefusal
	waiting map[*refusalHearer]struct{}
}

type refusalHearer struct {
	publish undecidedPublish
	refused func(error)
}

type undecidedPublish struct {
	error
	subject       string
	before, after connState
}

func (p undecidedPublish) Unwrap() error { return p.error }

func recordRefusals(opts *nats.Options) error {
	report := opts.AsyncErrorCB
	opts.AsyncErrorCB = func(nc *nats.Conn, sub *nats.Subscription, err error) {
		if life := followed(nc); life != nil && errors.Is(err, nats.ErrPermissionViolation) {
			life.refusals.record(err)
		}
		if report != nil {
			report(nc, sub, err)
		}
	}
	return nil
}

func (o *refusalOrder) record(err error) {
	subject, _ := RefusedPublishSubject(err)
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.read) >= publishDenialDepth {
		o.read = slices.Delete(o.read, 0, len(o.read)-publishDenialDepth+1)
	}
	o.read = append(o.read, orderedRefusal{subject: subject, err: err, at: time.Now()})
	for wait := range o.waiting {
		if refusal := o.refusalOf(wait.publish); refusal != nil {
			delete(o.waiting, wait)
			wait.refused(refusal)
		}
	}
}

func (o *refusalOrder) refusalOf(publish undecidedPublish) error {
	last := len(o.read) - 1
	if errors.Is(publish.after.lastError, nats.ErrPermissionViolation) {
		for last >= 0 && !SameError(o.read[last].err, publish.after.lastError) {
			last--
		}
	}
	for ; last >= 0; last-- {
		refusal := o.read[last]
		if refusal.at.Before(publish.before.at) || SameError(refusal.err, publish.before.lastError) {
			return nil
		}
		if refusal.subject == publish.subject {
			return refusal.err
		}
	}
	return nil
}

func (o *refusalOrder) tell(publish undecidedPublish, refused func(error)) (forget func()) {
	wait := &refusalHearer{publish: publish, refused: refused}
	o.mu.Lock()
	defer o.mu.Unlock()
	if refusal := o.refusalOf(publish); refusal != nil {
		refused(refusal)
		return func() {}
	}
	if o.waiting == nil {
		o.waiting = make(map[*refusalHearer]struct{})
	}
	o.waiting[wait] = struct{}{}
	return func() {
		o.mu.Lock()
		defer o.mu.Unlock()
		delete(o.waiting, wait)
	}
}

func endedByRefusal(ctx context.Context, conn *nats.Conn, published error) (context.Context, func()) {
	var publish undecidedPublish
	life := followed(conn)
	if life == nil || !errors.As(published, &publish) {
		return ctx, func() {}
	}
	bounded, end := context.WithCancelCause(ctx)
	forget := life.refusals.tell(publish, func(refusal error) { end(deniedPublishError(publish.subject, refusal)) })
	return bounded, func() {
		forget()
		end(nil)
	}
}

func refusalThatEnded(ctx context.Context) error {
	if cause := context.Cause(ctx); errors.Is(cause, ErrPublishDenied) {
		return cause
	}
	return nil
}
