package censusstate

import (
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

// row is a record as the copy keeps it: the record the key holds, decoded, the revision it was
// stored at, the layout it is stored in (internal/kvchunk) and the epoch of the bucket incarnation
// it was read from, the watcher's read under way when it was delivered or the handle a write it
// made through. Only one of frontier and floor is set, the one of its key.
type row struct {
	epoch    uint64
	revision uint64
	frontier *Frontier
	floor    *Floor
	layout   kvchunk.Layout
}

// decodeLocked is the copy's decode (kvwatch.Rows), called under mu: FrontierKey's record decoded
// whole, FloorKey's joined from the chunks the watcher delivered before it (kvchunk.Chunks.Join)
// and decoded, each bound to the read under way's epoch. A value that is no record of its key's
// format (ErrMalformed, ErrUnsupportedVersion, kvchunk.ErrDamaged) is an error, so the copy keeps
// nothing for the key and evicts what it held: the snapshot then serves none of it, never a zero.
// A key of neither record is kept by nothing and is no error.
func (s *Store) decodeLocked(entry kvwatch.Entry) (row, bool, error) {
	switch entry.Key {
	case FrontierKey:
		f, err := decodeFrontier(entry.Value)
		if err != nil {
			return row{}, false, err
		}
		return row{epoch: s.readEpoch, revision: entry.Revision, frontier: &f}, true, nil
	case FloorKey:
		record, layout, err := s.chunks.Join(entry.Value)
		if err != nil {
			return row{}, false, err
		}
		f, err := decodeFloor(record)
		if err != nil {
			return row{}, false, err
		}
		return row{epoch: s.readEpoch, revision: entry.Revision, floor: &f, layout: layout}, true, nil
	}
	return row{}, false, nil
}

// cache is the store as the cache its watcher feeds (kvwatch.Cache): one watcher and one lock for
// the records, their chunks and the chunks' markers. The hooks are its own type's, so nothing but
// the watcher calls them.
type cache struct{ s *Store }

// BeginRead starts a read of the bucket in the copy of the records and the copy of the chunks
// (kvwatch.Copy.BeginRead), and binds every record the read delivers to its epoch. A read of a
// recreated bucket drops the markers of the old one, whose subjects the new bucket's stream does
// not hold: the read delivers each marker the new stream holds, which takes it again. The snapshot
// published from here on holds only records of the read's epoch, so a record the copy keeps from
// the old incarnation until the read's sweep is served from none.
func (c cache) BeginRead(read kvwatch.Read) {
	s := c.s
	s.mu.Lock()
	defer s.mu.Unlock()
	s.records.BeginRead(read)
	s.chunks.BeginRead(read)
	if read.Recreated {
		s.markers = kvchunk.NewMarkers()
	}
	s.readEpoch, s.readStream = read.Epoch, read.Stream
	s.publishLocked()
}

// Apply takes one record the read delivered: a chunk into the copy of the chunks, and its marker,
// when the record is one, into the markers the marker pass purges (purgeChunkMarkers); anything else
// into the copy of the records, which joins a checkpoint's manifest from the chunks delivered
// before it (decodeLocked). It logs a value it could not read, which removed the key's record.
func (c cache) Apply(entry kvwatch.Entry, _ kvwatch.Read) {
	s := c.s
	if hold := BeforeFloorHeard; hold != nil && entry.Key == FloorKey {
		hold(entry.Revision)
	}
	s.mu.Lock()
	var unreadable error
	if kvchunk.IsChunkKey(entry.Key) {
		_ = s.chunks.Delivered(entry)
		s.markers.Delivered(entry, s.now())
	} else {
		unreadable = s.records.Delivered(entry)
		s.publishLocked()
	}
	s.mu.Unlock()
	if unreadable != nil {
		s.logger().Warn("the census store serves no record of a key whose value it cannot read",
			slog.String("key", entry.Key), slog.Uint64("revision", entry.Revision), slog.String("error", unreadable.Error()))
	}
}

// BeforeFloorHeard, when not nil, is called on the watcher's goroutine with the revision of each
// record of FloorKey the watcher delivers, before the copy takes it; nil, as everywhere but the
// listener's observation build, calls nothing. A call that waits keeps the store serving the
// checkpoint it took before, so a test holds one listener at an older floor epoch than another. It
// is called before mu is taken, so the store's own commits and every reader go on while it waits.
var BeforeFloorHeard func(revision uint64)

// CompleteRead removes every record and chunk the read found no evidence of: the bucket no longer
// holds that key.
func (c cache) CompleteRead(kvwatch.Read) {
	s := c.s
	s.mu.Lock()
	defer s.mu.Unlock()
	s.records.CompleteRead()
	s.chunks.CompleteRead()
	s.publishLocked()
}

// Snapshot is the store's committed records as one read of its copy found them: the census record
// and the floor checkpoint of one bucket incarnation, Epoch as the store's watcher counts the
// incarnations it has read and Bucket the creation time of that incarnation's stream. A nil
// record is a key that incarnation holds no record of this build's format for. A Snapshot is never
// changed once published, and shares its records' slices with the store, so it is only read.
type Snapshot struct {
	Epoch    uint64
	Bucket   time.Time
	Frontier *CommittedFrontier
	Floor    *CommittedFloor
}

// CommittedFrontier is the census record a snapshot holds, with the revision it is stored at.
type CommittedFrontier struct {
	Frontier
	Revision uint64
}

// CommittedFloor is the floor checkpoint a snapshot holds, with the revision its head is stored at.
type CommittedFloor struct {
	Floor
	Revision uint64
}

// publishLocked replaces the published snapshot with the copy's records of the read under way's
// epoch, under mu.
func (s *Store) publishLocked() {
	snapshot := &Snapshot{Epoch: s.readEpoch, Bucket: s.readStream}
	if r, ok := s.records.Get(FrontierKey); ok && r.epoch == s.readEpoch && r.frontier != nil {
		snapshot.Frontier = &CommittedFrontier{Frontier: *r.frontier, Revision: r.revision}
	}
	if r, ok := s.records.Get(FloorKey); ok && r.epoch == s.readEpoch && r.floor != nil {
		snapshot.Floor = &CommittedFloor{Floor: *r.floor, Revision: r.revision}
	}
	s.published.Store(snapshot)
}

// Snapshot is the store's latest published snapshot, and whether it may be served: only while its
// watcher follows the bucket (kvwatch.Watcher.Following), a read of it having completed since it
// last stopped following, and only for the incarnation the watcher reads now and no read or write
// of the store found gone. A copy that stopped following - a disconnect, a bucket deleted or
// recreated under the watcher, a move that failed - serves nothing until a read completes again,
// so no record of an incarnation it no longer watches is served as the current one, and no zero is
// served for an incarnation it has not read; a stopped store (StopWatch) serves nothing either. It
// reads the published pointer and the watcher's state, sends nothing and waits on no request, so a
// scrape may call it.
func (s *Store) Snapshot() (Snapshot, bool) {
	w := s.watch()
	if w == nil || s.isStopped() {
		return Snapshot{}, false
	}
	snapshot := s.published.Load()
	if snapshot == nil {
		return Snapshot{}, false
	}
	// The epoch read on both sides of Following, and unchanged, says the following read belongs
	// to that epoch: the epoch only rises.
	before := w.Epoch()
	following := w.Following()
	after := w.Epoch()
	if !following || before != after || before != snapshot.Epoch || snapshot.Epoch < s.validFrom.Load() {
		return Snapshot{}, false
	}
	return *snapshot, true
}

// put takes a record this store wrote at revision through a handle of epoch into the copy
// (kvwatch.Copy.Put), so the writer serves its own commit before its watcher delivers it, and
// republishes. A write through a handle of an earlier epoch reaches nothing.
func (s *Store) put(w *kvwatch.Watcher, epoch uint64, key string, r row) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.records.Put(w, epoch, key, r, r.revision) == kvwatch.Applied {
		s.publishLocked()
	}
}
