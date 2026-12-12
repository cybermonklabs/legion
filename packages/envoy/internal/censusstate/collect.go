package censusstate

import (
	"context"
	"log/slog"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvchunk"
)

// collectChunks deletes every chunk of the bucket that no record of the copy names and that the
// chunk copy took longer ago than kvchunk.Grace (kvchunk.Chunks.Unnamed), and reports how many it
// deleted: the chunks a floor commit that stopped part way, failed or lost its answer left behind,
// which no commit deletes. It judges nothing while the bucket is not open, nor in a pass
// kvchunk.CollectionReady skips: a copy that does not follow the bucket, or whose current read has
// not applied the bucket stream's last sequence read at the pass's start, so a stale, lagging or
// incomplete copy deletes nothing. The generations its records name, the unnamed chunks and the
// handle the deletes go through are all read under the one cache lock, so they are one copy's of
// one incarnation. Each delete waits no longer than ctx. The cache, not the bucket stream's leader,
// decides these deletes, which internal/bus/kv_leader_read.go names among the deletes a copy
// decides, with why each is safe.
func (s *Store) collectChunks(ctx context.Context) (int, error) {
	w := s.watch()
	if w == nil {
		return 0, nil
	}
	if ready, err := kvchunk.CollectionReady(ctx, w, s.chunkBarrierWait, s.logger()); !ready {
		return 0, err
	}
	cutoff := s.now().Add(-kvchunk.Grace)
	s.mu.RLock()
	named := map[string]bool{}
	for _, r := range s.records.All() {
		if r.layout.Chunked() {
			named[r.layout.Generation] = true
		}
	}
	unnamed := s.chunks.Unnamed(func(generation string) bool { return named[generation] }, cutoff)
	kv, _ := w.Handle()
	s.mu.RUnlock()
	return kvchunk.Collect(ctx, kv, unnamed, nil)
}

// purgeChunkMarkers purges from the bucket each chunk key's marker that the watcher was first
// delivered more than kvchunk.MarkerGrace ago (kvchunk.Markers.Due, kvchunk.PurgeMarkers), and
// reports how many it purged. Every deleted chunk leaves one marker on a key nothing writes again,
// and the bucket has no maximum age, so without this pass each chunked floor commit would leave
// its replaced chunks' markers in the bucket for good. Only chunk keys in the shape a write of this
// build makes are ever markers here, so a record's own key is never purged, and each purge is
// filtered to its one chunk subject (kvchunk.PurgeMarkers refuses any other key). The markers and
// the handle are read under the one cache lock, so a purge goes to the incarnation whose watcher
// delivered them (a read of a recreated bucket drops the old one's: cache.BeginRead).
//
// A pass that failed - a NATS user whose grant does not hold the bucket's purge refuses every one -
// keeps every marker it did not purge for the next pass, however long ago it was delivered, since
// nothing else ever removes it from this bucket, and logs one WARN until a pass purges again.
func (s *Store) purgeChunkMarkers(ctx context.Context) (int, error) {
	w := s.watch()
	if w == nil {
		return 0, nil
	}
	s.mu.RLock()
	due := s.markers.Due(s.now().Add(-kvchunk.MarkerGrace))
	markers := s.markers
	kv, _ := w.Handle()
	s.mu.RUnlock()
	purged, err := kvchunk.PurgeMarkers(ctx, kv, due)
	s.mu.Lock()
	markers.Forget(due[:purged])
	s.mu.Unlock()
	if err != nil {
		if !s.markerPurgeFailed.Swap(true) {
			s.logger().Warn("the census store could not purge the markers of its deleted chunks; it keeps them for its next pass",
				slog.String("bucket", bus.CensusBucket), slog.Int("markers_purged", purged), slog.Int("markers_due", len(due)),
				slog.String("error", err.Error()))
		}
		return purged, err
	}
	if purged > 0 {
		s.markerPurgeFailed.Store(false)
	}
	return purged, nil
}
