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
	_, err := watchedOn(context.Background(), w.owner, w.conn, func() (struct{}, error) {
		return struct{}{}, w.KeyWatcher.Stop()
	})
	if report := watcherStopHook.Load(); report != nil {
		(*report)(err)
	}
	return err
}
