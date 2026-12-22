package cistore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
)

// Reader reads the listener's CI record bucket (bus.CIStateBucket), one head at a time, at the one
// key the head's identity builds: it holds no watcher and writes nothing. Dispatch's merge window
// reads failed checks and runs through it (delivery.CIRecords), and Dispatch's CI verification read
// reads a head's verification stamp through it (cmd/dispatch's ciRecordStamps).
type Reader struct {
	bucket bus.KeyValue
}

// OpenReader binds the CI record bucket on conn and js. A read logs nothing of its own, and
// answers its failures instead.
func OpenReader(conn *nats.Conn, js nats.JetStreamContext) (*Reader, error) {
	bucket, err := bus.OpenKeyValue(context.Background(), conn, js, bus.CIStateBucket)
	if err != nil {
		return nil, err
	}
	return &Reader{bucket: bucket}, nil
}

// ClientReader is a read of the CI record bucket through a bus client, bound as Dispatch's CI
// reconcile binds its writer: through the client's own connection and JetStream context, so a read
// after a reconnect binds the connection the client now holds. It binds once per connection rather
// than once per read (OpenReader). A client that is not connected answers an error, which
// Dispatch's merge window reads as the head's checks unread and its CI verification read as a
// failed read, and stops no boot.
type ClientReader struct {
	client *bus.Client
	mu     sync.Mutex
	conn   *nats.Conn
	reader *Reader
}

func NewClientReader(client *bus.Client) *ClientReader {
	return &ClientReader{client: client}
}

func (r *ClientReader) Head(ctx context.Context, owner, repo, number, sha string) (State, bool, error) {
	reader, err := r.bind()
	if err != nil {
		return State{}, false, err
	}
	return reader.Head(ctx, owner, repo, number, sha)
}

func (r *ClientReader) bind() (*Reader, error) {
	if !r.client.Connected() {
		return nil, errors.New("NATS is not connected, so the CI record reader cannot be bound yet")
	}
	conn, js := r.client.Connection(), r.client.JS()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.reader == nil || r.conn != conn {
		reader, err := OpenReader(conn, js)
		if err != nil {
			return nil, err
		}
		r.conn, r.reader = conn, reader
	}
	return r.reader, nil
}

// Head answers the record of one pull request head, and false where the bucket holds none. It reads
// the one key the head's identity builds (Key(owner, repo, number, sha)), whose record must name
// that identity exactly. An error is a read that failed, never an absent record: a record that
// names another head, or one that overflowed, is an error too, since neither says what failed at
// this head. It reads from the stream's leader, so a record a replica has not caught up with is not
// answered as absent.
func (r *Reader) Head(ctx context.Context, owner, repo, number, sha string) (State, bool, error) {
	entry, err := r.bucket.GetFromLeader(ctx, Key(owner, repo, number, sha))
	if errors.Is(err, nats.ErrKeyNotFound) {
		return State{}, false, nil
	}
	if err != nil {
		return State{}, false, err
	}
	var state State
	if err := json.Unmarshal(entry.Value(), &state); err != nil {
		return State{}, false, fmt.Errorf("decode the CI record of %s/%s#%s at %s: %w", owner, repo, number, sha, err)
	}
	if state.Owner != owner || state.Repo != repo || state.Number != number || state.SHA != sha || state.Overflowed {
		return State{}, false, fmt.Errorf("the CI record of %s/%s#%s at %s names another head or overflowed", owner, repo, number, sha)
	}
	return state, true, nil
}

// headKeys answers the bucket's keys of pull request number at sha that are key, a key Key builds,
// compared without case: the listener keys a record by the repository as a webhook or a read
// spells it, so one head can hold a key under each spelling of the name that differs in case
// alone. It scans the keys of every repository's pull request number at sha in one watch of the
// keys alone (`*.*.pr<number>.<sha>`, which no request key matches), within ctx and RecordWait on
// c, the caller's store clock (Store.clock); a watch that ends before it has delivered every key
// is an error, and a key the bucket has deleted is none. Each entry answered carries its key's
// time, its last put's.
func headKeys(ctx context.Context, c clock.Clock, kv bus.KeyValue, number, sha, key string) ([]jetstream.KeyValueEntry, error) {
	ctx, cancel := c.WithTimeout(ctx, RecordWait)
	defer cancel()
	watcher, err := kv.WatchKeys(ctx, "*.*.pr"+cievidence.Segment(number)+"."+cievidence.Segment(sha), jetstream.MetaOnly(), jetstream.IgnoreDeletes())
	if err != nil {
		return nil, err
	}
	var matched []jetstream.KeyValueEntry
	for entry := range watcher.Updates() {
		if entry == nil {
			_ = watcher.Stop()
			go bus.DrainWatcher(watcher)
			return matched, nil
		}
		if strings.EqualFold(key, entry.Key()) {
			matched = append(matched, entry)
		}
	}
	return nil, fmt.Errorf("cistore: the watch of the keys of #%s at %s ended before it delivered them all: %w", number, sha, ctx.Err())
}
