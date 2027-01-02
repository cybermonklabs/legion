package cistore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/pace"
)

type Reader struct {
	bucket   bus.KeyValue
	settler  bool
	clock    clock.Clock
	mu       sync.Mutex
	maxAge   time.Duration
	maxAgeAt time.Time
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

// WithReaderClock sets the clock a reader reads the time on, clock.Real() by default and when c is
// nil: for a settler's reader the moment past which it leaves a key out of its fold (pastMaxAge),
// when it reads the bucket's MaxAge again (every revisionsProbeEvery), and its wait for a head's
// keys; for a ClientReader when it names the missing bucket again (pace.MissingStoreLine).
func WithReaderClock(c clock.Clock) ReaderOption {
	return func(o *readerOpts) {
		if c != nil {
			o.clock = c
		}
	}
}

func readerOptsOf(opts []ReaderOption) readerOpts {
	o := readerOpts{clock: clock.Real()}
	for _, f := range opts {
		f(&o)
	}
	return o
}

// OpenReader waits for the CI bucket within ctx without closing the caller's connection.
// A canceled read-only open may finish later, but its result is discarded.
func OpenReader(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, opts ...ReaderOption) (*Reader, error) {
	o := readerOptsOf(opts)
	bucket, _, err := bus.Bounded(ctx, nil, func() (bus.KeyValue, error) {
		return bus.OpenKeyValue(ctx, conn, js, bus.CIStateBucket)
	})
	if err != nil {
		return nil, err
	}
	return &Reader{bucket: bucket, settler: o.settler, clock: o.clock}, nil
}

// ReadCheckWaitHead reads the current record from the stream leader, including on listeners that do not write CI records.
// Each spelling of a repository's name keeps its own record and settles on its own subject, so a head that also has
// a record under another spelling is unknown here: the asked subject does not carry that record's verdicts.
func ReadCheckWaitHead(ctx context.Context, client *bus.Client, owner, repo, number, sha string) (Summary, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, bus.RequestTimeout)
	defer cancel()
	reader, err := OpenReader(ctx, client.Connection(), client.JS(), WithSettlerLookup())
	if err != nil {
		return Summary{}, false, err
	}
	held, found, err := reader.Head(ctx, owner, repo, number, sha)
	if err != nil {
		return Summary{}, false, err
	}
	if found && (len(held.HeadRecords) != 1 || held.HeadRecords[0].Owner != owner || held.HeadRecords[0].Repo != repo) {
		return Summary{}, false, errors.New("the head's CI record is held under another spelling of the repository")
	}
	var state State
	if found {
		state = held.HeadRecords[0]
	}
	pending := waitsOnAnEnd(state)
	if !found || stoppedAt(state, time.Now().UnixMilli()) || (!pending && !hasCheckRunID(observedRuns(state, currentRuns(state)))) {
		return Summary{}, false, errors.New("current CI attempt is unknown")
	}
	return SummaryOf(state), pending, nil
}

type ClientReader struct {
	client  *bus.Client
	opts    []ReaderOption
	clock   clock.Clock
	binding chan struct{}
	conn    *nats.Conn
	reader  *Reader
	missing pace.Repeat
}

func NewClientReader(client *bus.Client, opts ...ReaderOption) *ClientReader {
	return &ClientReader{client: client, opts: opts, clock: readerOptsOf(opts).clock, binding: make(chan struct{}, 1)}
}

