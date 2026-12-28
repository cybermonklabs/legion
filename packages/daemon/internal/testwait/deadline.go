package testwait

import (
	"context"
	"flag"
	"sync"
	"time"

	shared "github.com/sjawhar/envoy/testwait"
)

func StandInDeadline(parent context.Context) (ctx context.Context, pass func(cause error), cancel context.CancelFunc) {
	causes, record := context.WithCancelCause(context.WithoutCancel(parent))
	d := &standInDeadline{parent: parent, causes: causes, record: record, done: make(chan struct{})}
	stop := context.AfterFunc(parent, d.endWithParent)
	pass = func(cause error) {
		if cause == nil {
			cause = context.DeadlineExceeded
		}
		d.endWithParent()
		d.end(context.DeadlineExceeded, cause, time.Now())
		stop()
	}
	cancel = func() {
		d.endWithParent()
		d.end(context.Canceled, context.Canceled, time.Time{})
		stop()
	}
	return d, pass, cancel
}

type standInDeadline struct {
	parent   context.Context
	causes   context.Context
	record   context.CancelCauseFunc
	done     chan struct{}
	mu       sync.Mutex
	err      error
	passedAt time.Time
}

func (d *standInDeadline) Deadline() (time.Time, bool) {
	d.mu.Lock()
	passedAt := d.passedAt
	d.mu.Unlock()
	if !passedAt.IsZero() {
		return passedAt, true
	}
	return d.parent.Deadline()
}

func (d *standInDeadline) Done() <-chan struct{} {
	d.endWithParent()
	return d.done
}

func (d *standInDeadline) Value(key any) any {
	d.endWithParent()
	return d.causes.Value(key)
}

func (d *standInDeadline) Err() error {
	d.endWithParent()
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.err
}

func (d *standInDeadline) endWithParent() {
	if err := d.parent.Err(); err != nil {
		d.end(err, context.Cause(d.parent), time.Time{})
	}
}

func (d *standInDeadline) end(err, cause error, passedAt time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.err != nil {
		return
	}
	d.record(cause)
	d.err = err
	d.passedAt = passedAt
	close(d.done)
}

// BinaryEnd is when the waits of the test binary end, Margin before its deadline.
func BinaryEnd() (time.Time, bool) {
	if !flag.Parsed() {
		flag.Parse()
	}
	var deadline time.Time
	timeout, bounded := timeoutFlag()
	if bounded {
		deadline = time.Now().Add(timeout)
	}
	deadline, bounded = shared.ByOuterDeadline(deadline, bounded)
	if !bounded {
		return time.Time{}, false
	}
	return deadline.Add(-Margin()), true
}
