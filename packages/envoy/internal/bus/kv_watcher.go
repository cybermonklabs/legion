package bus

import (
	"context"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// KeyWatcher is a watch of a bucket's keys (KeyValue.WatchKeys, WatchFilteredKeys): the jetstream
// package's watcher, whose updates it hands on as they are, and whose Stop waits through the watch
// of the connection the watch is on (Stop). It is a jetstream.KeyWatcher itself, so a caller that
// reads its updates until they close hands it to DrainWatcher as it is.
type KeyWatcher struct {
	jetstream.KeyWatcher
	// owner is the client that owns conn, found when the handle the watch was made on was built
	// (KeyValue.owner), and nil on a connection no client owns, whose watcher stops as nats.go's
	// does.
	owner *Client
	// conn is the connection the watch is on, the handle's (KeyValue.Conn).
	conn *nats.Conn
}

// Stop stops the watcher as nats.go's Stop does: it unsubscribes the watch, whose updates close
// once they have delivered what they hold, and deletes the ordered consumer nats.go created for
// it, a CONSUMER.DELETE that waits out the 5 s of the legacy JetStream context nats.go sends it
// through (nats.go@v1.55.0 js.go:318, jsm.go:1833-1838). The stop is waited for beside the watch
// of the watcher's connection (watchedOn), so a delete whose reply the connection's loss cut off
// answers at the loss, as every request a client's handle makes does: ErrRequestLostWithConnection
// on a running client, its close included, and nats.ErrConnectionClosed on a stopped one. A delete
// nats.go refuses while it reconnects answers ErrReconnecting, which still unwraps to nats.go's
// refusal. The stop always starts, and one cut off goes on to its own end on a goroutine of its
// own: the server deletes a consumer whose interest is gone on its own, and nats.go's own stop
// still unsubscribes the watch, so a caller that reads the updates until they close
// (DrainWatcher) sees them close.
func (w *KeyWatcher) Stop() error {
	_, err := watchedOn(context.Background(), w.owner, w.conn, func() (struct{}, error) {
		return struct{}{}, w.KeyWatcher.Stop()
	})
	if report := watcherStopHook.Load(); report != nil {
		(*report)(err)
	}
	return err
}
