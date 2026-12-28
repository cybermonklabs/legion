package cistore

import (
	"context"
	"encoding/json"
	"errors"
	"iter"
	"strings"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

const recordKeys = "*.*.*.*"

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

func (r markedRecord) markTime() int64 {
	if !r.Webhook {
		return 0
	}
	if r.WebhookAt > 0 {
		return r.WebhookAt
	}
	return r.LastEventAt
}

const (
	MarksWait  = 30 * time.Second
	marksStall = 2 * time.Second
)

type MarksCursor struct {
	Revision uint64
	At       time.Time
}

type Marks struct {
	Newest    time.Time
	Cursor    MarksCursor
	Whole     bool
	Spellings KeySpellings
}

type KeySpellings struct {
	segments map[string]struct{}
}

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

func (s KeySpellings) Of(owner, repo string) iter.Seq2[string, string] {
	wanted := cievidence.Segment(owner) + "." + cievidence.Segment(repo)
	return func(yield func(owner, repo string) bool) {
		for segments := range s.segments {
			if !strings.EqualFold(segments, wanted) {
				continue
			}
			keyOwner, keyRepo, _ := strings.Cut(segments, ".")
			if !yield(keyOwner, keyRepo) {
				return
			}
		}
	}
}

// ReadMarks reads the webhook marks that the bucket's records hold past cursor, or since since where
// cursor is no place to go on from, and answers the newest and the cursor of the next read. Records
// that the stream's leader lists and cannot read are a bus.ErrUnreadableSubject, beside the marks of
// the records that it does read: their cursor is the last record whose mark was read, and the cursor
// given where there is none, so a next read asks for the newest unread record again. A read whose
// Spellings lack a key that was not read is not Whole. Where writes come faster than the read, the
// leader's list of the keys completes the Spellings.
func (w *Writer) ReadMarks(ctx context.Context, now, since time.Time, cursor MarksCursor) (Marks, error) {
	ctx, cancel := context.WithTimeout(ctx, MarksWait)
	defer cancel()
	kv := w.store.kv()
	stream, err := kv.ReadStreamState(ctx)
	if err != nil {
		return Marks{}, err
	}
	whole := cursor.At.IsZero() || cursor.Revision > stream.LastSeq || cursor.At.Before(since)
	marks := Marks{Cursor: MarksCursor{Revision: stream.LastSeq, At: now}, Whole: whole}
	if stream.LastSeq == 0 || (!whole && cursor.Revision == stream.LastSeq) {
		return marks, nil
	}
	var unread error
	scan := func(from uint64, visit func(kvwatch.Entry), opts ...jetstream.WatchOpt) (kvwatch.WritesScan, error) {
		scanned, err := kvwatch.ScanWritesSince(ctx, kv, recordKeys, "webhook marks", from, marksStall, w.store.logger.Slog(), func(entry kvwatch.Entry) error {
			visit(entry)
			return nil
		}, opts...)
		if !errors.Is(err, bus.ErrUnreadableSubject) {
			return scanned, err
		}
		unread = errors.Join(unread, err)
		return scanned, nil
	}
	from := cursor.Revision + 1
	if whole {
		from = 0
		keys, err := scan(max(stream.FirstSeq, 1), func(entry kvwatch.Entry) {
			marks.Spellings.add(entry.Key)
			if !entry.Created.Before(since) && (from == 0 || entry.Revision < from) {
				from = entry.Revision
			}
		}, jetstream.MetaOnly())
		if err != nil {
			return Marks{}, err
		}
		if keys.Behind {
			listed, err := kv.StoredKeys(ctx, recordKeys, 0)
			if err != nil {
				return Marks{}, err
			}
			for _, key := range listed {
				marks.Spellings.add(key)
			}
		}
		marks.Whole = unread == nil
	}
	var newest int64
	var last uint64
	if from != 0 {
		values, err := scan(from, func(entry kvwatch.Entry) {
			var record markedRecord
			if json.Unmarshal(entry.Value, &record) == nil && record.Kind != retiredHeadKind &&
				entry.Key == Key(record.Owner, record.Repo, record.Number, record.SHA) {
				newest = max(newest, record.markTime())
			}
		})
		if err != nil {
			return Marks{}, err
		}
		last = values.Last
	}
	switch {
	case unread == nil:
		marks.Cursor.Revision = max(stream.LastSeq, last)
	case last == 0:
		marks.Cursor = cursor
	default:
		marks.Cursor.Revision = last
	}
	if newest > 0 {
		marks.Newest = time.UnixMilli(newest)
	}
	return marks, unread
}
