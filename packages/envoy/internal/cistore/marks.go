package cistore

import (
	"context"
	"encoding/json"
	"time"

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

// MarksCursor is where a read of the bucket's webhook marks ended (Writer.ReadMarks), so the next
// read goes on from there: the bucket's newest revision it reached, zero for a read of an empty
// bucket, and when it began, on the caller's clock, the clock the caller's since is on. Every write
// of a record before At is at or below Revision, so a read past the cursor misses no mark written
// since At. The zero cursor, whose At is zero, is no read at all.
type MarksCursor struct {
	Revision uint64
	At       time.Time
}

// Marks is what a read of the bucket's records says of the webhook marks they hold
// (Writer.ReadMarks).
type Marks struct {
	// Newest is the newest time a listener's webhook wrote the mark of a record the read found
	// (markedRecord.markTime), and the zero time where none of them holds a mark.
	Newest time.Time
	// Cursor is where the read ended, past which the next read goes on.
	Cursor MarksCursor
	// Whole says the read was of every record written since since, not of the writes past the
	// cursor it was given: the cursor was the zero one, older than since, or past the bucket's
	// newest revision (a bucket deleted and made again numbers its revisions from 1).
	Whole bool
}

// ReadMarks reads the webhook marks of the records the bucket changed past cursor, or, where the
// cursor began before since or does not fit the bucket, of every record written since since
// (Whole). A reader that keeps each answer's Cursor and hands it to the next read reads each write
// of the bucket once, so it knows the newest mark the bucket holds with no cache of the records;
// and no read reaches further back than since, so a read after a long gap, or after a run of
// reads that failed, costs no more than a reader's first.
//
// Each record keeps the time of its mark, whoever wrote it last (State.WebhookAt), and is written
// no earlier than its mark, so a record last written before since holds no mark newer than since:
// the read since a time is one scan of every record's metadata alone, each key's newest revision
// and when it was written, and one scan of the records from the first revision written since
// then. The read past a cursor is one scan from the revision after it, and none where the bucket
// holds nothing newer. Both begin with one read of the bucket's stream (ReadStreamState). The scan
// of every record's metadata is kvwatch.ScanExistingKeys's, which fails a read that did not hand
// over every record the bucket held; the scan from a revision is kvwatch.ScanWritesSince's, which
// fails a read that did not reach the end of its watch's first delivery. A value that does not
// decode as a record holds no mark ReadMarks can read, and is passed over. ctx and MarksWait bound
// the whole read. now is when the read begins, which the answer's cursor keeps. A read that fails
// answers the zero Marks with its error, and the caller keeps the cursor it had.
func (w *Writer) ReadMarks(ctx context.Context, now, since time.Time, cursor MarksCursor) (Marks, error) {
	ctx, cancel := context.WithTimeout(ctx, MarksWait)
	defer cancel()
	kv := w.store.kv()
	stream, err := kv.ReadStreamState(ctx)
	if err != nil {
		return Marks{}, err
	}
	whole := cursor.At.IsZero() || cursor.Revision > stream.LastSeq || cursor.At.Before(since)
	revision := stream.LastSeq
	answer := func(newest int64) Marks {
		marks := Marks{Cursor: MarksCursor{Revision: revision, At: now}, Whole: whole}
		if newest > 0 {
			marks.Newest = time.UnixMilli(newest)
		}
		return marks
	}
	if stream.LastSeq == 0 || (!whole && cursor.Revision == stream.LastSeq) {
		return answer(0), nil
	}
	log := w.store.logger.Slog()
	from := cursor.Revision + 1
	if whole {
		from = 0
		if _, err := kvwatch.ScanExistingKeys(ctx, kv, recordKeys, "webhook marks", MarksWait, log, func(entry kvwatch.Entry) error {
			revision = max(revision, entry.Revision)
			if !entry.Created.Before(since) && (from == 0 || entry.Revision < from) {
				from = entry.Revision
			}
			return nil
		}, kvwatch.ScanMetaOnly()); err != nil {
			return Marks{}, err
		}
		if from == 0 {
			return answer(0), nil
		}
	}
	var newest int64
	if _, err := kvwatch.ScanWritesSince(ctx, kv, recordKeys, "webhook marks", from, MarksWait, log, func(entry kvwatch.Entry) error {
		revision = max(revision, entry.Revision)
		var record markedRecord
		if json.Unmarshal(entry.Value, &record) != nil || record.Kind == retiredHeadKind ||
			entry.Key != Key(record.Owner, record.Repo, record.Number, record.SHA) {
			return nil
		}
		newest = max(newest, record.markTime())
		return nil
	}); err != nil {
		return Marks{}, err
	}
	return answer(newest), nil
}
