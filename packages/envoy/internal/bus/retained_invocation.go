package bus

import (
	"context"
	"errors"
	"log/slog"
	"runtime"
	"sync"

	"github.com/nats-io/nats.go"
)

// ErrInvocationStopped means the owner refused a call before its invocation started.
var ErrInvocationStopped = errors.New("bus: invocation owner stopped")

type retainedInvocationKey struct{}

type retainedConnectionKey struct{}

func transportContext(ctx context.Context, conn *nats.Conn) context.Context {
	if conn == nil {
		return ctx
	}
	return context.WithValue(ctx, retainedConnectionKey{}, conn)
}

type retainedInvocation struct {
	children sync.WaitGroup
}

type retainedRequest struct {
	invocation *retainedInvocation
	tail       *transportReservation
	connection *nats.Conn
	refused    bool
}

func retainedBackground(ctx context.Context) context.Context {
	background := context.Background()
	if ctx == nil {
		return background
	}
	if invocation, _ := ctx.Value(retainedInvocationKey{}).(*retainedInvocation); invocation != nil {
		background = context.WithValue(background, retainedInvocationKey{}, invocation)
	}
	if conn, _ := ctx.Value(retainedConnectionKey{}).(*nats.Conn); conn != nil {
		background = transportContext(background, conn)
	}
	if held, _ := ctx.Value(transportReservationKey{}).(*transportReservation); held != nil {
		background = held.within(background)
	}
	return background
}

func retainRequest(ctx context.Context, connection *nats.Conn) retainedRequest {
	if connection == nil && ctx != nil {
		connection, _ = ctx.Value(retainedConnectionKey{}).(*nats.Conn)
	}
	var tail *transportReservation
	if tails := tailsOf(connection); tails != nil {
		tail = tails.admit(ctx)
		if tail == nil {
			return retainedRequest{connection: connection, refused: true}
		}
	}
	var invocation *retainedInvocation
	if ctx != nil {
		invocation, _ = ctx.Value(retainedInvocationKey{}).(*retainedInvocation)
	}
	if invocation != nil {
		invocation.children.Add(1)
	}
	return retainedRequest{invocation: invocation, tail: tail, connection: connection}
}

func (request retainedRequest) context(ctx context.Context) context.Context {
	return request.tail.within(transportContext(ctx, request.connection))
}

func (request retainedRequest) returned() {
	runtime.KeepAlive(request.connection)
	if request.tail != nil {
		request.tail.release()
	}
	if request.invocation != nil {
		request.invocation.children.Done()
	}
}

// RetainRequests calls call synchronously with ctx's cancellation and values, then waits
// until each bus request helper started on that context, and each helper those helpers
// start, has returned. It starts no goroutine and adds no timeout or cancellation.
// A goroutine that call starts and does not join must start no bus request on that context.
// The caller's owner must retain the whole RetainRequests call.
func RetainRequests(ctx context.Context, call func(context.Context)) {
	invocation := &retainedInvocation{}
	call(context.WithValue(ctx, retainedInvocationKey{}, invocation))
	invocation.children.Wait()
}

// BoundedRetained preserves Bounded's cutoff and answer arbitration while owner retains
// the invocation and its scoped request children through their actual return.
// execution supplies the call's cancellation and values independently of the cutoff.
// Stop owner only after every producer of these invocations has returned.
func BoundedRetained[T any](cutoff, execution context.Context, owner interface {
	Go(func(), ...func()) bool
}, call func(context.Context) (T, error)) (value T, answered bool, err error) {
	if cutoff.Done() == nil {
		value, err = call(execution)
		return value, true, err
	}
	if cutoff.Err() != nil {
		return value, false, cutoff.Err()
	}
	invocation := &retainedInvocation{}
	execution = context.WithValue(execution, retainedInvocationKey{}, invocation)
	run := &boundedRun[T]{answers: make(chan boundedAnswer[T], 1)}
	if !owner.Go(func() {
		run.invoke(func() (T, error) { return call(execution) })
		invocation.children.Wait()
	}) {
		return value, false, ErrInvocationStopped
	}
	return run.wait(cutoff, func() *slog.Logger { return loggerOwning(nil) })
}
