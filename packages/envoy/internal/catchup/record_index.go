package catchup

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/sjawhar/envoy/internal/bus"
)

// The index's bounds. An evicted subject costs one leader read for each of its retained records at
// its next search, which is what every search cost before the index.
const (
	recordIndexSubjects = 1024
	recordIndexEntries  = 1 << 18
)

// recordIndex keeps the sequence of each change's records on each head subject this replica has
// searched. Every change must look for its own id among the subject's retained records, and a
// search from the first sequence would make each later change read every earlier record again.
// A sequence stays valid only while ENVOY_NOTIFICATIONS keeps the same identity and the record.
type recordIndex struct {
	mu       sync.Mutex
	identity string
	used     uint64
	entries  int
	subjects map[string]*subjectRecords
}

type subjectRecords struct {
	mu      sync.Mutex
	used    uint64
	entries int
	scanned uint64
	floor   uint64
	changes map[string][]uint64
}

func newRecordIndex() *recordIndex {
	return &recordIndex{subjects: map[string]*subjectRecords{}}
}

func (x *recordIndex) subject(identity, subject string) *subjectRecords {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.identity != identity {
		x.identity, x.entries = identity, 0
		x.subjects = map[string]*subjectRecords{}
	}
	x.used++
	records := x.subjects[subject]
	if records == nil {
		if len(x.subjects) == recordIndexSubjects {
			x.evictOldest(nil)
		}
		records = &subjectRecords{changes: map[string][]uint64{}}
		x.subjects[subject] = records
	}
	records.used = x.used
	return records
}

// resize records that records now holds entries sequences, and evicts other subjects, the least
// recently searched first, while the index holds more than recordIndexEntries.
func (x *recordIndex) resize(subject string, records *subjectRecords, entries int) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.subjects[subject] != records {
		return
	}
	x.entries += entries - records.entries
	records.entries = entries
	for x.entries > recordIndexEntries && len(x.subjects) > 1 {
		x.evictOldest(records)
	}
}

func (x *recordIndex) evictOldest(keep *subjectRecords) {
	var oldest string
	var found *subjectRecords
	for name, candidate := range x.subjects {
		if candidate != keep && (found == nil || candidate.used < found.used) {
			oldest, found = name, candidate
		}
	}
	if found != nil {
		x.entries -= found.entries
		delete(x.subjects, oldest)
	}
}

func (x *recordIndex) drop(subject string, records *subjectRecords) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.subjects[subject] == records {
		x.entries -= records.entries
		delete(x.subjects, subject)
	}
}

// prepare drops what the stream no longer holds: every record below first, and the whole subject
// when the stream's last sequence is below the last record read, as after a restore to an earlier
// sequence under the same identity.
func (r *subjectRecords) prepare(first, last uint64) {
	if r.scanned > last {
		r.scanned, r.floor = 0, 0
		r.changes = map[string][]uint64{}
	}
	if first <= r.floor {
		return
	}
	for change, seqs := range r.changes {
		kept := seqs[:0]
		for _, seq := range seqs {
			if seq >= first {
				kept = append(kept, seq)
			}
		}
		if len(kept) == 0 {
			delete(r.changes, change)
		} else {
			r.changes[change] = kept
		}
	}
	r.floor = first
}

func (r *subjectRecords) count() int {
	n := 0
	for _, seqs := range r.changes {
		n += len(seqs)
	}
	return n
}

// indexRecords adds the records of subject stored after the last one this replica read. A record
// that does not decode stops the read there, so the records before it can still be found.
func (s *Service) indexRecords(ctx context.Context, conn *bus.Client, subject string, records *subjectRecords, apiPrefix string) error {
	for {
		from := records.scanned + 1
		msg, err := conn.NextBySubject(ctx, bus.Stream, subject, from)
		if errors.Is(err, bus.ErrNoMessage) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read the records of %s from %d: %w", subject, from, err)
		}
		r, ok, err := headRecordOf(msg, apiPrefix)
		if err != nil {
			return err
		}
		if ok && r.change() != "" {
			records.changes[r.change()] = append(records.changes[r.change()], msg.Sequence)
		}
		records.scanned = msg.Sequence
	}
}
