package cistore

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
)

// ReadWatch is a process's one watch of the read requests, which every writer the process binds
// lists them from (Writer.ReadRequests). The first listing makes it, and a listing after it broke
// makes it again; each of those reads the bucket's read requests once. Between them it follows each
// put and delete, so a listing walks nothing: it reads the newest revision of the read requests and
// waits for the watch to have delivered it. End ends it with the process.
type ReadWatch struct {
	logger *logging.Logger

	mu       sync.Mutex
	watcher  *kvwatch.Watcher
	ended    bool
	requests kvwatch.Copy[contracts.CIReadRequest]
	applied  uint64
	advanced chan struct{}
	maxAge   time.Duration
	repairs  int
	repairAt time.Time
	now      func() time.Time
}

var readRereads = kvwatch.Backoff{First: 5 * time.Second, Max: 2 * time.Minute}

const readStaleBound = 30 * time.Minute

var errReadWatchEnded = errors.New("cistore: the watch of the read requests has ended")

var errReadWatchDown = errors.New("cistore: the watch of the read requests does not follow the bucket")

// NewReadWatch makes a process's watch of the read requests, which its first listing starts.
func NewReadWatch(logger *logging.Logger) *ReadWatch {
	return &ReadWatch{
		logger:   logger,
		requests: kvwatch.NewCopy(kvwatch.Rows[contracts.CIReadRequest]{Decode: decodeReadRequest}),
	}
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
	if watcher.Err() != nil || watcher.NeedsRead() {
		if err := v.repair(ctx, watcher, kv); err != nil {
			return nil, err
		}
	}
	if err := watcher.WaitFollowing(ctx); err != nil {
		return nil, fmt.Errorf("%w yet: %w", errReadWatchDown, err)
	}
	newest, err := kv.LastRevisionFromLeader(ctx, readRequestKeys)
	if err != nil {
		return nil, fmt.Errorf("cistore: read the newest revision of the read requests: %w", err)
	}
	if err := v.waitApplied(ctx, newest); err != nil {
		return nil, err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if !watcher.Following() {
		return nil, errReadWatchDown
	}
	v.repairs, v.repairAt = 0, time.Time{}
	now := v.clock()
	requests := make([]contracts.CIReadRequest, 0, v.requests.Len())
	for key, request := range v.requests.All() {
		if v.maxAge > 0 && now.Sub(request.Created) > v.maxAge {
			v.requests.Forget(key)
			continue
		}
		requests = append(requests, request)
	}
	slices.SortFunc(requests, func(a, b contracts.CIReadRequest) int { return cmp.Compare(a.Revision, b.Revision) })
	return requests, nil
}

func (v *ReadWatch) waitApplied(ctx context.Context, revision uint64) error {
	v.mu.Lock()
	for v.applied < revision {
		if v.advanced == nil {
			v.advanced = make(chan struct{})
		}
		advanced := v.advanced
		v.mu.Unlock()
		select {
		case <-advanced:
		case <-ctx.Done():
			return fmt.Errorf("%w: it has not delivered revision %d yet: %w", errReadWatchDown, revision, ctx.Err())
		}
		v.mu.Lock()
	}
	v.mu.Unlock()
	return nil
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

func (v *ReadWatch) repair(ctx context.Context, watcher *kvwatch.Watcher, kv bus.KeyValue) error {
	v.mu.Lock()
	now := v.clock()
	if now.Before(v.repairAt) {
		at := v.repairAt
		v.mu.Unlock()
		return fmt.Errorf("%w; it is made again from %s", errReadWatchDown, at.UTC().Format(time.RFC3339))
	}
	v.repairAt = now.Add(readRereads.Wait(v.repairs))
	v.repairs++
	v.mu.Unlock()
	if err := watcher.Rewatch(ctx, kv.Conn()); err != nil {
		return fmt.Errorf("%w, and making it again failed: %w", errReadWatchDown, err)
	}
	return nil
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
		v.watcher.Start()
	}
	return v.watcher, nil
}

// End ends the watch, and every later listing answers that it has ended.
func (v *ReadWatch) End(ctx context.Context) {
	v.mu.Lock()
	watcher := v.watcher
	v.ended = true
	v.mu.Unlock()
	if watcher != nil {
		watcher.End(ctx)
	}
}

type readCache struct{ v *ReadWatch }

func (c readCache) BeginRead(read kvwatch.Read) {
	c.v.mu.Lock()
	defer c.v.mu.Unlock()
	c.v.requests.BeginRead(read)
	if read.Recreated {
		c.v.applied = 0
	}
}

func (c readCache) Apply(entry kvwatch.Entry, _ kvwatch.Read) {
	c.v.mu.Lock()
	defer c.v.mu.Unlock()
	_ = c.v.requests.Delivered(entry)
	if _, kept := c.v.requests.Get(entry.Key); !kept {
		c.v.requests.Forget(entry.Key)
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
