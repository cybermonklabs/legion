package cistore

import (
	"context"
	"encoding/json"
	"iter"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cievidence"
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

const MarksWait = 30 * time.Second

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

// Of answers each spelling of this owner and repo that the keys of the read hold, which differs
// from the arguments in case alone. It yields nothing when no key names them.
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
	log := w.store.logger.Slog()
	from := cursor.Revision + 1
	if whole {
		from = 0
		if _, err := kvwatch.ScanExistingKeys(ctx, kv, recordKeys, "webhook marks", MarksWait, log, func(entry kvwatch.Entry) error {
			revision = max(revision, entry.Revision)
			spellings.add(entry.Key)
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
