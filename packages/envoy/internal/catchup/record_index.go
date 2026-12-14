package catchup

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/sjawhar/envoy/internal/bus"
)

// recordIndexSubjects bounds the head subjects a replica indexes. A subject evicted from the index
// costs one read of its retained records at its next search.
const recordIndexSubjects = 1024

// recordIndex keeps the sequence of each change's records on each head subject this replica has
// searched. Every change must look for its own id among the subject's retained records, and a
// search from the first sequence would make each later change read every earlier record again.
// A sequence stays valid only while ENVOY_NOTIFICATIONS keeps the same identity and the record.
type recordIndex struct {
	mu       sync.Mutex
	identity string
	used     uint64
	subjects map[string]*subjectRecords
}

type subjectRecords struct {
	mu      sync.Mutex
	used    uint64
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
		x.identity = identity
		x.subjects = map[string]*subjectRecords{}
	}
	x.used++
	records := x.subjects[subject]
	if records == nil {
		if len(x.subjects) == recordIndexSubjects {
			var oldest string
			var used uint64
			for name, candidate := range x.subjects {
				if oldest == "" || candidate.used < used {
					oldest, used = name, candidate.used
				}
			}
			delete(x.subjects, oldest)
		}
		records = &subjectRecords{changes: map[string][]uint64{}}
		x.subjects[subject] = records
	}
	records.used = x.used
	return records
}

func (x *recordIndex) drop(subject string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	delete(x.subjects, subject)
}

func (r *subjectRecords) prune(first uint64) {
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

// indexRecords adds the records of subject stored after the last one this replica read.
func (s *Service) indexRecords(ctx context.Context, subject string, records *subjectRecords) error {
	for {
		from := records.scanned + 1
		msg, err := s.store.NextBySubject(ctx, bus.Stream, subject, from)
		if errors.Is(err, bus.ErrNoMessage) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read the records of %s from %d: %w", subject, from, err)
		}
		r, ok, err := headRecordOf(msg)
		if err != nil {
			return err
		}
		if ok && r.change() != "" {
			records.changes[r.change()] = append(records.changes[r.change()], msg.Sequence)
		}
		records.scanned = msg.Sequence
	}
}
