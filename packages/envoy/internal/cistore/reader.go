package cistore

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
)

type Reader struct {
	bucket  bus.KeyValue
	settler bool
	clock   clock.Clock
	maxAge  atomic.Int64
}

type readerOpts struct {
	settler bool
	clock   clock.Clock
}

type ReaderOption func(*readerOpts)

func WithSettlerLookup() ReaderOption {
	return func(o *readerOpts) {
		o.settler = true
	}
}

// WithReaderClock sets the clock a settler lookup's key scan, bounded by RecordWait, is timed on,
// clock.Real() by default and when c is nil.
func WithReaderClock(c clock.Clock) ReaderOption {
	return func(o *readerOpts) {
		if c != nil {
			o.clock = c
		}
	}
}

func OpenReader(conn *nats.Conn, js nats.JetStreamContext, opts ...ReaderOption) (*Reader, error) {
	o := readerOpts{clock: clock.Real()}
	for _, f := range opts {
		f(&o)
	}
	bucket, err := bus.OpenKeyValue(context.Background(), conn, js, bus.CIStateBucket)
	if err != nil {
		return nil, err
	}
	return &Reader{bucket: bucket, settler: o.settler, clock: o.clock}, nil
}

type ClientReader struct {
	client *bus.Client
	opts   []ReaderOption
	mu     sync.Mutex
	conn   *nats.Conn
	reader *Reader
}

func NewClientReader(client *bus.Client, opts ...ReaderOption) *ClientReader {
	return &ClientReader{client: client, opts: opts}
}

func (r *ClientReader) Head(ctx context.Context, owner, repo, number, sha string) (State, bool, error) {
	reader, err := r.bind()
	if err != nil {
		return State{}, false, err
	}
	return reader.Head(ctx, owner, repo, number, sha)
}

func (r *ClientReader) BoundedHeadReads() boundedHeadRead {
	return r.Head
}

type boundedHeadRead func(context.Context, string, string, string, string) (State, bool, error)

func (read boundedHeadRead) Head(ctx context.Context, owner, repo, number, sha string) (State, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, bus.RequestTimeout)
	defer cancel()
	state, present, err := read(ctx, owner, repo, number, sha)
	if errors.Is(err, nats.ErrTimeout) {
		err = headReadTimeout{err}
	}
	return state, present, err
}

type headReadTimeout struct{ error }

func (e headReadTimeout) Timeout() bool { return true }
func (e headReadTimeout) Unwrap() error { return e.error }

func (r *ClientReader) bind() (*Reader, error) {
	if !r.client.Connected() {
		return nil, errors.New("NATS is not connected, so the CI record reader cannot be bound yet")
	}
	conn, js := r.client.Connection(), r.client.JS()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.reader == nil || r.conn != conn {
		reader, err := OpenReader(conn, js, r.opts...)
		if err != nil {
			return nil, err
		}
		r.conn, r.reader = conn, reader
	}
	return r.reader, nil
}

func (r *Reader) Head(ctx context.Context, owner, repo, number, sha string) (State, bool, error) {
	if r.settler {
		return r.settlerHead(ctx, owner, repo, number, sha)
	}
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

func (r *Reader) settlerHead(ctx context.Context, owner, repo, number, sha string) (State, bool, error) {
	pattern := "*.*.pr" + cievidence.Segment(number) + "." + cievidence.Segment(sha)
	if err := r.bucket.RefusesWatch(pattern); err != nil {
		return State{}, false, err
	}
	scanning, cancel := clock.WithShownTimeout(r.clock, ctx, RecordWait)
	scanned, err := r.bucket.StoredKeys(scanning, pattern, 0)
	cancel()
	if err != nil {
		return State{}, false, err
	}
	key := Key(owner, repo, number, sha)
	var entries []nats.KeyValueEntry
	for _, found := range scanned {
		if !strings.EqualFold(key, found) {
			continue
		}
		entry, err := r.bucket.GetFromLeader(ctx, found)
		if errors.Is(err, nats.ErrKeyNotFound) {
			continue
		}
		if err != nil {
			return State{}, false, err
		}
		entries = append(entries, entry)
	}
	if len(entries) == 0 {
		return State{}, false, nil
	}
	slices.SortFunc(entries, func(a, b nats.KeyValueEntry) int { return cmp.Compare(a.Revision(), b.Revision()) })
	maxAge, err := r.bucketMaxAge()
	if err != nil {
		return State{}, false, err
	}
	states := make([]State, 0, len(entries))
	var earliest, latest time.Time
	overflowed := false
	for _, entry := range entries {
		var state State
		if err := json.Unmarshal(entry.Value(), &state); err != nil {
			return State{}, false, fmt.Errorf("decode the CI record of %s/%s#%s at %s under %s: %w", owner, repo, number, sha, entry.Key(), err)
		}
		named := strings.EqualFold(state.Owner, owner) && strings.EqualFold(state.Repo, repo)
		if !named || state.Number != number || state.SHA != sha || entry.Key() != Key(state.Owner, state.Repo, state.Number, state.SHA) {
			return State{}, false, fmt.Errorf("the CI record of %s/%s#%s at %s under %s names another head (%s/%s#%s at %s)",
				owner, repo, number, sha, entry.Key(), state.Owner, state.Repo, state.Number, state.SHA)
		}
		overflowed = overflowed || state.Overflowed
		if created := entry.Created(); earliest.IsZero() || created.Before(earliest) {
			earliest = created
		}
		if created := entry.Created(); created.After(latest) {
			latest = created
		}
		states = append(states, state)
	}
	var expiresAt, lastExpiresAt time.Time
	if maxAge > 0 {
		expiresAt, lastExpiresAt = earliest.Add(maxAge), latest.Add(maxAge)
	}
	if overflowed {
		return State{}, false, &OverflowError{Owner: owner, Repo: repo, Number: number, SHA: sha,
			ExpiresAt: expiresAt, LastExpiresAt: lastExpiresAt, MultiKey: len(states) > 1}
	}
	merged := MergeStates(states...)
	merged.ExpiresAt, merged.LastExpiresAt, merged.MultiKey = expiresAt, lastExpiresAt, len(states) > 1
	merged.HeadRecords = states
	return merged, true, nil
}

func (r *Reader) bucketMaxAge() (time.Duration, error) {
	if age := r.maxAge.Load(); age != 0 {
		return max(time.Duration(age), 0), nil
	}
	status, err := r.bucket.Status()
	if err != nil {
		return 0, fmt.Errorf("read the CI bucket's MaxAge: %w", err)
	}
	age := time.Duration(maxAgeNone)
	if ttl := status.TTL(); ttl > 0 {
		age = ttl
	}
	r.maxAge.Store(int64(age))
	return max(age, 0), nil
}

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
