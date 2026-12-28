package cistore

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
)

// ReadWatch is a process's one watch of the read requests, shared by every writer it binds.
// Listings wait for the newest acknowledged revision in the current storage incarnation.
// A broken watch is repaired once for all callers, independently of their listing deadlines.
// So is one whose connection was made again, because a NATS crash that loses acknowledged writes
// gives their revisions out again, and a watch that has passed them does not deliver them.
// An answered request whose key the leader does not find stays out of the listings, and later
// listings try its delete again, because a key that comes back refuses each new request for its head.
// End cancels that repair and ends the watch.
type ReadWatch struct {
	logger *logging.Logger

	mu        sync.Mutex
	watcher   *kvwatch.Watcher
	life      connLife
	ended     bool
	done      chan struct{}
	requests  kvwatch.Copy[contracts.CIReadRequest]
	answered  map[string]answeredRead
	tries     uint64
	stream    int64
	applied   uint64
	advanced  chan struct{}
	maxAge    time.Duration
	repairs   int
	repairAt  time.Time
	repairing *readRepair
	repairErr error
	now       func() time.Time
}

type connLife struct {
	conn       *nats.Conn
	reconnects uint64
}

func lifeOf(conn *nats.Conn) connLife {
	if conn == nil {
		return connLife{}
	}
	return connLife{conn: conn, reconnects: conn.Stats().Reconnects}
}

type answeredRead struct {
	request contracts.CIReadRequest
	tried   uint64
}

const readDeletesPerListing = 8

type readRepair struct {
	done   chan struct{}
	cancel context.CancelFunc
	err    error
}

var readRereads = kvwatch.Backoff{First: 5 * time.Second, Max: 2 * time.Minute}

const readStaleBound = 30 * time.Minute

var errReadWatchEnded = errors.New("cistore: the watch of the read requests has ended")

var errReadWatchDown = errors.New("cistore: the watch of the read requests does not follow the bucket")

// NewReadWatch makes a process's watch of the read requests, which its first listing starts.
func NewReadWatch(logger *logging.Logger) *ReadWatch {
	return &ReadWatch{
		logger:   logger,
		done:     make(chan struct{}),
		requests: newReadCopy(),
		answered: map[string]answeredRead{},
	}
}

func newReadCopy() kvwatch.Copy[contracts.CIReadRequest] {
	return kvwatch.NewCopy(kvwatch.Rows[contracts.CIReadRequest]{Decode: decodeReadRequest})
}

func sameRead(a, b contracts.CIReadRequest) bool {
	return a.Revision == b.Revision && a.Created.Equal(b.Created)
}

func decodeReadRequest(entry kvwatch.Entry) (contracts.CIReadRequest, bool, error) {
	var request readRequest
	if err := json.Unmarshal(entry.Value, &request); err != nil ||
		entry.Key != readKey(request.Owner, request.Repo, request.Number, request.SHA) {
		return contracts.CIReadRequest{}, false, nil
	}
	return contracts.CIReadRequest{
		Head:     contracts.CIHead{Owner: request.Owner, Repo: request.Repo, Number: request.Number, SHA: request.SHA},
		Revision: entry.Revision,
		Created:  entry.Created,
	}, true, nil
}

