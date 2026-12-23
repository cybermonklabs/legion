package bus

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A fake clock's deadline context reports no Deadline of its own, so the test reads the create
// context's end rather than ctx.Deadline.
func TestAWatchMadeUnderItsCallersDeadlineIsCreatedUnderThatDeadline(t *testing.T) {
	t.Parallel()
	const callerWait = time.Minute
	for _, row := range []struct {
		name    string
		options []ConnectOption
	}{
		{name: "with no request wait"},
		{name: "with a request wait longer than the caller's deadline", options: []ConnectOption{WithRequestWait(2 * callerWait)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			start := time.Now()
			fake := movedAtTheGiveUp(t, clocktest.New(start))
			client, err := Connect([]string{testnats.URL(t)}, append([]ConnectOption{WithName(t.Name()), WithClock(fake)}, row.options...)...)
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			t.Cleanup(func() { closeClient(t, client) })
			watch := &contextKeepingWatch{created: make(chan context.Context, 1), rowEnded: t.Context().Done()}
			kv := NewKeyValue(namedBucket{name: "watched"}, watch, answeredStateStreams{conn: client.Connection()})
			end := start.Add(callerWait)
			caller, cancel := fake.WithDeadline(context.Background(), end)
			t.Cleanup(cancel)
			watched := runCall(func() (*KeyWatcher, error) { return kv.WatchKeys(caller, jetstream.AllKeys) })
			created := testwait.Receive(t, "the watch's create", watch.created)
			fake.Set(end.Add(-time.Nanosecond))
			if err := created.Err(); err != nil {
				t.Fatalf("the create's context ended before the client's clock reached its caller's deadline: %v", err)
			}
			requireNothingYet(t, watched.done, "the watch's answer")
			fake.Set(end)
			testwait.Receive(t, "the create's context to end once the client's clock reached its caller's deadline", created.Done())
			watcher, err := watched.await(t, "the watch whose create its caller's deadline ended")
			if watcher != nil || !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("the watch whose create its caller's deadline ended answered %v, %v; want no watcher and context.DeadlineExceeded", watcher, err)
			}
		})
	}
}

type contextKeepingWatch struct {
	jetstream.KeyValue
	created  chan context.Context
	rowEnded <-chan struct{}
}

func (w *contextKeepingWatch) Watch(ctx context.Context, _ string, _ ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	w.created <- ctx
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-w.rowEnded:
		return nil, errors.New("the row ended")
	}
}
