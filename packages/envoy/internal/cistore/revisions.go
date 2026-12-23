package cistore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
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

// RecordRevisions watches record metadata so cache validation reads no bucket. Its version is
// computed from the records alone, so every process that watches the same stream answers the same
// version for the same records; its generation is local to this process.
type RecordRevisions struct {
	client *bus.Client
	clock  clock.Clock
	mu     sync.Mutex
	// revisions holds, by folded key, each exact spelling the bucket keeps.
	revisions  map[string]map[string]revisionAt
	created    time.Time
	generation uint64
	watched    bool
	changed    <-chan struct{}
	maxAge     time.Duration
	// attaching runs once a scan has read every record, before the watch confirms its stream and
	// attaches, so a test can hold the scan there; it is nil outside tests.
	attaching func()
}

type revisionAt struct {
	revision uint64
	put      time.Time
}

// NewRecordRevisions is a RecordRevisions over client's connection that reads the time on c.
func NewRecordRevisions(client *bus.Client, c clock.Clock) *RecordRevisions {
	return &RecordRevisions{client: client, clock: c}
}

// Revisions samples the version of keys and the watch generation under one lock, so a reader can
// fence a record read with generation-only samples (no keys, whose version is empty). The version
// digests the bucket stream's creation time and, for each folded key, the revision of each of its
// spellings that has not outlived the bucket's MaxAge (pastMaxAge) as the watch last read it, at
// attach or at a probe every revisionsProbeEvery, a key with none included. The generation changes
// on each effective update, attach, detach or expiration; watched is false until the watch has
// read every record.
func (r *RecordRevisions) Revisions(keys []string) (version string, generation uint64, watched bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	select {
	case <-r.changed:
		r.detachLocked()
	default:
	}
	if !r.watched {
		return "", r.generation, false
	}
	if len(keys) == 0 {
		return "", r.generation, true
	}
	now := r.clock.Now()
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%d\n", r.created.UnixNano())
	for _, key := range slices.Sorted(slices.Values(keys)) {
		r.forgetKey(key, now)
		held := r.revisions[key]
		_, _ = io.WriteString(h, key)
		for _, spelling := range slices.Sorted(maps.Keys(held)) {
			_, _ = fmt.Fprintf(h, " %s=%d", spelling, held[spelling].revision)
		}
		_, _ = io.WriteString(h, "\n")
	}
	return hex.EncodeToString(h.Sum(nil)), r.generation, true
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
		timer := r.clock.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-changed:
		case <-timer.C():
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
		return fmt.Errorf("cistore: read the CI record stream: %w", err)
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
	forget := r.clock.NewTimer(revisionsForgetEvery)
	defer forget.Stop()
	probe := r.clock.NewTimer(revisionsProbeEvery)
	defer probe.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-changed:
			return nil
		case <-probe.C():
			current, err := sameStream(ctx, kv, state)
			if err != nil {
				return err
			}
			r.mu.Lock()
			r.maxAge = current.MaxAge
			r.mu.Unlock()
			probe.Reset(revisionsProbeEvery)
		case <-forget.C():
			r.forget(r.clock.Now())
			forget.Reset(revisionsForgetEvery)
		case entry, open := <-watcher.Updates():
			if !open {
				return nil
			}
			if entry == nil {
				if read != nil {
					if r.attaching != nil {
						r.attaching()
					}
					current, err := sameStream(ctx, kv, state)
					if err != nil {
						return err
					}
					r.attach(read, current, changed)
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

// sameStream is the bucket's stream as it is now, or an error where that is no longer the stream
// the watch began on (began): a bucket deleted and created again starts its revisions over, and the
// watch's consumer can carry on in the new stream without telling.
func sameStream(ctx context.Context, kv bus.KeyValue, began bus.StreamState) (bus.StreamState, error) {
	current, err := kv.ReadStreamState(ctx)
	if err != nil {
		return bus.StreamState{}, fmt.Errorf("cistore: confirm the CI record stream: %w", err)
	}
	if !current.Created.Equal(began.Created) {
		return bus.StreamState{}, errors.New("cistore: the CI record bucket was recreated")
	}
	return current, nil
}

func see(revisions map[string]revisionAt, entry jetstream.KeyValueEntry) bool {
	key := entry.Key()
	if held := revisions[key]; entry.Revision() > held.revision {
		revisions[key] = revisionAt{revision: entry.Revision(), put: entry.Created()}
		return true
	}
	return false
}

func (r *RecordRevisions) attach(read map[string]revisionAt, state bus.StreamState, changed <-chan struct{}) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.generation++
	r.revisions = make(map[string]map[string]revisionAt, len(read))
	for key, at := range read {
		folded := strings.ToLower(key)
		if r.revisions[folded] == nil {
			r.revisions[folded] = map[string]revisionAt{}
		}
		r.revisions[folded][key] = at
	}
	r.created, r.maxAge, r.changed, r.watched = state.Created, state.MaxAge, changed, true
}

func (r *RecordRevisions) detach() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.detachLocked()
}

func (r *RecordRevisions) detachLocked() {
	r.revisions, r.watched = nil, false
	r.created, r.changed = time.Time{}, nil
	r.generation++
}

func (r *RecordRevisions) forget(now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for key := range r.revisions {
		r.forgetKey(key, now)
	}
}

func (r *RecordRevisions) see(entry jetstream.KeyValueEntry) {
	key := strings.ToLower(entry.Key())
	held := r.revisions[key]
	if held == nil {
		held = map[string]revisionAt{}
		r.revisions[key] = held
	}
	if see(held, entry) {
		r.generation++
	}
}

func (r *RecordRevisions) forgetKey(key string, now time.Time) {
	held := r.revisions[key]
	for spelling, at := range held {
		if pastMaxAge(at.put, r.maxAge, now) {
			delete(held, spelling)
			r.generation++
		}
	}
	if len(held) == 0 {
		delete(r.revisions, key)
	}
}

// pastMaxAge is whether a key put at put has outlived the bucket's maxAge (0 or less keeps keys for
// good) at now. The server removes such a key at a moment of its own, so the watch, the settler's
// read and the listener's record cache (Store.expired) leave it out from this moment on, and agree
// with no read of the bucket.
func pastMaxAge(put time.Time, maxAge time.Duration, now time.Time) bool {
	return maxAge > 0 && !put.Add(maxAge).After(now)
}
