package recoverykit

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/sightkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// detachedFrom is ctx for work a request hands to the server's background work (detached.Go),
// which runs on past the request: the request's values without its cancellation
// (context.WithoutCancel), and without its access-log line (accesslog.Detached), so the work's
// statements and waits for a connection add nothing to the request's db_ms, db_calls and
// db_wait_ms, whether they run before its line is written or after. None of that work notes a
// caller or a search on the line (accesslog.Note, accesslog.NoteSearch), so the mask takes
// nothing else from it. It is without the request's auth timer too (withoutAuthTime), so its access
// reads add nothing to that request's time, and without the write check (store.WithoutBeforeWrite), so
// the work goes on after the request's credential has ended.
func DetachedFrom(ctx context.Context) context.Context {
	return store.WithoutAttempt(sightkit.WithoutAuthTime(accesslog.Detached(context.WithoutCancel(ctx))))
}

// GoReserved starts work on worker's place, and ends the attempts of ctx's request: work goes on after them,
// so a further run would start it again.
func GoReserved(ctx context.Context, worker *duty.Reservation, work func()) {
	store.AttemptFrom(ctx).RecordDurable("work that outlives the request started")
	worker.Go(work)
}

func OnContextEnd(ctx context.Context, callback func()) func() {
	var running duty.Work
	running.Begin(1)
	stop := context.AfterFunc(ctx, func() {
		defer running.Done()
		callback()
	})
	return func() {
		running.Stop()
		if stop() {
			running.Done()
		}
		running.Wait()
	}
}

var ErrShuttingDown = wirekit.Errorf(apicode.ShuttingDown, "the server is shutting down")

const (
	TakenWhenClosed sightkit.ClosedWrite = false
)