func (v *ReadWatch) list(ctx context.Context, kv bus.KeyValue) ([]contracts.CIReadRequest, error) {
	watcher, err := v.watcherOn(kv)
	if err != nil {
		return nil, err
	}
	for {
		if err := v.repair(ctx, watcher, kv, 0); err != nil {
			return nil, err
		}
		if err := watcher.WaitFollowing(ctx); err != nil {
			return nil, fmt.Errorf("%w yet: %w", errReadWatchDown, err)
		}
		_, watched := watcher.StreamHandle()
		stream := watched.UnixNano()
		newest, err := kv.LastRevisionFromLeader(ctx, readRequestKeys)
		if err != nil {
			return nil, fmt.Errorf("cistore: read the newest revision of the read requests: %w", err)
		}
		current, err := streamIdentity(ctx, kv)
		if err != nil {
			return nil, fmt.Errorf("cistore: confirm the storage incarnation of the read requests: %w", err)
		}
		if current != stream {
			if err := v.repair(ctx, watcher, kv, current); err != nil {
				return nil, err
			}
			continue
		}
		if err := v.waitApplied(ctx, stream, newest); err != nil {
			return nil, err
		}
		v.mu.Lock()
		defer v.mu.Unlock()
		if v.ended {
			return nil, errReadWatchEnded
		}
		_, watched = watcher.StreamHandle()
		if v.stream != stream || watched.UnixNano() != stream || v.applied < newest || !watcher.Following() || v.reconnected(watcher) {
			return nil, errReadWatchDown
		}
		v.repairs, v.repairAt = 0, time.Time{}
		v.repairErr = nil
		now := v.clock()
		expired := func(request contracts.CIReadRequest) bool {
			return v.maxAge > 0 && now.Sub(request.Created) > v.maxAge
		}
		maps.DeleteFunc(v.answered, func(_ string, answered answeredRead) bool { return expired(answered.request) })
		requests := make([]contracts.CIReadRequest, 0, v.requests.Len())
		for key, request := range v.requests.All() {
			if expired(request) {
				v.requests.Forget(key)
				continue
			}
			if _, answered := v.answered[key]; !answered {
				requests = append(requests, request)
			}
		}
		slices.SortFunc(requests, func(a, b contracts.CIReadRequest) int { return cmp.Compare(a.Revision, b.Revision) })
		return requests, nil
	}
}

func (v *ReadWatch) keepAnswered(key string, request contracts.CIReadRequest) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if held, ok := v.requests.Get(key); !ok || !sameRead(held, request) {
		return
	}
	if _, kept := v.answered[key]; !kept {
		v.answered[key] = answeredRead{request: request}
	}
}

func (v *ReadWatch) answeredToDelete() []contracts.CIReadRequest {
	v.mu.Lock()
	defer v.mu.Unlock()
	keys := slices.SortedFunc(maps.Keys(v.answered), func(a, b string) int {
		return cmp.Or(cmp.Compare(v.answered[a].tried, v.answered[b].tried),
			cmp.Compare(v.answered[a].request.Revision, v.answered[b].request.Revision))
	})
	keys = keys[:min(len(keys), readDeletesPerListing)]
	requests := make([]contracts.CIReadRequest, 0, len(keys))
	for _, key := range keys {
		v.tries++
		answered := v.answered[key]
		answered.tried = v.tries
		v.answered[key] = answered
		requests = append(requests, answered.request)
	}
	return requests
}

func (v *ReadWatch) waitApplied(ctx context.Context, stream int64, revision uint64) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	for {
		switch {
		case v.ended:
			return errReadWatchEnded
		case v.stream != stream:
			return errReadWatchDown
		case v.applied >= revision:
			return nil
		}
		if v.advanced == nil {
			v.advanced = make(chan struct{})
		}
		advanced := v.advanced
		v.mu.Unlock()
		select {
		case <-advanced:
		case <-v.done:
		case <-ctx.Done():
		}
		v.mu.Lock()
		if v.ended {
			return errReadWatchEnded
		}
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("%w: it has not delivered revision %d yet: %w", errReadWatchDown, revision, err)
		}
	}
}

func (v *ReadWatch) advance(revision uint64) {
	if revision <= v.applied {
		return
	}
	v.applied = revision
	if v.advanced != nil {
		close(v.advanced)
		v.advanced = nil
	}
}

func (v *ReadWatch) clock() time.Time {
	if v.now != nil {
		return v.now()
	}
	return time.Now()
}

