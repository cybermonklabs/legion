package cistore

import (
	"context"
	"fmt"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

// recordKeys is the watch filter of every head's record: a record key has Key's four tokens, and
// a request key five (isRequestKey), so it takes no request. A retired head record has four too,
// and decodeState drops it.
const recordKeys = "*.*.*.*"

// MarksWait bounds one read of the bucket's webhook marks (Writer.ReadMarks), all of its requests
// together.
const MarksWait = 30 * time.Second

// Marks is what a read of the bucket's records says of the webhook marks they hold
// (Writer.ReadMarks).
type Marks struct {
	// Newest is the newest time a listener's webhook wrote the mark of a record the read found
	// (markTime), and the zero time where none of them holds a mark.
	Newest time.Time
	// Revision is the bucket's newest revision the read reached, past which the next read goes on,
	// and zero for a bucket that holds nothing.
	Revision uint64
}

// ReadMarks reads the webhook marks of the records the bucket changed past revision after, or,
// with after zero or past the bucket's newest revision (a bucket deleted and made again numbers its
// revisions from 1), of every record it changed since since. A reader that keeps each answer's
// Revision and asks for the changes past it reads each write of the bucket once, so it knows the
// newest mark the bucket holds with no cache of the records.
//
// Each record keeps the time of its mark, whoever wrote it last (State.WebhookAt), and is written
// no earlier than its mark, so a record last written before since holds no mark newer than since:
// the read since a time is one watch of every record's metadata alone, each key's newest revision
// and when it was written, and one watch of the records from the first revision written since
// then. The read past a revision is one watch from the revision after it, and none where the
// bucket holds nothing newer. Both begin with one read of the bucket's stream (ReadStreamState).
// A value that does not decode as a record holds no mark ReadMarks can read, and is passed over.
// ctx and MarksWait bound the whole read.
func (w *Writer) ReadMarks(ctx context.Context, since time.Time, after uint64) (Marks, error) {
	ctx, cancel := context.WithTimeout(ctx, MarksWait)
	defer cancel()
	kv := w.store.kv()
	stream, err := kv.ReadStreamState(ctx)
	if err != nil {
		return Marks{}, err
	}
	marks := Marks{Revision: stream.LastSeq}
	if after > stream.LastSeq {
		after = 0
	}
	if stream.LastSeq == 0 || after == stream.LastSeq {
		return marks, nil
	}
	from := after + 1
	if after == 0 {
		from = 0
		err := watchRecords(ctx, kv, func(entry jetstream.KeyValueEntry) {
			marks.Revision = max(marks.Revision, entry.Revision())
			if !entry.Created().Before(since) && (from == 0 || entry.Revision() < from) {
				from = entry.Revision()
			}
		}, jetstream.MetaOnly())
		if err != nil || from == 0 {
			return marks, err
		}
	}
	err = watchRecords(ctx, kv, func(entry jetstream.KeyValueEntry) {
		marks.Revision = max(marks.Revision, entry.Revision())
		st, ok, err := decodeState(kvwatch.Entry{Key: entry.Key(), Value: entry.Value()})
		if err != nil || !ok {
			return
		}
		if at := markTime(st); at > 0 && time.UnixMilli(at).After(marks.Newest) {
			marks.Newest = time.UnixMilli(at)
		}
	}, jetstream.ResumeFromRevision(from))
	return marks, err
}

// watchRecords calls each with every record the bucket holds that one watch of the record keys
// with opts delivers before it has delivered all it held at its start, deletes left out. The watch
// is then stopped and read until it closes (bus.DrainWatcher). A watch that ends first, ctx ended
// or its subscription did, is an error.
func watchRecords(ctx context.Context, kv bus.KeyValue, each func(jetstream.KeyValueEntry), opts ...jetstream.WatchOpt) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	watcher, err := kv.WatchKeys(ctx, recordKeys, append(opts, jetstream.IgnoreDeletes())...)
	if err != nil {
		return err
	}
	for entry := range watcher.Updates() {
		if entry != nil {
			each(entry)
			continue
		}
		_ = watcher.Stop()
		go bus.DrainWatcher(watcher)
		return nil
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("cistore: read the webhook marks of the records: %w", err)
	}
	return fmt.Errorf("cistore: read the webhook marks of the records: the watch ended before it had delivered them all")
}
