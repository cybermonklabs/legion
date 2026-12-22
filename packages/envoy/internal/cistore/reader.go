package cistore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
)

// Reader reads the listener's CI record bucket (bus.CIStateBucket), one head at a time: it
// holds no watcher and writes nothing. Dispatch's merge window reads failed checks through it
// (delivery.WindowReconcile), and Dispatch's check states settler and its intake, which keeps a
// merged head's runs, read each head's CI through one opened WithSettlerLookup.
type Reader struct {
	bucket bus.KeyValue
	// settler says Head reads every key of the head whose repository is the one asked, in any
	// case (WithSettlerLookup); false, it reads the one key the head's identity builds.
	settler bool
	// maxAge is the bucket's MaxAge, which the settler's Head reads from the bucket's status once
	// and keeps: 0 until that read has answered, and maxAgeNone where the bucket has none.
	maxAge atomic.Int64
}

// readerOpts is what the ReaderOptions an OpenReader is given set.
type readerOpts struct {
	settler bool
}

// ReaderOption configures OpenReader.
type ReaderOption func(*readerOpts)

// WithSettlerLookup makes Head read a head as Dispatch's check states settler needs it read
// (Reader.Head): every key of the head under the repository asked, in any case, folded into one
// State with the time its keys expire. The merge window's reader is opened without it, and keeps
// its read of the one key the head's identity builds.
func WithSettlerLookup() ReaderOption {
	return func(o *readerOpts) {
		o.settler = true
	}
}

// OpenReader binds the CI record bucket on conn and js. A read logs nothing of its own, and
// answers its failures instead.
func OpenReader(conn *nats.Conn, js nats.JetStreamContext, opts ...ReaderOption) (*Reader, error) {
	var o readerOpts
	for _, f := range opts {
		f(&o)
	}
	bucket, err := bus.OpenKeyValue(context.Background(), conn, js, bus.CIStateBucket)
	if err != nil {
		return nil, err
	}
	return &Reader{bucket: bucket, settler: o.settler}, nil
}

// ClientReader is a read of the CI record bucket through a bus client, bound as Dispatch's CI
// reconcile binds its writer: through the client's own connection and JetStream context, so a read
// after a reconnect binds the connection the client now holds. It binds once per connection rather
// than once per read, with its options (OpenReader). A client that is not connected answers an
// error, which Dispatch's merge window reads as the head's checks unread, its check states settler
// as a failed read and its intake as a merged head's runs not kept, and stops no boot.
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

// BoundedHeadReads gives each read the broker's request allowance so a silent
// broker cannot consume a retrying caller's whole deadline in one attempt.
// The view shares this reader's connection and cache.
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

// Head answers the record of one pull request head, and false where the bucket holds none. An
// error is a read that failed, never an absent record: a record that names another head, or one
// that overflowed, is an error too, since neither says what failed at this head. It reads from the
// stream's leader, so a record a replica has not caught up with is not answered as absent.
//
// A reader opened without WithSettlerLookup reads the one key the head's identity builds
// (Key(owner, repo, number, sha)), whose record must name that identity exactly.
//
// A reader opened WithSettlerLookup reads every key of the head instead (settlerHead): the
// listener keys a record by the repository as each webhook or read spells it, so one head can be
// held under several keys, and none of them is the one to prefer. It answers what all of them
// hold folded into one State (MergeStates), with the time the first and the last of them expire
// and whether there were several (State.ExpiresAt, LastExpiresAt, MultiKey). An overflowed record
// among them is an *OverflowError, which carries the same three.
func (r *Reader) Head(ctx context.Context, owner, repo, number, sha string) (State, bool, error) {
	if r.settler {
		return r.settlerHead(ctx, owner, repo, number, sha)
	}
	countRead(ctx, 0, 1)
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

// settlerHead is Head for a reader opened WithSettlerLookup. It scans the head's keys (headKeys)
// for those of the repository asked, compared without case, which has no shortcut through the one
// key the asked spelling builds, and reads each key it finds from the stream's leader. Each record
// read must name the head and the repository asked, in any case, and the key it was read under
// must be the one its own identity builds; any that does not is a failed read, as one that does
// not decode is. A key the bucket removed between the scan and its read is no key. Where any
// record overflowed, the answer is an *OverflowError. The keys' times are their puts' times (the
// newest message of each), from which the bucket's MaxAge, read once from its status and kept,
// expires each.
func (r *Reader) settlerHead(ctx context.Context, owner, repo, number, sha string) (State, bool, error) {
	// A Reader holds no store clock, so its scan's RecordWait runs on the process clock.
	scanned, err := headKeys(ctx, clock.Real(), r.bucket, number, sha, Key(owner, repo, number, sha))
	if err != nil || len(scanned) == 0 {
		return State{}, false, err
	}
	maxAge, err := r.bucketMaxAge()
	if err != nil {
		return State{}, false, err
	}
	var states []State
	var earliest, latest time.Time
	overflowed := false
	for _, found := range scanned {
		countRead(ctx, 0, 1)
		entry, err := r.bucket.GetFromLeader(ctx, found.Key())
		if errors.Is(err, nats.ErrKeyNotFound) {
			continue
		}
		if err != nil {
			return State{}, false, err
		}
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
	if len(states) == 0 {
		return State{}, false, nil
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
	return merged, true, nil
}

// ReadCount counts the requests a Reader sends on the bucket under a context that carries it
// (WithReadCount): one for each WatchKeys of a head's keys (headKeys) and one for each
// GetFromLeader of a key, whatever each answered. The merge gate writes the count of its read at a
// head in a log line, so the line shows what one read of the record cost.
type ReadCount struct {
	watches, gets atomic.Int64
}

// Watches is the count of watches of a head's keys.
func (c *ReadCount) Watches() int64 { return c.watches.Load() }

// Gets is the count of gets of a key.
func (c *ReadCount) Gets() int64 { return c.gets.Load() }

type readCountKey struct{}

// WithReadCount is ctx carrying a new ReadCount, which each read of a Reader under it adds to.
func WithReadCount(ctx context.Context) (context.Context, *ReadCount) {
	count := &ReadCount{}
	return context.WithValue(ctx, readCountKey{}, count), count
}

func countRead(ctx context.Context, watches, gets int64) {
	if count, ok := ctx.Value(readCountKey{}).(*ReadCount); ok {
		count.watches.Add(watches)
		count.gets.Add(gets)
	}
}

// bucketMaxAge is the bucket's MaxAge, 0 where it has none: read from the bucket's status at the
// reader's first need of it and kept, since the listener that owns the bucket sets it once.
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

// headKeys answers the bucket's keys of pull request number at sha that are key, a key Key builds,
// compared without case: the listener keys a record by the repository as a webhook or a read
// spells it, so one head can hold a key under each spelling of the name that differs in case
// alone. It scans the keys of every repository's pull request number at sha in one watch of the
// keys alone (`*.*.pr<number>.<sha>`, which no request key matches), within ctx and RecordWait on
// c, the caller's store clock (Store.clock), or the process clock for a Reader, which holds none;
// a watch that ends before it has delivered every key is an error, and a key the bucket has
// deleted is none. Each entry answered carries its key's time, its last put's.
func headKeys(ctx context.Context, c clock.Clock, kv bus.KeyValue, number, sha, key string) ([]jetstream.KeyValueEntry, error) {
	ctx, cancel := c.WithTimeout(ctx, RecordWait)
	defer cancel()
	countRead(ctx, 1, 0)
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
