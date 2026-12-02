package cistore

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

// recordKeys is the watch filter of every head's record: a record key has Key's four tokens, and
// a request key five (isRequestKey), so it takes no request. A retired head record has four too,
// and ReadMarks passes it over (markedRecord).
const recordKeys = "*.*.*.*"

// markedRecord is the part of a record a read of its mark decodes (Writer.ReadMarks): its
// identity, which must build the key it is stored under, as decodeState requires of a record the
// cache keeps; the kind that names a retired head record, which holds no mark; and the mark, its
// time (State.WebhookAt) and the record's last event. A read decodes this alone, since a record
// holds kilobytes of check runs, suites and statuses the mark's time does not need.
type markedRecord struct {
	Kind        string `json:"kind"`
	Owner       string `json:"owner"`
	Repo        string `json:"repo"`
	Number      string `json:"number"`
	SHA         string `json:"sha"`
	Webhook     bool   `json:"webhook"`
	WebhookAt   int64  `json:"webhook_at"`
	LastEventAt int64  `json:"last_event_at"`
}

// markTime is when a listener's webhook last wrote the record's mark (State.WebhookAt), in Unix
// milliseconds, and zero where the record holds no mark. A marked record with no time is one a
// listener that predates the time wrote last, at each of whose writes the record's last event
// moves, so its last event (LastEventAt) is its mark's time.
func (r markedRecord) markTime() int64 {
	if !r.Webhook {
		return 0
	}
	if r.WebhookAt > 0 {
		return r.WebhookAt
	}
	return r.LastEventAt
}

// MarksWait bounds one read of the bucket's webhook marks (Writer.ReadMarks), all of its requests
// together.
const MarksWait = 30 * time.Second

// Marks is what a read of the bucket's records says of the webhook marks they hold
// (Writer.ReadMarks).
type Marks struct {
	// Newest is the newest time a listener's webhook wrote the mark of a record the read found
	// (markedRecord.markTime), and the zero time where none of them holds a mark.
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
// the read since a time is one scan of every record's metadata alone, each key's newest revision
// and when it was written, and one scan of the records from the first revision written since
// then. The read past a revision is one scan from the revision after it, and none where the
// bucket holds nothing newer. Both begin with one read of the bucket's stream (ReadStreamState),
// and each scan is kvwatch.ScanExistingKeys's, which fails a read that did not reach the end of
// what the bucket held. A value that does not decode as a record holds no mark ReadMarks can read,
// and is passed over. ctx and MarksWait bound the whole read.
func (w *Writer) ReadMarks(ctx context.Context, since time.Time, after uint64) (Marks, error) {
	ctx, cancel := context.WithTimeout(ctx, MarksWait)
	defer cancel()
	kv := w.store.kv()
	stream, err := kv.ReadStreamState(ctx)
	if err != nil {
		return Marks{}, err
	}
	revision := stream.LastSeq
	if after > stream.LastSeq {
		after = 0
	}
	if stream.LastSeq == 0 || after == stream.LastSeq {
		return Marks{Revision: revision}, nil
	}
	scan := func(visit func(kvwatch.Entry), opts ...jetstream.WatchOpt) error {
		_, err := kvwatch.ScanExistingKeys(ctx, kv, recordKeys, "webhook marks", MarksWait, w.store.logger.Slog(), func(entry kvwatch.Entry) error {
			revision = max(revision, entry.Revision)
			visit(entry)
			return nil
		}, append(opts, jetstream.IgnoreDeletes())...)
		return err
	}
	from := after + 1
	if after == 0 {
		from = 0
		err := scan(func(entry kvwatch.Entry) {
			if !entry.Created.Before(since) && (from == 0 || entry.Revision < from) {
				from = entry.Revision
			}
		}, jetstream.MetaOnly())
		if err != nil || from == 0 {
			return Marks{Revision: revision}, err
		}
	}
	var newest int64
	err = scan(func(entry kvwatch.Entry) {
		var record markedRecord
		if json.Unmarshal(entry.Value, &record) != nil || record.Kind == retiredHeadKind ||
			entry.Key != Key(record.Owner, record.Repo, record.Number, record.SHA) {
			return
		}
		newest = max(newest, record.markTime())
	}, jetstream.ResumeFromRevision(from))
	marks := Marks{Revision: revision}
	if newest > 0 {
		marks.Newest = time.UnixMilli(newest)
	}
	return marks, err
}
