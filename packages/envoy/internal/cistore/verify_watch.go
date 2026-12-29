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

// VerifyWatch is a process's one watch of the verify requests, shared by every writer it binds, and
// the owner of its ReadWatch. A listing after a reconnect makes the watch again, once however many
// reconnects came before it: a NATS crash that loses acknowledged writes drops the connection and
// gives their revisions out again, and a watch that has passed them does not deliver them. That
// repair is one for all callers, independently of their listing deadlines, and End cancels it.
type VerifyWatch struct {
	logger *logging.Logger
	reads  *ReadWatch

	mu        sync.Mutex
	watcher   *kvwatch.Watcher
	life      connLife
	ended     bool
	done      chan struct{}
	requests  kvwatch.Copy[verifyEntry]
	stream    time.Time
	maxAge    time.Duration
	repairs   int
	repairAt  time.Time
	repairing *readRepair
	repairErr error
	now       func() time.Time
	options   []kvwatch.Option
	holds     map[string]verifyHold
	holdReads uint64
}

type verifyEntry struct {
	request contracts.CIVerifyRequest
	created time.Time
}

type verifyHold struct {
	revision uint64
	stream   int64
	at       time.Time
	read     uint64
}

var verifyRereads = kvwatch.Backoff{First: 5 * time.Second, Max: 2 * time.Minute}

const verifyStaleBound = 30 * time.Minute

var errVerifyWatchEnded = errors.New("cistore: the watch of the verify requests has ended")

var errVerifyWatchDown = errors.New("cistore: the watch of the verify requests does not follow the bucket")

// NewVerifyWatch makes a process's verify watch and its separate read watch; their first listings
// start them, and End ends both.
func NewVerifyWatch(logger *logging.Logger, options ...kvwatch.Option) *VerifyWatch {
	return &VerifyWatch{
		logger:   logger,
		reads:    NewReadWatch(logger),
		done:     make(chan struct{}),
		requests: newVerifyCopy(),
		options:  slices.Clone(options),
		holds:    map[string]verifyHold{},
	}
}

func newVerifyCopy() kvwatch.Copy[verifyEntry] {
	return kvwatch.NewCopy(kvwatch.Rows[verifyEntry]{Decode: decodeVerifyRequest})
}

func decodeVerifyRequest(entry kvwatch.Entry) (verifyEntry, bool, error) {
	var request verifyRequest
	if err := json.Unmarshal(entry.Value, &request); err != nil ||
		entry.Key != verifyKey(request.Owner, request.Repo, request.Number, request.SHA) {
		return verifyEntry{}, false, nil
	}
	return verifyEntry{
		request: contracts.CIVerifyRequest{
			Head:     contracts.CIHead{Owner: request.Owner, Repo: request.Repo, Number: request.Number, SHA: request.SHA},
			Revision: entry.Revision,
			Episode:  request.Generation,
			ClaimID:  request.ClaimID,
		},
		created: entry.Created,
	}, true, nil
}

func (v *VerifyWatch) list(ctx context.Context, kv bus.KeyValue) ([]contracts.CIVerifyRequest, error) {
	watcher, err := v.watcherOn(kv)
	if err != nil {
		return nil, err
	}
	if err := v.repair(ctx, watcher, kv); err != nil {
		return nil, err
	}
	waitErr := watcher.WaitFollowing(ctx)
	v.mu.Lock()
	defer v.mu.Unlock()
	switch {
	case v.ended:
		return nil, errVerifyWatchEnded
	case waitErr != nil:
		return nil, fmt.Errorf("%w yet: %w", errVerifyWatchDown, waitErr)
	case !watcher.Following() || v.life.over(watcher):
		return nil, errVerifyWatchDown
	}
	v.repairs, v.repairAt = 0, time.Time{}
	v.repairErr = nil
	now := v.clock()
	stream := v.stream.UnixNano()
	requests := make([]contracts.CIVerifyRequest, 0, v.requests.Len())
	for key, held := range v.requests.All() {
		if v.maxAge > 0 && now.Sub(held.created) > v.maxAge {
			v.requests.Forget(key)
			continue
		}
		request := held.request
		request.Stream = stream
		requests = append(requests, request)
	}
	for key := range v.holds {
		if _, ok := v.requests.Get(key); !ok {
			delete(v.holds, key)
		}
	}
	slices.SortFunc(requests, func(a, b contracts.CIVerifyRequest) int { return cmp.Compare(a.Revision, b.Revision) })
	return requests, nil
}

func (v *VerifyWatch) held(key string) (contracts.CIVerifyRequest, time.Time, bool, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.ended {
		return contracts.CIVerifyRequest{}, time.Time{}, false, errVerifyWatchEnded
	}
	if v.watcher == nil || !v.watcher.Following() {
		return contracts.CIVerifyRequest{}, time.Time{}, false, errVerifyWatchDown
	}
	entry, ok := v.requests.Get(key)
	if !ok || v.maxAge > 0 && v.clock().Sub(entry.created) > v.maxAge {
		return contracts.CIVerifyRequest{}, time.Time{}, false, nil
	}
	request := entry.request
	request.Stream = v.stream.UnixNano()
	return request, entry.created, true, nil
}

