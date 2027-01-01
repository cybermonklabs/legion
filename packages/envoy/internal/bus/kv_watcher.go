package bus

import (
	"context"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

type KeyWatcher struct {
	jetstream.KeyWatcher
	owner *Client
	conn  *nats.Conn
}

func (w *KeyWatcher) Stop() error {
	return w.StopWithin(context.Background())
}

// StopWithin stops the watcher as Stop does. When a client owns the watcher's bucket handle, the
// transport owner of the watcher's connection holds the stop's lower call: under the context
// GoOnConnection gives its call, that lower call is the call's descendant, so the owner admits it
// after the connection's capture (Client.CaptureClose); under any other context the owner refuses
// it after the capture, and the stop answers nats.ErrConnectionClosed.
func (w *KeyWatcher) StopWithin(ctx context.Context) error {
	_, err := watchedOn(ctx, w.owner, w.conn, func() (struct{}, error) {
		return struct{}{}, w.KeyWatcher.Stop()
	})
	return err
}

// Conn is the connection the watcher's consumer delivers on, whose transport owner a stop or a
// drain of the watcher is retained on (GoOnConnection).
func (w *KeyWatcher) Conn() *nats.Conn {
	return w.conn
}

// GoOnConnection runs call on a goroutine that conn's transport owner holds until call returns
// (Client.CaptureClose). After conn's capture the owner admits call only as a descendant: when ctx
// is a context GoOnConnection gave an earlier call on conn that has not returned. call is given such
// a context, so the lower calls it starts with it, and the calls it hands it to, are its
// descendants. call must use conn's transport alone: it reads no database and starts no producer,
// so a late answer of its NATS call ends in it. A refused call runs nothing and answers false.
func GoOnConnection(ctx context.Context, conn *nats.Conn, call func(context.Context)) bool {
	return goRetainedOn(ctx, conn, call)
}

func goRetainedOn(ctx context.Context, conn *nats.Conn, work func(context.Context)) bool {
	running := retainRequest(ctx, conn)
	if running.refused {
		return false
	}
	go func() {
		defer running.returned()
		work(running.context(context.Background()))
	}()
	return true
}