func (r *ClientReader) Head(ctx context.Context, owner, repo, number, sha string) (State, bool, error) {
	reader, err := r.bind(ctx)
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

func (r *ClientReader) bind(ctx context.Context) (*Reader, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	type connection struct {
		conn *nats.Conn
		js   nats.JetStreamContext
	}
	current, _, err := bus.Bounded(ctx, nil, func() (connection, error) {
		if !r.client.Connected() {
			return connection{}, errors.New("NATS is not connected, so the CI record reader cannot be bound yet")
		}
		return connection{r.client.Connection(), r.client.JS()}, nil
	})
	if err != nil {
		return nil, err
	}
	reader, nameMissing, err := r.open(ctx, current.conn, current.js)
	if nameMissing {
		slog.Error("cistore: the CI bucket is missing, so no head's CI record can be read", "bucket", bus.CIStateBucket,
			"error", bus.MissingStore("KV_"+bus.CIStateBucket, r.client.StreamsOperatorMade(), false, err))
	}
	return reader, err
}

func (r *ClientReader) open(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext) (reader *Reader, nameMissing bool, err error) {
	if reader, err := r.boundTo(ctx, conn); reader != nil || err != nil {
		return reader, false, err
	}
	reader, err = OpenReader(ctx, conn, js, r.opts...)
	if taken := r.take(ctx); taken != nil {
		return nil, false, taken
	}
	defer r.free()
	if err != nil {
		return nil, bus.BucketMissing(err) && r.missing.Due(r.clock.Now(), 0), err
	}
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	if r.reader != nil && r.conn == conn {
		return r.reader, false, nil
	}
	r.missing.End()
	r.conn, r.reader = conn, reader
	return reader, false, nil
}

func (r *ClientReader) boundTo(ctx context.Context, conn *nats.Conn) (*Reader, error) {
	if err := r.take(ctx); err != nil {
		return nil, err
	}
	defer r.free()
	if r.conn != conn {
		return nil, nil
	}
	return r.reader, nil
}

func (r *ClientReader) take(ctx context.Context) error {
	select {
	case r.binding <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *ClientReader) free() { <-r.binding }

// Head waits for the CI record within ctx. A canceled read-only lookup may finish later;
// no caller work runs in that lookup.
func (r *Reader) Head(ctx context.Context, owner, repo, number, sha string) (State, bool, error) {
	type answer struct {
		state State
		found bool
	}
	got, _, err := bus.Bounded(ctx, nil, func() (answer, error) {
		state, found, err := r.head(ctx, owner, repo, number, sha)
		return answer{state, found}, err
	})
	return got.state, got.found, err
}

func (r *Reader) head(ctx context.Context, owner, repo, number, sha string) (State, bool, error) {
	if r.settler {
		return r.settlerHead(ctx, owner, repo, number, sha)
	}
	countRead(ctx, 0, 1)
	entry, err := r.bucket.GetListedFromLeader(ctx, Key(owner, repo, number, sha))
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
	keys, err := headKeys(ctx, r.clock, r.bucket, number, sha, Key(owner, repo, number, sha))
	if err != nil || len(keys) == 0 {
		return State{}, false, err
	}
	maxAge, err := r.bucketMaxAge(ctx)
	if err != nil {
		return State{}, false, err
	}
	now := r.clock.Now()
	var states []State
	var earliest, latest time.Time
	overflowed := false
	for _, key := range keys {
		countRead(ctx, 0, 1)
		entry, err := r.bucket.GetListedFromLeader(ctx, key)
		if errors.Is(err, nats.ErrKeyNotFound) {
			continue
		}
		if err != nil {
			return State{}, false, err
		}
		if pastMaxAge(entry.Created(), maxAge, now) {
			continue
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
	merged.HeadRecords = states
	return merged, true, nil
}

// ReadCount counts what a Reader asks of the bucket under a context that carries it (WithReadCount):
// one for each listing of a head's keys (headKeys) and one for each key it then reads, whatever each
// answered. It leaves out the read of the bucket's MaxAge (bucketMaxAge), and the listings and the
// second read that bus.KeyValue.GetListedFromLeader sends where its first read finds none. The merge
// gate writes the count of its read at a head in a log line.
type ReadCount struct {
	listings, gets atomic.Int64
}

// Listings is the count of listings of a head's keys.
func (c *ReadCount) Listings() int64 { return c.listings.Load() }

// Gets is the count of gets of a key.
func (c *ReadCount) Gets() int64 { return c.gets.Load() }

type readCountKey struct{}

// WithReadCount is ctx carrying a new ReadCount, which each read of a Reader under it adds to.
func WithReadCount(ctx context.Context) (context.Context, *ReadCount) {
	count := &ReadCount{}
	return context.WithValue(ctx, readCountKey{}, count), count
}

func countRead(ctx context.Context, listings, gets int64) {
	if count, ok := ctx.Value(readCountKey{}).(*ReadCount); ok {
		count.listings.Add(listings)
		count.gets.Add(gets)
	}
}

func (r *Reader) bucketMaxAge(ctx context.Context) (time.Duration, error) {
	now := r.clock.Now()
	r.mu.Lock()
	maxAge, at := r.maxAge, r.maxAgeAt
	r.mu.Unlock()
	if !at.IsZero() && now.Sub(at) < revisionsProbeEvery {
		return maxAge, nil
	}
	state, err := r.bucket.ReadStreamState(ctx)
	eventline.APIError("Reader.bucketMaxAge", "STREAM.INFO", err)
	if err != nil {
		return 0, fmt.Errorf("read the CI bucket's MaxAge: %w", err)
	}
	r.mu.Lock()
	r.maxAge, r.maxAgeAt = state.MaxAge, now
	r.mu.Unlock()
	return state.MaxAge, nil
}

func headKeys(ctx context.Context, c clock.Clock, kv bus.KeyValue, number, sha, key string) ([]string, error) {
	ctx, cancel := clock.WithShownTimeout(c, ctx, RecordWait)
	defer cancel()
	countRead(ctx, 1, 0)
	listed, err := kv.StoredKeys(ctx, "*.*.pr"+cievidence.Segment(number)+"."+cievidence.Segment(sha), 0)
	if err != nil {
		return nil, fmt.Errorf("cistore: list the records of #%s at %s: %w", number, sha, err)
	}
	return slices.DeleteFunc(listed, func(stored string) bool { return !strings.EqualFold(stored, key) }), nil
}