func (v *VerifyWatch) place(key string, request contracts.CIVerifyRequest) (placed contracts.CIVerifyRequest, written time.Time, current bool, hold verifyHold, known bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if entry, ok := v.requests.Get(key); ok {
		held := entry.request
		held.Stream = v.stream.UnixNano()
		if held.Revision != request.Revision || held.Stream != request.Stream {
			return held, entry.created, false, verifyHold{}, false
		}
		written = entry.created
	}
	hold, known = v.holds[key]
	return request, written, true, hold, known && hold.revision == request.Revision && hold.stream == request.Stream
}

func (v *VerifyWatch) learnHold(key string, hold verifyHold) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.holdReads++
	hold.read = v.holdReads
	if known, ok := v.holds[key]; ok && known.revision == hold.revision && known.stream == hold.stream && known.at.After(hold.at) {
		hold.at = known.at
	}
	v.holds[key] = hold
}

func (v *VerifyWatch) clock() time.Time {
	if v.now != nil {
		return v.now()
	}
	return time.Now()
}

func (v *VerifyWatch) repair(ctx context.Context, watcher *kvwatch.Watcher, kv bus.KeyValue) error {
	v.mu.Lock()
	if v.ended {
		v.mu.Unlock()
		return errVerifyWatchEnded
	}
	repair := v.repairing
	if repair == nil {
		if watcher.Err() == nil && !watcher.NeedsRead() && !v.life.over(watcher) {
			v.mu.Unlock()
			return nil
		}
		now := v.clock()
		if now.Before(v.repairAt) {
			at := v.repairAt
			err := v.repairErr
			v.mu.Unlock()
			if err != nil {
				return fmt.Errorf("%w; it is made again from %s, since the last attempt failed: %w", errVerifyWatchDown, at.UTC().Format(time.RFC3339), err)
			}
			return fmt.Errorf("%w; it is made again from %s", errVerifyWatchDown, at.UTC().Format(time.RFC3339))
		}
		v.repairAt = now.Add(verifyRereads.Wait(v.repairs))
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
		return errVerifyWatchEnded
	case ctx.Err() != nil:
		return fmt.Errorf("%w while it is made again: %w", errVerifyWatchDown, ctx.Err())
	case repair.err != nil:
		return fmt.Errorf("%w, and making it again failed: %w", errVerifyWatchDown, repair.err)
	}
	return nil
}

func (v *VerifyWatch) watcherOn(kv bus.KeyValue) (*kvwatch.Watcher, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.ended {
		return nil, errVerifyWatchEnded
	}
	if v.watcher == nil {
		options := append([]kvwatch.Option{
			kvwatch.WithKeys(verifyRequestKeys),
			kvwatch.WithRereadBackoff(verifyRereads),
			kvwatch.WithStaleBound(verifyStaleBound),
			kvwatch.WithLogger(v.logger.Slog()),
		}, v.options...)
		v.watcher = kvwatch.New("ci verify requests", kv, verifyCache{v}, options...)
		v.life = lifeOf(kv.Conn())
		v.watcher.Start()
	}
	return v.watcher, nil
}

func (v *VerifyWatch) drop(request contracts.CIVerifyRequest) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.watcher == nil || !v.watcher.Following() {
		return
	}
	head := request.Head
	key := verifyKey(head.Owner, head.Repo, head.Number, head.SHA)
	if entry, ok := v.requests.Get(key); ok {
		held := entry.request
		held.Stream = v.stream.UnixNano()
		if held == request {
			v.requests.Forget(key)
		}
	}
}

// End cancels the shared repair and ends both request watches within ctx, without either watch
// waiting for the other to stop; later listings report the end.
func (v *VerifyWatch) End(ctx context.Context) {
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
	var ended sync.WaitGroup
	ended.Go(func() { v.reads.End(ctx) })
	if watcher != nil {
		watcher.End(ctx)
	}
	if repair != nil {
		select {
		case <-repair.done:
		case <-ctx.Done():
		}
	}
	ended.Wait()
}

type verifyCache struct{ v *VerifyWatch }

func (c verifyCache) BeginRead(read kvwatch.Read) {
	c.v.mu.Lock()
	defer c.v.mu.Unlock()
	c.v.requests = newVerifyCopy()
	c.v.requests.BeginRead(read)
}

func (c verifyCache) Apply(entry kvwatch.Entry, _ kvwatch.Read) {
	c.v.mu.Lock()
	defer c.v.mu.Unlock()
	_ = c.v.requests.Delivered(entry)
	if _, kept := c.v.requests.Get(entry.Key); !kept {
		c.v.requests.Forget(entry.Key)
	}
}

func (c verifyCache) CompleteRead(read kvwatch.Read) {
	c.v.mu.Lock()
	defer c.v.mu.Unlock()
	c.v.requests.CompleteRead()
	c.v.stream = read.Stream
	c.v.maxAge = read.MaxAge
}
