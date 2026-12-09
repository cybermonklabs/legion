package cistore

import (
	"context"
	"encoding/json"
	"iter"
	"strings"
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
	// Spellings is the spellings of the repositories every record key names (KeySpellings), which
	// a whole read takes from the keys its scan of the records' metadata visits, and nothing for a
	// read past a cursor, which visits only the keys written since it.
	Spellings KeySpellings
}

// KeySpellings is the distinct owner and repository segments of the record keys one whole read of
// the marks visited (Marks.Spellings), each as Key writes it: how the bucket spells each
// repository it holds a record of. Key keeps letter case, so the bucket can spell one repository
// in more than one case, the name GitHub gives it on records a webhook or a read that learned that
// name wrote and a reader's own lower-cased spelling on records written before it learned it, and
// a reader that knows only its own spelling finds every one here (Of). It is the scan's keys
// alone: taking it costs no request and decodes no value.
type KeySpellings struct {
	segments map[string]struct{}
}

// add takes the owner and repository segments of key, a record key (Key's four tokens), once for
// each spelling. A segment already held costs no copy; a new one is copied out of the key, so the
// set holds the segments alone and not every key it was taken from.
func (s *KeySpellings) add(key string) {
	owner, rest, found := strings.Cut(key, ".")
	repo, _, more := strings.Cut(rest, ".")
	if !found || !more {
		return
	}
	segments := key[:len(owner)+1+len(repo)]
	if _, held := s.segments[segments]; held {
		return
	}
	if s.segments == nil {
		s.segments = map[string]struct{}{}
	}
	s.segments[strings.Clone(segments)] = struct{}{}
}

// Of yields each spelling the keys hold of the repository owner/repo names, letter case aside, as
// the owner and name a read of one of its records is keyed by (Key): each segment is compared as
// Key writes it (keyCleaner), without letter case. A record of the repository is under one of
// them, or under none where the keys hold none, unless it was written since the read, under a
// spelling the read did not see. The order is no order of preference: a reader that looks for a
// head's record looks under each.
func (s KeySpellings) Of(owner, repo string) iter.Seq2[string, string] {
	wanted := keyCleaner.Replace(owner) + "." + keyCleaner.Replace(repo)
	return func(yield func(owner, repo string) bool) {
		for segments := range s.segments {
			if !strings.EqualFold(segments, wanted) {
				continue
			}
			keyOwner, keyRepo, _ := strings.Cut(segments, ".")
			// Key writes a '.' of a segment as '=', and no GitHub name holds an '=' or any other
			// character keyCleaner rewrites, so the segments read back to the names Key spells them
			// from.
			if !yield(strings.ReplaceAll(keyOwner, "=", "."), strings.ReplaceAll(keyRepo, "=", ".")) {
				return
			}
		}
	}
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
// holds nothing newer. Both begin with one read of the bucket's stream (ReadStreamState), and each
// scan is kvwatch.ScanExistingKeys's, which fails a read that did not reach the end of what the
// bucket held. A value that does not decode as a record holds no mark ReadMarks can read, and is
// passed over. The read since a time also answers the spellings of the repositories its scan of
// the metadata visits the keys of (Spellings), from the keys alone. ctx and MarksWait bound the
// whole read. now is when the read begins, which the answer's cursor keeps. A read that fails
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
	var spellings KeySpellings
	answer := func(newest int64) Marks {
		marks := Marks{Cursor: MarksCursor{Revision: revision, At: now}, Whole: whole, Spellings: spellings}
		if newest > 0 {
			marks.Newest = time.UnixMilli(newest)
		}
		return marks
	}
	if stream.LastSeq == 0 || (!whole && cursor.Revision == stream.LastSeq) {
		return answer(0), nil
	}
	scan := func(visit func(kvwatch.Entry), opts ...jetstream.WatchOpt) error {
		_, err := kvwatch.ScanExistingKeys(ctx, kv, recordKeys, "webhook marks", MarksWait, w.store.logger.Slog(), func(entry kvwatch.Entry) error {
			revision = max(revision, entry.Revision)
			visit(entry)
			return nil
		}, append(opts, jetstream.IgnoreDeletes())...)
		return err
	}
	from := cursor.Revision + 1
	if whole {
		from = 0
		if err := scan(func(entry kvwatch.Entry) {
			spellings.add(entry.Key)
			if !entry.Created.Before(since) && (from == 0 || entry.Revision < from) {
				from = entry.Revision
			}
		}, jetstream.MetaOnly()); err != nil {
			return Marks{}, err
		}
		if from == 0 {
			return answer(0), nil
		}
	}
	var newest int64
	if err := scan(func(entry kvwatch.Entry) {
		var record markedRecord
		if json.Unmarshal(entry.Value, &record) != nil || record.Kind == retiredHeadKind ||
			entry.Key != Key(record.Owner, record.Repo, record.Number, record.SHA) {
			return
		}
		newest = max(newest, record.markTime())
	}, jetstream.ResumeFromRevision(from)); err != nil {
		return Marks{}, err
	}
	return answer(newest), nil
}
