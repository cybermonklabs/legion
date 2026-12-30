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
	"github.com/sjawhar/envoy/eventline"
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
// given where there is none, so a next read asks for the newest unread record again. A Whole read holds
// the Spellings of every key that the leader lists, one that it cannot read among them.
func (w *Writer) ReadMarks(ctx context.Context, now, since time.Time, cursor MarksCursor) (Marks, error) {
	ctx, cancel := context.WithTimeout(ctx, MarksWait)
	defer cancel()
	kv := w.store.kv()
	stream, err := kv.ReadStreamState(ctx)
	eventline.APIError("Writer.ReadMarks", "STREAM.INFO", err)
	if err == nil && !stream.FromLeader {
		err = kvwatch.ErrNotFromLeader
	}
	if err != nil {
		return Marks{}, err
	}
	whole := cursor.At.IsZero() || cursor.Revision > stream.LastSeq || cursor.At.Before(since)
	marks := Marks{Cursor: MarksCursor{Revision: stream.LastSeq, At: now}, Whole: whole}
	if stream.LastSeq == 0 || (!whole && cursor.Revision == stream.LastSeq) {
		return marks, nil
	}
	var unread error
	scan := func(from uint64, visit func(kvwatch.Entry), opts ...jetstream.WatchOpt) error {
		_, err := kvwatch.ScanWritesSince(ctx, kv, recordKeys, "webhook marks", from, marksStall, w.store.logger.Slog(), func(entry kvwatch.Entry) error {
			visit(entry)
			return nil
		}, opts...)
		if !errors.Is(err, bus.ErrUnreadableSubject) {
			return err
		}
		unread = errors.Join(unread, err)
		return nil
	}
	from := cursor.Revision + 1
	if whole {
		from = 0
		if err := scan(max(stream.FirstSeq, 1), func(entry kvwatch.Entry) {
			if !entry.Created.Before(since) && (from == 0 || entry.Revision < from) {
				from = entry.Revision
			}
		}, jetstream.MetaOnly()); err != nil {
			return Marks{}, err
		}
		keys, err := kv.StoredKeys(ctx, recordKeys, stream.LastSeq)
		if err != nil {
			return Marks{}, err
		}
		for _, key := range keys {
			marks.Spellings.add(key)
		}
	}
	var newest int64
	var last uint64
	if from != 0 {
		if err := scan(from, func(entry kvwatch.Entry) {
			last = entry.Revision
			var record markedRecord
			if json.Unmarshal(entry.Value, &record) == nil && record.Kind != retiredHeadKind &&
				entry.Key == Key(record.Owner, record.Repo, record.Number, record.SHA) {
				newest = max(newest, record.markTime())
			}
		}); err != nil {
			return Marks{}, err
		}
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
