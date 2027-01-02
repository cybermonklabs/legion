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

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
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
// version for the same records; its generation is local to this process. Across a change of its
// connection it keeps the revisions it read, and resumes after through, the last revision it read,
// when kvwatch.ResumeFrom finds that the stream still holds every revision since then. Once an
// attempt finds a gap that kvwatch.Lasting reports, such as a stream gone back below through, no
// attempt resumes until one has read every record, even where the stream has grown past through
// again by then.
type RecordRevisions struct {
	client     *bus.Client
	clock      clock.Clock
	mu         sync.Mutex
	revisions  map[string]map[string]revisionAt
	created    time.Time
	generation uint64
	watched    bool
	changed    <-chan struct{}
	maxAge     time.Duration
	ageMoved   time.Time
	ageKnown   bool
	through    uint64
	resumable  bool

	testHooks revisionsTestHooks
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
// on each effective update, attach, detach or expiration. watched is false until the watch has
// read every record, and for revisionsProbeEvery after it read a change of the bucket's MaxAge
// from the one it last read attached, at a probe or when it attached again, as long as a Reader
// keeps the MaxAge it read (bucketMaxAge): until then a Reader can fold a head under the MaxAge
// before the change while the version follows the new one, so no fence of that fold may stand.
// Beside a version, watched false is about keys alone: the stream's leader lists a record of one of
// them and did not read it (bus.ErrUnreadableSubject), so the watch cannot tell when that record can be
// read again or is gone. The version moves with the next write of that record, and once the bucket's
// MaxAge has passed.
func (r *RecordRevisions) Revisions(keys []string) (version string, generation uint64, watched bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	select {
	case <-r.changed:
		r.detachLocked()
	default:
	}
	now := r.clock.Now()
	if !r.watched || now.Sub(r.ageMoved) < revisionsProbeEvery {
		return "", r.generation, false
	}
	if len(keys) == 0 {
		return "", r.generation, true
	}
	watched = true
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%d\n", r.created.UnixNano())
	for _, key := range slices.Sorted(slices.Values(keys)) {
		r.forgetKey(key, now)
		held := r.revisions[key]
		_, _ = io.WriteString(h, key)
		for _, spelling := range slices.Sorted(maps.Keys(held)) {
			_, _ = fmt.Fprintf(h, " %s=%d", spelling, held[spelling].revision)
			watched = watched && held[spelling].revision != 0
		}
		_, _ = io.WriteString(h, "\n")
	}
	return hex.EncodeToString(h.Sum(nil)), r.generation, watched
}

// Run watches the bucket until ctx ends, and watches it again after its connection changes, its
// watch ends, an attempt fails or the bucket's MaxAge grows, which keeps records the shorter MaxAge
// had the watch forget, waiting between failed attempts from a second up to 30 seconds. Each watch
// resumes after the last revision read where kvwatch.ResumeFrom allows it and no attempt since the
// last read in full found a gap that kvwatch.Lasting reports, and reads every record otherwise; it
// logs which at attach.
func (r *RecordRevisions) Run(ctx context.Context) {
	wait := revisionsFirstRetry
	for {
		changed := r.client.ConnectionChanged()
		err := r.watch(ctx, changed)
		r.testHooks.afterWatch(err)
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

var (
	errRevisionsNotConnected = errors.New("cistore: the NATS client is not connected")
	errRevisionsSilent       = fmt.Errorf("cistore: the watch of the CI records' revisions delivered nothing for %s before it caught up: %w",
		kvwatch.BackoffScanIdleTimeout, kvwatch.ErrScanTimedOut)
)

func (r *RecordRevisions) watch(ctx context.Context, changed <-chan struct{}) error {
	conn := r.client.Connection()
	if conn == nil || !conn.IsConnected() {
		return errRevisionsNotConnected
	}
	started := time.Now()
	opening, cancel := context.WithTimeout(ctx, bus.RequestTimeout)
	kv, err := bus.OpenKeyValue(opening, conn, r.client.JS(), bus.CIStateBucket)
	cancel()
	if err != nil {
		return fmt.Errorf("cistore: open the CI bucket %s: %w", bus.CIStateBucket, err)
	}
	state, err := kv.ReadStreamState(ctx)
	eventline.APIError("RecordRevisions.watch", "STREAM.INFO", err)
	if err != nil {
		return fmt.Errorf("cistore: read the CI record stream: %w", err)
	}
	r.mu.Lock()
	followed, through := r.followedLocked(), r.through
	from, gap := kvwatch.ResumeFrom(followed, state, through)
	if kvwatch.Lasting(gap) {
		r.resumable = false
	}
	r.mu.Unlock()
	options := []jetstream.WatchOpt{jetstream.MetaOnly()}
	if from > 0 {
		options = append(options, jetstream.ResumeFromRevision(from))
	}
	r.testHooks.beforeWatch(from)
	watching, stop := context.WithCancel(ctx)
	defer stop()
	watcher, err := kv.WatchKeys(watching, recordKeys, options...)
	if err != nil {
		return fmt.Errorf("cistore: watch the CI records' revisions: %w", err)
	}
	defer func() {
		eventline.APIError("RecordRevisions.watch", "CONSUMER.DELETE", watcher.Stop())
		go bus.DrainWatcher(watcher)
	}()
	defer r.detach()
	read, readThrough, marked, behind := map[string]revisionAt{}, uint64(0), false, false
	if from > 0 {
		readThrough = from - 1
	}
	forget := r.clock.NewTimer(revisionsForgetEvery)
	defer forget.Stop()
	probe := r.clock.NewTimer(revisionsProbeEvery)
	defer probe.Stop()
	silent := r.clock.NewTimer(kvwatch.BackoffScanIdleTimeout)
	defer silent.Stop()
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
			moved := r.watched && current.MaxAge != r.maxAge
			raised := moved && r.maxAge > 0 && (current.MaxAge == 0 || current.MaxAge > r.maxAge)
			if moved {
				r.ageMoved, r.maxAge = r.clock.Now(), current.MaxAge
			}
			if raised {
				r.resumable = false
			}
			r.mu.Unlock()
			if raised {
				return nil
			}
			probe.Reset(revisionsProbeEvery)
		case <-forget.C():
			r.forget(r.clock.Now())
			forget.Reset(revisionsForgetEvery)
		case <-silent.C():
			if len(watcher.Updates()) > 0 {
				continue
			}
			if _, err := kv.NextFromLeader(ctx, recordKeys, readThrough+1); !errors.Is(err, nats.ErrKeyNotFound) {
				return errors.Join(errRevisionsSilent, err)
			}
			if from > 0 {
				r.mu.Lock()
				r.resumable = false
				r.mu.Unlock()
				return errRevisionsSilent
			}
			unread, err := r.readLeftOut(ctx, kv, read, state.LastSeq)
			if err != nil {
				return err
			}
			if unread == 0 {
				return errRevisionsSilent
			}
			r.attachRead(read, state, changed, false, state.LastSeq)
			return nil
		case entry, open := <-watcher.Updates():
			if !open {
				return nil
			}
			if read == nil {
				if entry != nil {
					r.mu.Lock()
					if r.watched {
						r.see(entry)
					}
					r.mu.Unlock()
				}
				continue
			}
			silent.Reset(kvwatch.BackoffScanIdleTimeout)
			if entry != nil {
				see(read, entry)
				readThrough, behind = max(readThrough, entry.Revision()), entry.Delta() > 0
			} else {
				marked = true
			}
			if !marked || behind {
				continue
			}
			silent.Stop()
			r.testHooks.beforeAttach()
			if from == 0 {
				if _, err := r.readLeftOut(ctx, kv, read, max(readThrough, state.LastSeq)); err != nil {
					return err
				}
			}
			current, err := sameStream(ctx, kv, state)
			if err != nil {
				return err
			}
			if from > 0 {
				if _, late := kvwatch.ResumeFrom(followed, current, through); late != "" {
					r.mu.Lock()
					r.resumable = false
					r.mu.Unlock()
					slog.Info("cistore: the CI record revision watch reads every record again; the stream changed while it resumed",
						"from", from, "gap", late)
					return nil
				}
			}
			r.attachRead(read, current, changed, from > 0, readThrough)
			attached := []any{"records", len(read), "elapsed_ms", time.Since(started).Milliseconds()}
			if from > 0 {
				slog.Info("cistore: the CI record revision watch resumed", append(attached, "from", from)...)
			} else {
				slog.Info("cistore: the CI record revision watch read every record", append(attached, "gap", gap)...)
			}
			read = nil
		}
	}
}

func (r *RecordRevisions) readLeftOut(ctx context.Context, kv bus.KeyValue, read map[string]revisionAt, through uint64) (unread int, err error) {
	listed, err := kv.StoredKeys(ctx, recordKeys, through)
	if err != nil {
		return 0, fmt.Errorf("cistore: %w", err)
	}
	for _, key := range listed {
		if _, came := read[key]; came {
			continue
		}
		entry, err := kv.GetListedFromLeader(ctx, key)
		switch {
		case err == nil:
			read[key] = revisionAt{revision: entry.Revision(), put: entry.Created()}
			continue
		case errors.Is(err, nats.ErrKeyNotFound):
			continue
		case !errors.Is(err, bus.ErrUnreadableSubject):
			return 0, fmt.Errorf("cistore: read the CI record %s from the bucket's leader: %w", key, err)
		}
		unread++
		read[key] = revisionAt{put: r.clock.Now()}
		r.mu.Lock()
		held, known := r.revisions[strings.ToLower(key)][key]
		r.mu.Unlock()
		if !known || held.revision != 0 {
			slog.Warn("cistore: the CI record revision watch goes on without a record that the bucket's leader lists and cannot read", "bucket", kv.Bucket(), "key", key)
		}
	}
	return unread, nil
}

func sameStream(ctx context.Context, kv bus.KeyValue, began bus.StreamState) (bus.StreamState, error) {
	current, err := kv.ReadStreamState(ctx)
	eventline.APIError("sameStream", "STREAM.INFO", err)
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

func (r *RecordRevisions) attachRead(read map[string]revisionAt, state bus.StreamState, changed <-chan struct{}, resumed bool, through uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.generation++
	if !resumed || r.revisions == nil {
		r.revisions = make(map[string]map[string]revisionAt, len(read))
	}
	for key, at := range read {
		folded := strings.ToLower(key)
		held := r.revisions[folded]
		if held == nil {
			held = map[string]revisionAt{}
			r.revisions[folded] = held
		}
		if at.revision > held[key].revision || at.revision == 0 {
			held[key] = at
		}
	}
	for folded, held := range r.revisions {
		for key, at := range held {
			if at.revision != 0 && at.revision < state.FirstSeq {
				delete(held, key)
			}
		}
		if len(held) == 0 {
			delete(r.revisions, folded)
		}
	}
	if r.ageKnown && state.MaxAge != r.maxAge {
		r.ageMoved = r.clock.Now()
	}
	r.created, r.maxAge, r.ageKnown, r.changed, r.watched = state.Created, state.MaxAge, true, changed, true
	r.through, r.resumable = through, true
}

func (r *RecordRevisions) followedLocked() bus.StreamState {
	if !r.resumable {
		return bus.StreamState{}
	}
	return bus.StreamState{Created: r.created, MaxAge: r.maxAge}
}

func (r *RecordRevisions) detach() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.detachLocked()
}

func (r *RecordRevisions) detachLocked() {
	r.watched, r.changed = false, nil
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
	r.through = max(r.through, entry.Revision())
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

func pastMaxAge(put time.Time, maxAge time.Duration, now time.Time) bool {
	return maxAge > 0 && !put.Add(maxAge).After(now)
}
