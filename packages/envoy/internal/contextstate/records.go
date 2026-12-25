package contextstate

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
)

// Record is one record of a context's head subject as a reader read it. Current is false for a
// record stored through an epoch before the bucket's latest restore: that restore reuses revisions,
// so such a record's source revision says nothing about a revision written since.
type Record struct {
	listenerwire.CatchupResolutionRecord
	Current bool
}

// RecordReader reads records forward in stream order.
type RecordReader interface {
	// Next is the first record at or after sequence from; found is false when none is held there.
	Next(from uint64) (record Record, found bool, err error)
}

// Records reads a context's head subject forward, with the stored time the fourth row weighs its
// records by. The resolver asks it only for what the rows it reaches need, so the cost of a
// resolution does not grow with the subject's records.
type Records interface {
	RecordReader
	// FirstRecordTime is the server-stored time of the record at Evidence.FirstSeq, nil where none
	// is held there.
	FirstRecordTime() (*time.Time, error)
}

var errRecordsUnread = errors.New("the head subject's records were not read whole")

// RecordsOf reads ev's own records, the head subject as a reader that read it whole holds it. The
// wire evidence names no epoch, so each record is current, and evidence whose records were not
// read whole fails every record read.
func RecordsOf(ev Evidence) Records {
	return recordSlice{records: ev.Records, read: ev.RecordsRead, first: ev.FirstRecordTime}
}

type recordSlice struct {
	records []listenerwire.CatchupResolutionRecord
	read    bool
	first   *time.Time
}

func (s recordSlice) Next(from uint64) (Record, bool, error) {
	if !s.read {
		return Record{}, false, errRecordsUnread
	}
	i, _ := slices.BinarySearchFunc(s.records, from, func(r listenerwire.CatchupResolutionRecord, seq uint64) int {
		return cmp.Compare(r.Seq, seq)
	})
	if i == len(s.records) {
		return Record{}, false, nil
	}
	return Record{CatchupResolutionRecord: s.records[i], Current: true}, true, nil
}

func (s recordSlice) FirstRecordTime() (*time.Time, error) {
	return s.first, nil
}

// past reports whether r shows that the record of revision is no longer retained when no record
// before r was it: the source stores an epoch's records in the bucket's order, so a later revision
// of the same epoch comes after it.
func past(r Record, revision uint64) bool {
	return r.Current && r.Revision > revision
}

// SourceFirst is the source revision of the first record of a current epoch that source, the
// bucket's records in ENVOY_NOTIFICATIONS, holds at or after from, 0 for none. A restore of the
// bucket reuses revisions, so a record of an earlier epoch tells nothing of a revision written since
// and is passed over.
func SourceFirst(source RecordReader, from uint64) (uint64, error) {
	r, found, err := scan(source, from, func(r Record) bool { return r.Current })
	if err != nil || !found {
		return 0, err
	}
	return r.Revision, nil
}

// scan reads records forward from from until stop takes one; found is false when the subject ends
// first. A record that does not decode may be the one stop wants, so it fails the scan.
func scan(records RecordReader, from uint64, stop func(Record) bool) (Record, bool, error) {
	for {
		r, found, err := records.Next(from)
		if err != nil || !found {
			return Record{}, false, err
		}
		if r.Corrupt {
			return Record{}, false, fmt.Errorf("the record %d does not decode", r.Seq)
		}
		if stop(r) {
			return r, true, nil
		}
		from = r.Seq + 1
	}
}
