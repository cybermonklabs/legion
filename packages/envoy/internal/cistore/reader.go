package cistore

import (
	"context"
	"errors"
	"fmt"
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

// HeadRecords reads the head's stored bytes without decoding them. A settler read includes every
// matching repository spelling; an ordinary read includes the exact spelling alone.
func (r *ClientReader) HeadRecords(ctx context.Context, owner, repo, number, sha string) ([]cievidence.StoredRecord, time.Duration, error) {
	reader, err := r.bind()
	if err != nil {
		return nil, 0, err
	}
	return reader.HeadRecords(ctx, owner, repo, number, sha)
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
	records, _, err := r.HeadRecords(ctx, owner, repo, number, sha)
	if err != nil {
		return State{}, false, err
	}
	return DecodeHeadRecord(owner, repo, number, sha, records)
}

func (r *Reader) settlerHead(ctx context.Context, owner, repo, number, sha string) (State, bool, error) {
	records, maxAge, err := r.HeadRecords(ctx, owner, repo, number, sha)
	if err != nil {
		return State{}, false, err
	}
	return FoldHeadRecords(owner, repo, number, sha, maxAge, records)
}

// HeadRecords reads a head's leader records and the age limit applied to them, without decoding.
func (r *Reader) HeadRecords(ctx context.Context, owner, repo, number, sha string) ([]cievidence.StoredRecord, time.Duration, error) {
	key := Key(owner, repo, number, sha)
	if !r.settler {
		entry, err := r.bucket.GetFromLeader(ctx, key)
		if errors.Is(err, nats.ErrKeyNotFound) {
			return nil, 0, nil
		}
		if err != nil {
			return nil, 0, err
		}
		return []cievidence.StoredRecord{{Key: entry.Key(), Value: entry.Value(), Created: entry.Created()}}, 0, nil
	}
	scanned, err := headKeys(ctx, r.clock, r.bucket, number, sha, key)
	if err != nil || len(scanned) == 0 {
		return nil, 0, err
	}
	maxAge, err := r.bucketMaxAge()
	if err != nil {
		return nil, 0, err
	}
	records := make([]cievidence.StoredRecord, 0, len(scanned))
	for _, found := range scanned {
		entry, err := r.bucket.GetFromLeader(ctx, found.Key())
		if errors.Is(err, nats.ErrKeyNotFound) {
			continue
		}
		if err != nil {
			return nil, 0, err
		}
		records = append(records, cievidence.StoredRecord{Key: entry.Key(), Value: entry.Value(), Created: entry.Created()})
	}
	return records, maxAge, nil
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
