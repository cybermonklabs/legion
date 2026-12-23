package cistore

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
)

// RevisionKey folds the spellings whose records one head read merges, so each spelling's write
// or expiration invalidates that head's dependency.
func RevisionKey(owner, repo, number, sha string) string {
	return strings.ToLower(Key(owner, repo, number, sha))
}

const (
	revisionsFirstRetry  = time.Second
	revisionsLastRetry   = 30 * time.Second
	revisionsForgetEvery = time.Hour
	revisionsProbeEvery  = 2 * time.Second
)

// RecordRevisions watches record metadata so cache validation reads no bucket. Its per-head
// tokens are local and monotonic: a reattached watch cannot reuse a token from an older stream.
type RecordRevisions struct {
	client     *bus.Client
	mu         sync.Mutex
	revisions  map[string]*recordRevision
	generation uint64
	watched    bool
	changed    <-chan struct{}
	maxAge     time.Duration
	now        func() time.Time
}

type revisionAt struct {
	revision uint64
	put      time.Time
}

type recordRevision struct {
	revision uint64
	keys     map[string]revisionAt
}

// NewRecordRevisions is a RecordRevisions over client's connection.
func NewRecordRevisions(client *bus.Client) *RecordRevisions {
	return &RecordRevisions{client: client}
}

// Revisions samples keys and the watch generation under one lock, so a reader can fence a record
// read with generation-only samples (no keys). The generation changes on each effective update,
// attach, detach or expiration; watched is false until the watch has read every record.
func (r *RecordRevisions) Revisions(keys []string) (revisions map[string]uint64, generation uint64, watched bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	select {
	case <-r.changed:
		r.detachLocked()
	default:
	}
	if !r.watched {
		return nil, r.generation, false
	}
	if len(keys) > 0 {
		now := time.Now()
		if r.now != nil {
			now = r.now()
		}
		revisions = make(map[string]uint64, len(keys))
		for _, key := range keys {
			r.forgetKey(key, now, r.maxAge)
			if held := r.revisions[key]; held != nil {
				revisions[key] = held.revision
			} else {
				revisions[key] = 0
			}
		}
	}
	return revisions, r.generation, true
}

// Run watches the bucket until ctx ends, and watches it again after its connection changes, its
// watch ends or an attempt fails, waiting between failed attempts from a second up to 30 seconds.
func (r *RecordRevisions) Run(ctx context.Context) {
	wait := revisionsFirstRetry
	for {
		changed := r.client.ConnectionChanged()
		err := r.watch(ctx, changed)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			slog.Warn("cistore: the CI record revision watch is not attached; it tries again", "error", err)
		}
		if err == nil {
			wait = revisionsFirstRetry
			continue
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-changed:
		case <-timer.C:
		}
		timer.Stop()
		wait = min(2*wait, revisionsLastRetry)
	}
}

var errRevisionsNotConnected = errors.New("cistore: the NATS client is not connected")

func (r *RecordRevisions) watch(ctx context.Context, changed <-chan struct{}) error {
	conn := r.client.Connection()
	if conn == nil || !conn.IsConnected() {
		return errRevisionsNotConnected
	}
	opening, cancel := context.WithTimeout(ctx, bus.RequestTimeout)
	kv, err := bus.OpenKeyValue(opening, conn, r.client.JS(), bus.CIStateBucket)
	cancel()
	if err != nil {
		return fmt.Errorf("cistore: open the CI bucket %s: %w", bus.CIStateBucket, err)
	}
	state, err := kv.ReadStreamState(ctx)
	if err != nil {
		return fmt.Errorf("cistore: read the age limit of the CI bucket: %w", err)
	}
	watching, stop := context.WithCancel(ctx)
	defer stop()
	watcher, err := kv.WatchKeys(watching, recordKeys, jetstream.MetaOnly())
	if err != nil {
		return fmt.Errorf("cistore: watch the CI records' revisions: %w", err)
	}
	defer func() {
		_ = watcher.Stop()
		go bus.DrainWatcher(watcher)
	}()
	defer r.detach()
	read := map[string]revisionAt{}
	forget := time.NewTicker(revisionsForgetEvery)
	defer forget.Stop()
	probe := time.NewTicker(revisionsProbeEvery)
	defer probe.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-changed:
			return nil
		case <-probe.C:
			current, err := kv.ReadStreamState(ctx)
			if err != nil {
				return fmt.Errorf("cistore: confirm the CI record stream: %w", err)
			}
			if !current.Created.Equal(state.Created) {
				return errors.New("cistore: the CI record bucket was recreated")
			}
		case <-forget.C:
			r.forget(time.Now(), state.MaxAge)
		case entry, open := <-watcher.Updates():
			if !open {
				return nil
			}
			if entry == nil {
				if read != nil {
					current, err := kv.ReadStreamState(ctx)
					if err != nil {
						return fmt.Errorf("cistore: confirm the CI record stream before attachment: %w", err)
					}
					if !current.Created.Equal(state.Created) {
						return errors.New("cistore: the CI record bucket was recreated before attachment")
					}
					r.attach(read, state.MaxAge, changed)
					read = nil
				}
				continue
			}
			if read != nil {
				see(read, entry)
				continue
			}
			r.mu.Lock()
			if r.watched {
				r.see(entry)
			}
			r.mu.Unlock()
		}
	}
}

func see(revisions map[string]revisionAt, entry jetstream.KeyValueEntry) bool {
	key := entry.Key()
	if held := revisions[key]; entry.Revision() > held.revision {
		revisions[key] = revisionAt{revision: entry.Revision(), put: entry.Created()}
		return true
	}
	return false
}

func (r *RecordRevisions) attach(read map[string]revisionAt, maxAge time.Duration, changed <-chan struct{}) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.generation++
	r.revisions = make(map[string]*recordRevision, len(read))
	for key, at := range read {
		folded := strings.ToLower(key)
		held := r.revisions[folded]
		if held == nil {
			held = &recordRevision{revision: r.generation, keys: map[string]revisionAt{}}
			r.revisions[folded] = held
		}
		held.keys[key] = at
	}
	r.maxAge, r.changed, r.watched = maxAge, changed, true
}

func (r *RecordRevisions) detach() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.detachLocked()
}

func (r *RecordRevisions) detachLocked() {
	r.revisions, r.watched = nil, false
	r.changed = nil
	r.generation++
}

func (r *RecordRevisions) forget(now time.Time, maxAge time.Duration) {
	if maxAge <= 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for key := range r.revisions {
		r.forgetKey(key, now, maxAge)
	}
}

func (r *RecordRevisions) see(entry jetstream.KeyValueEntry) {
	key := strings.ToLower(entry.Key())
	held := r.revisions[key]
	if held == nil {
		held = &recordRevision{keys: map[string]revisionAt{}}
		r.revisions[key] = held
	}
	if see(held.keys, entry) {
		r.generation++
		held.revision = r.generation
	}
}

func (r *RecordRevisions) forgetKey(key string, now time.Time, maxAge time.Duration) {
	if maxAge <= 0 {
		return
	}
	held := r.revisions[key]
	if held == nil {
		return
	}
	for spelling, at := range held.keys {
		if !at.put.Add(maxAge).After(now) {
			delete(held.keys, spelling)
			r.generation++
			held.revision = r.generation
		}
	}
	if len(held.keys) == 0 {
		delete(r.revisions, key)
	}
}
