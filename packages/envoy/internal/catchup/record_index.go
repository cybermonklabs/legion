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

// subjectRecords is one head subject's part of the index: the sequences of each change's records,
// through scanned, and last, the last record the scan read where held, whose revision the next
// record's back-pointer must name.
type subjectRecords struct {
	mu      sync.Mutex
	used    uint64
	entries int
	scanned uint64
	floor   uint64
	changes map[string][]uint64
	last    headRecord
	held    bool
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
// sequence under the same identity. A last record read below first is dropped too, so the next
// record read, whose head before it may have aged out with it, is checked against none, only for a
// back-pointer of its own (followsRecord).
func (r *subjectRecords) prepare(first, last uint64) {
	if r.scanned > last {
		r.scanned, r.floor, r.held = 0, 0, false
		r.changes = map[string][]uint64{}
	}
	if r.held && r.last.seq < first {
		r.held = false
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

// add indexes record under the change it names, and keeps it as the last record read.
func (r *subjectRecords) add(record headRecord) {
	if record.change() != "" {
		r.changes[record.change()] = append(r.changes[record.change()], record.seq)
	}
	r.last, r.held = record, true
}

// indexRecords adds the records of subject stored after the last one this replica read. A record
// that does not decode stops the read there, so the records before it can still be found. The last
// message bounds an empty answer; a miss cannot hide an unindexed record at or below that bound. A
// record whose back-pointer does not name the record read before it, or that names none where no
// record before it was read (followsRecord), makes the subject read again (readPassedOver), and a
// read again that finds no record it passed over stops the read there.
func (s *Service) indexRecords(ctx context.Context, conn *bus.Client, h head, subject string, records *subjectRecords, apiPrefix string) error {
	last, err := conn.LastBySubject(ctx, bus.Stream, subject)
	if err != nil && !errors.Is(err, bus.ErrNoMessage) {
		return fmt.Errorf("read the last message of %s before indexing: %w", subject, err)
	}
	for {
		from := records.scanned + 1
		msg, err := s.nextStored(ctx, conn, bus.Stream, subject, from, ReadMissHead)
		if errors.Is(err, bus.ErrNoMessage) {
			if from <= last.Sequence {
				return fmt.Errorf("the index scan of %s read no message from %d below its known last message %d: %w", subject, from, last.Sequence, err)
			}
			return s.indexEnd(ctx, conn, h, subject, last.Sequence)
		}
		if err != nil {
			return fmt.Errorf("read the records of %s from %d: %w", subject, from, err)
		}
		r, ok, err := headRecordOf(msg, apiPrefix)
		if err != nil {
			return err
		}
		prev := records.last
		if !records.held {
			prev = headRecord{seq: records.scanned}
		}
		if ok && !followsRecord(prev, records.held, r) {
			passed, err := s.readPassedOver(ctx, conn, subject, apiPrefix, prev, r)
			if err != nil {
				return err
			}
			for _, record := range passed {
				records.add(record)
			}
		}
		if ok {
			records.add(r)
		}
		records.scanned = msg.Sequence
	}
}

// indexEnd ends a scan of subject at a read that found no message after its last one. Where last,
// the subject's last message as LastBySubject read it before the scan, is not 0, the scan has read
// every message up to it, so the index is complete to that bound: a load error never answers an
// older last message, since nats-server v2.15.4 answers every load error of a message get "no
// message found" (server/jetstream_api.go:4062-4063). Where last is 0, that read may itself have
// been a load error, so the end stands only on the subject index at source progress
// (headRecords.proveEnd); a head with no value and no landing anchor proves nothing, and each
// search of one answers a refusal and writes nothing.
func (s *Service) indexEnd(ctx context.Context, conn *bus.Client, h head, subject string, last uint64) error {
	if last != 0 {
		return nil
	}
	if h.anchor.seq == 0 && h.value == nil {
		return nil
	}
	epoch, err := s.currentHeadEpoch(ctx, conn)
	if err != nil {
		return err
	}
	anchor := h.anchor
	if anchor.seq == 0 {
		if _, anchor, err = epoch.lastSourced(ctx, conn); err != nil {
			return err
		}
	}
	if _, err := s.unchangedEpoch(ctx, ctx, conn, epoch, landing{}); err != nil {
		return err
	}
	again, err := s.readHead(ctx, conn, h.sid, h.cid)
	if err != nil {
		return err
	}
	if again.revision != h.revision {
		return errHeadMoved
	}
	evidence := headRecords{s: s, ctx: ctx, conn: conn, subject: subject, epoch: epoch, anchor: anchor}
	return evidence.proveEnd()
}