func (v *ReadWatch) repair(ctx context.Context, watcher *kvwatch.Watcher, kv bus.KeyValue, stream int64) error {
	v.mu.Lock()
	if v.ended {
		v.mu.Unlock()
		return errReadWatchEnded
	}
	repair := v.repairing
	if repair == nil {
		if watcher.Err() == nil && !watcher.NeedsRead() && (stream == 0 || v.stream == stream) &&
			!v.reconnected(watcher) {
			v.mu.Unlock()
			return nil
		}
		now := v.clock()
		if now.Before(v.repairAt) {
			at := v.repairAt
			err := v.repairErr
			v.mu.Unlock()
			if err != nil {
				return fmt.Errorf("%w; it is made again from %s after making it again failed: %w", errReadWatchDown, at.UTC().Format(time.RFC3339), err)
			}
			return fmt.Errorf("%w; it is made again from %s", errReadWatchDown, at.UTC().Format(time.RFC3339))
		}
		v.repairAt = now.Add(readRereads.Wait(v.repairs))
		v.repairs++
		wait := 5*max(bus.RequestTimeout, watcher.RequestWait(), kv.DefaultWait()) + kvwatch.BackoffScanIdleTimeout
		run, cancel := context.WithTimeout(context.Background(), wait)
		repair = &readRepair{done: make(chan struct{}), cancel: cancel}
		v.repairing = repair
		go func() {
			life := lifeOf(kv.Conn())
			err := watcher.Rewatch(run, kv.Conn())
			if err == nil {
				err = watcher.WaitFollowing(run)
			}
			cancel()
			v.mu.Lock()
			if err == nil {
				v.life = life
			}
			repair.err = err
			v.repairErr = err
			v.repairing = nil
			close(repair.done)
			v.mu.Unlock()
		}()
	}
	v.mu.Unlock()
	select {
	case <-repair.done:
	case <-v.done:
	case <-ctx.Done():
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	switch {
	case v.ended:
		return errReadWatchEnded
	case ctx.Err() != nil:
		return fmt.Errorf("%w while it is made again: %w", errReadWatchDown, ctx.Err())
	case repair.err != nil:
		return fmt.Errorf("%w, and making it again failed: %w", errReadWatchDown, repair.err)
	}
	return nil
}

func (v *ReadWatch) reconnected(watcher *kvwatch.Watcher) bool {
	return lifeOf(watcher.KV().Conn()) != v.life
}

func (v *ReadWatch) watcherOn(kv bus.KeyValue) (*kvwatch.Watcher, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.ended {
		return nil, errReadWatchEnded
	}
	if v.watcher == nil {
		v.watcher = kvwatch.New("ci read requests", kv, readCache{v},
			kvwatch.WithKeys(readRequestKeys),
			kvwatch.WithRereadBackoff(readRereads),
			kvwatch.WithStaleBound(readStaleBound),
			kvwatch.WithLogger(v.logger.Slog()))
		v.life = lifeOf(kv.Conn())
		v.watcher.Start()
	}
	return v.watcher, nil
}

// End cancels the shared repair and ends the watch within ctx; later listings report its end.
func (v *ReadWatch) End(ctx context.Context) {
	v.mu.Lock()
	watcher := v.watcher
	repair := v.repairing
	if !v.ended {
		v.ended = true
		close(v.done)
	}
	if repair != nil {
		repair.cancel()
	}
	v.mu.Unlock()
	if watcher != nil {
		watcher.End(ctx)
	}
	if repair != nil {
		select {
		case <-repair.done:
		case <-ctx.Done():
		}
	}
}

type readCache struct{ v *ReadWatch }

func (c readCache) BeginRead(read kvwatch.Read) {
	c.v.mu.Lock()
	defer c.v.mu.Unlock()
	c.v.requests = newReadCopy()
	c.v.requests.BeginRead(read)
	if stream := read.Stream.UnixNano(); stream != c.v.stream {
		clear(c.v.answered)
		c.v.stream = stream
	}
	c.v.applied = 0
	if c.v.advanced != nil {
		close(c.v.advanced)
		c.v.advanced = nil
	}
}

func (c readCache) Apply(entry kvwatch.Entry, _ kvwatch.Read) {
	c.v.mu.Lock()
	defer c.v.mu.Unlock()
	_ = c.v.requests.Delivered(entry)
	request, kept := c.v.requests.Get(entry.Key)
	if !kept {
		c.v.requests.Forget(entry.Key)
	}
	if answered, ok := c.v.answered[entry.Key]; ok && (!kept || !sameRead(answered.request, request)) {
		delete(c.v.answered, entry.Key)
	}
	c.v.advance(entry.Revision)
}

func (c readCache) CompleteRead(read kvwatch.Read) {
	c.v.mu.Lock()
	defer c.v.mu.Unlock()
	c.v.requests.CompleteRead()
	c.v.maxAge = read.MaxAge
	c.v.advance(read.LastSeq)
}
