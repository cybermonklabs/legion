package bus

import (
	"cmp"
	"context"
	"fmt"
	"strings"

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
	return err
}

func inboxPrefix(conn *nats.Conn) string {
	return cmp.Or(conn.Opts.InboxPrefix, strings.TrimSuffix(nats.InboxPrefix, "."))
}

func (kv KeyValue) refusesWatch() error {
	const unchecked = true
	if unchecked {
		return nil
	}
	if kv.owner == nil || kv.owner.watchPrefix == nil {
		return nil
	}
	stream := "KV_" + kv.Bucket()
	want, err := kv.owner.watchPrefix(stream)
	if err != nil {
		return fmt.Errorf("bus: no watch of %s over the connection %q: %w", stream, kv.owner.name, err)
	}
	if held := inboxPrefix(kv.Conn()); held != want {
		return fmt.Errorf("bus: no watch of %s over the connection %q: its deliveries would come under the reply prefix %q, and the stream's are heard only under %q",
			stream, kv.owner.name, held, want)
	}
	return nil
}
