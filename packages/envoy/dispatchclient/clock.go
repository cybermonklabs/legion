package dispatchclient

import (
	"context"
	"strings"
	"time"
)

type wallClock struct{}

func (wallClock) Now() time.Time                         { return time.Now() }
func (wallClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

func (o Options) defaults() Options {
	o.BaseURL = strings.TrimRight(o.BaseURL, "/")
	if o.Clock == nil {
		o.Clock = wallClock{}
	}
	if o.Deadline <= 0 {
		o.Deadline = time.Minute
	}
	return o
}

func (o Options) callContext(parent context.Context) (context.Context, context.CancelFunc) {
	deadline := o.Clock.Now().Add(o.Deadline)
	if current, ok := parent.Deadline(); ok && !deadline.Before(current) {
		return parent, func() {}
	}
	if _, ok := o.Clock.(wallClock); ok {
		return context.WithDeadline(parent, deadline)
	}
	ctx, cancel := context.WithCancelCause(parent)
	timer := o.Clock.After(o.Deadline)
	go func() {
		select {
		case <-timer:
			cancel(context.DeadlineExceeded)
		case <-ctx.Done():
		}
	}()
	return callDeadline{Context: ctx, at: deadline}, func() { cancel(context.Canceled) }
}

type callDeadline struct {
	context.Context
	at time.Time
}

func (c callDeadline) Deadline() (time.Time, bool) { return c.at, true }

func (c callDeadline) Err() error {
	if context.Cause(c.Context) == context.DeadlineExceeded {
		return context.DeadlineExceeded
	}
	return c.Context.Err()
}
