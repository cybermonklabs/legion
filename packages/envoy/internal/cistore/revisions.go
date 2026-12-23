package cistore

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
)

// RevisionKey is the key of head's record (Key) folded to lower case, the key RecordRevisions keeps
// the newest revision of the head's records under, whatever spelling of the repository's name each
// one has.
func RevisionKey(owner, repo, number, sha string) string {
	return strings.ToLower(Key(owner, repo, number, sha))
}

const (
	revisionsKeys        = "*.*.*.*"
	revisionsFirstRetry  = time.Second
	revisionsLastRetry   = 30 * time.Second
	revisionsForgetEvery = time.Hour
)

// RecordRevisions keeps the newest revision of each head's CI record (RevisionKey) from a watch of
// the bucket's record keys that reads no record's value. The bucket numbers every write in one
// rising sequence, so the newest revision of a head under any spelling moves with each write of any
// of its records, and a reader learns that a record changed with no read of the bucket: the watch
// costs one message for each record write. It forgets a key the bucket's MaxAge has expired. Make it
// with NewRecordRevisions, and run it (Run).
type RecordRevisions struct {
	client    *bus.Client
	mu        sync.RWMutex
	revisions map[string]revisionAt
	watched   bool
}

type revisionAt struct {
	revision uint64
	put      time.Time
}

// NewRecordRevisions is a RecordRevisions over client's connection.
func NewRecordRevisions(client *bus.Client) *RecordRevisions {
	return &RecordRevisions{client: client}
}

// Revisions answers the newest revision of each of keys, each a RevisionKey, 0 for one that no
// record holds, and watched false where the watch has not read every record since it last attached,
// so it cannot tell.
func (r *RecordRevisions) Revisions(keys []string) (revisions map[string]uint64, watched bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if !r.watched {
		return nil, false
	}
	revisions = make(map[string]uint64, len(keys))
	for _, key := range keys {
		revisions[key] = r.revisions[key].revision
	}
	return revisions, true
}

// Run watches the bucket until ctx ends, and watches it again after its connection changes, its
// watch ends or an attempt fails, waiting between failed attempts from a second up to 30 seconds.
func (r *RecordRevisions) Run(ctx context.Context) {
	wait := revisionsFirstRetry
	for {
		changed := r.client.ConnectionChanged()
		err := r.watch(ctx, changed)
		r.detach()
		if ctx.Err() != nil {
			return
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
	watcher, err := kv.WatchKeys(watching, revisionsKeys, jetstream.MetaOnly())
	if err != nil {
		return fmt.Errorf("cistore: watch the CI records' revisions: %w", err)
	}
	defer func() {
		_ = watcher.Stop()
		go bus.DrainWatcher(watcher)
	}()
	read := map[string]revisionAt{}
	forget := time.NewTicker(revisionsForgetEvery)
	defer forget.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-changed:
			changed = r.client.ConnectionChanged()
			if r.client.Connection() != conn {
				return nil
			}
		case <-forget.C:
			r.forget(time.Now(), state.MaxAge)
		case entry, open := <-watcher.Updates():
			if !open {
				return nil
			}
			if entry == nil {
				r.attach(read)
				read = nil
				continue
			}
			if read != nil {
				see(read, entry)
				continue
			}
			r.mu.Lock()
			see(r.revisions, entry)
			r.mu.Unlock()
		}
	}
}

func see(revisions map[string]revisionAt, entry jetstream.KeyValueEntry) {
	key := strings.ToLower(entry.Key())
	if held := revisions[key]; entry.Revision() > held.revision {
		revisions[key] = revisionAt{revision: entry.Revision(), put: entry.Created()}
	}
}

func (r *RecordRevisions) attach(read map[string]revisionAt) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.revisions, r.watched = read, true
}

func (r *RecordRevisions) detach() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.revisions, r.watched = nil, false
}

func (r *RecordRevisions) forget(now time.Time, maxAge time.Duration) {
	if maxAge <= 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for key, held := range r.revisions {
		if !held.put.Add(maxAge).After(now) {
			delete(r.revisions, key)
		}
	}
}
