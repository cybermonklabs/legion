package cistore

import (
	"bytes"
	"sync"
	"time"
	"unicode/utf8"
)

// writtenKeep is how many heads' last writes a store keeps (writtenRecords). A write of a head's
// record is mostly followed by more writes of the same head, as each of its runs is delivered. Plain
// records are at most maxRecordBytes, so the store keeps a few MiB of them. A packed record is kept
// with its runs unpacked, at most maxUnpackedRunBytes of JSON: eight at that bound take about 50 MiB.
const writtenKeep = 8

// sealedState is a state that a write encoded, with what the write read of it.
type sealedState struct {
	State
	evidence recordEvidence
	read     runsRead
}

// writtenRecord is the record this store's own write last put under a key: the revision the put
// returned, zero until its answer comes, the bytes it put, and the state it encoded them from.
type writtenRecord struct {
	revision uint64
	buf      []byte
	state    *State
	evidence recordEvidence
	row      cachedRecord
	hasRow   bool
}

// writtenRecords keeps, for the few heads this store wrote last, the record its write put. The
// next write of a head reads the head's record from the bucket as before, and where the bucket
// still holds the same revision with the same bytes, it takes the state the bytes were encoded
// from in place of decoding them, and the store's copy takes the row it reads from them. A record
// is at most maxRecordBytes and both decodes read it whole, so a head written once for each of its
// runs decoded a record at its bound twice for every run.
//
// The state is the one decoding the bytes gives: the store encodes every field of State but the
// ones a reader sets (ExpiresAt, LastExpiresAt, MultiKey, HeadRecords), which it clears, and
// applies decodeWire's rule of the settled count (settledCount); State.encode applies its rule of the
// packed run list. encoding/json replaces each invalid UTF-8 byte of a string with U+FFFD, so bytes
// that hold U+FFFD may decode to a state with strings other than the ones encoded, and such a record
// is not kept, nor is one whose packed run list holds it (State.encode).
type writtenRecords struct {
	mu   sync.Mutex
	keys map[string]*writtenRecord
	fifo []string
}

// checkWritten, where set, is handed each state a write takes from writtenRecords in place of
// decoding the bytes, and each row the store's copy takes, with the decode it saves. The package's
// tests set it to fail on any difference; it is nil in a build that runs no such check.
var checkWritten func(key string, taken any, decode func() (any, error))

var utf8Replacement = []byte(string(utf8.RuneError))

// keep keeps the record that a write of key is about to put. The store's copy can be handed that
// record before the put's answer comes, and takes its row from here. sealed is nil where the store may
// not keep it.
func (w *writtenRecords) keep(key string, buf []byte, sealed *sealedState, verdictApp string) *writtenRecord {
	if sealed == nil || bytes.Contains(buf, utf8Replacement) {
		w.forget(key)
		return nil
	}
	st := sealed.State
	st.ExpiresAt, st.LastExpiresAt, st.MultiKey, st.HeadRecords = time.Time{}, time.Time{}, false, nil
	st.settledCount(false)
	record := &writtenRecord{buf: buf, state: &st, evidence: sealed.evidence}
	if key == Key(st.Owner, st.Repo, st.Number, st.SHA) {
		record.row, record.hasRow = rowFrom(st, sealed.read, 0, verdictApp), true
		if record.row.Claim != nil {
			claim := *record.row.Claim
			record.row.Claim = &claim
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.keys == nil {
		w.keys = map[string]*writtenRecord{}
	}
	if _, held := w.keys[key]; !held {
		if len(w.fifo) == writtenKeep {
			delete(w.keys, w.fifo[0])
			w.fifo = w.fifo[1:]
		}
		w.fifo = append(w.fifo, key)
	}
	w.keys[key] = record
	return record
}

// landed gives the next write of key the state of record, which the put answered at revision.
func (w *writtenRecords) landed(key string, record *writtenRecord, revision uint64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if record != nil && w.keys[key] == record {
		record.revision = revision
	}
}

func (w *writtenRecords) forget(key string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.keys[key] != nil {
		w.keys[key] = &writtenRecord{}
	}
}

// take answers the state the store's last write of key encoded value from, and its evidence, where that
// write put value at revision and no write has taken the state since. The write that takes it owns it.
func (w *writtenRecords) take(key string, revision uint64, value []byte) (State, recordEvidence, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	record := w.keys[key]
	if record == nil || record.state == nil || record.revision != revision || !bytes.Equal(record.buf, value) {
		return State{}, recordEvidence{}, false
	}
	st := *record.state
	record.state = nil
	return st, record.evidence, true
}

// rowOf answers the row the store's copy reads from value at revision, where the store's last write of
// key put value or is putting it now.
func (w *writtenRecords) rowOf(key string, revision uint64, value []byte) (cachedRecord, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	record := w.keys[key]
	if record == nil || !record.hasRow || !bytes.Equal(record.buf, value) {
		return cachedRecord{}, false
	}
	row := record.row
	row.Revision = revision
	if row.Claim != nil {
		claim := *row.Claim
		row.Claim = &claim
	}
	return row, true
}
