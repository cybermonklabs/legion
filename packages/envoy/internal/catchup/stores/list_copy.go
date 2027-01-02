package stores

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/jsonobject"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// FinishedList binds one finished logical writing to its physical and first log numbers.
// FirstWrite is the id of the first writing: Write itself, except where the list repeats an older one.
// LoggedAt is about when the log took this entry, in Unix milliseconds: the log's own time where the writer has read the
// entry back, and else the writer's clock from before the write. The time of the key does not say that, since a try that
// fails writes the key too.
type FinishedList struct {
	Seq        uint64          `json:"seq"`
	FirstSeq   uint64          `json:"first_seq"`
	Write      string          `json:"write"`
	FirstWrite string          `json:"first_write"`
	Count      uint64          `json:"count"`
	LoggedAt   int64           `json:"logged_at,omitempty"`
	List       json.RawMessage `json:"list"`

	fields Fields
}

// UnmarshalJSON keeps the fields that this build does not know for the next write.
func (l *FinishedList) UnmarshalJSON(body []byte) (err error) {
	type plain FinishedList
	l.fields, err = jsonobject.DecodeInto(body, (*plain)(l))
	return err
}

// MarshalJSON writes the unknown fields back beside the known ones.
func (l FinishedList) MarshalJSON() ([]byte, error) {
	type plain FinishedList
	return jsonobject.EncodeFrom(l.fields, plain(l))
}

// WritingList records an unfinished writing without making it authoritative.
// WriteBefore names the entry that the writer built on, whatever stands at After when it is sent.
type WritingList struct {
	LogID       string          `json:"log_id"`
	Write       string          `json:"write"`
	Count       uint64          `json:"count"`
	After       uint64          `json:"after"`
	WriteBefore string          `json:"write_before,omitempty"`
	Why         string          `json:"why"`
	Above       uint64          `json:"above"`
	Noted       bool            `json:"noted,omitempty"`
	TakenUp     *int64          `json:"taken_up,omitempty"`
	Since       int64           `json:"since"`
	List        json.RawMessage `json:"list"`

	fields Fields
}

// UnmarshalJSON keeps the fields that this build does not know for the next write.
func (l *WritingList) UnmarshalJSON(body []byte) (err error) {
	type plain WritingList
	l.fields, err = jsonobject.DecodeInto(body, (*plain)(l))
	return err
}

// MarshalJSON writes the unknown fields back beside the known ones.
func (l WritingList) MarshalJSON() ([]byte, error) {
	type plain WritingList
	return jsonobject.EncodeFrom(l.fields, plain(l))
}

// WholeWanted keeps a request for the whole list until recovery finishes.
type WholeWanted struct {
	Above uint64 `json:"above,omitempty"`
	Every bool   `json:"every,omitempty"`
	Since int64  `json:"since"`

	fields Fields
}

// UnmarshalJSON keeps the fields that this build does not know for the next write.
func (w *WholeWanted) UnmarshalJSON(body []byte) (err error) {
	type plain WholeWanted
	w.fields, err = jsonobject.DecodeInto(body, (*plain)(w))
	return err
}

// MarshalJSON writes the unknown fields back beside the known ones.
func (w WholeWanted) MarshalJSON() ([]byte, error) {
	type plain WholeWanted
	return jsonobject.EncodeFrom(w.fields, plain(w))
}

// ListCopy retains the last count when no list counts after a recovery.
type ListCopy struct {
	RecordsID   string        `json:"records_id"`
	LogID       string        `json:"log_id"`
	Newest      *FinishedList `json:"newest,omitempty"`
	Before      *FinishedList `json:"before,omitempty"`
	Writing     *WritingList  `json:"writing,omitempty"`
	LastCount   uint64        `json:"last_count,omitempty"`
	WholeWanted *WholeWanted  `json:"whole_wanted,omitempty"`
	Fields      Fields        `json:"-"`
}

func inRange(n uint64) bool { return n > 0 && n <= native.JSONSequenceMax }

func (l *FinishedList) check() error {
	if l == nil {
		return nil
	}
	if !inRange(l.Seq) || !inRange(l.FirstSeq) || !inRange(l.Count) || l.LoggedAt < 0 || !listentry.ValidWrite(l.Write) {
		return errors.New("stores: finished list copy is malformed")
	}
	list, err := listentry.DecodeList(l.List)
	if err != nil {
		return err
	}
	if l.FirstWrite != cmp.Or(list.FirstWrite, l.Write) {
		return errors.New("stores: finished list copy names another first writing than its list")
	}
	return nil
}

func (l *WritingList) check() error {
	if l == nil {
		return nil
	}
	if l.LogID == "" || len(l.LogID) > 100 || !inRange(l.Count) || l.After > native.JSONSequenceMax || l.Above > native.JSONSequenceMax || !listentry.ValidWrite(l.Write) ||
		(l.After == 0) != (l.WriteBefore == "") || (l.WriteBefore != "" && !listentry.ValidWrite(l.WriteBefore)) ||
		l.Since < 0 || (l.TakenUp != nil && *l.TakenUp < 0) {
		return errors.New("stores: writing list copy is malformed")
	}
	switch l.Why {
	case "change", "closed", "renewal", "lost":
	default:
		return errors.New("stores: unknown list writing reason")
	}
	_, err := listentry.DecodeList(l.List)
	return err
}

// DecodeListCopy leaves reconciliation of all three entries to the mail rules.
func DecodeListCopy(body []byte) (ListCopy, error) {
	var value ListCopy
	fields, err := decodeValue("list", body, &value)
	if err != nil {
		return ListCopy{}, err
	}
	if value.RecordsID == "" || value.LogID == "" || value.LastCount > native.JSONSequenceMax {
		return ListCopy{}, errors.New("stores: list copy identities or last count are malformed")
	}
	if err := errors.Join(value.Newest.check(), value.Before.check(), value.Writing.check()); err != nil {
		return ListCopy{}, err
	}
	if wanted := value.WholeWanted; wanted != nil && (wanted.Since < 0 || wanted.Above > native.JSONSequenceMax) {
		return ListCopy{}, errors.New("stores: whole-list recovery bound is malformed")
	}
	value.Fields = fields
	return value, nil
}

// EncodeListCopy preserves unknown fields and refuses a partial oversized copy.
func EncodeListCopy(value ListCopy) ([]byte, error) {
	body, err := encodeValue(value.Fields, value)
	if err == nil {
		_, err = DecodeListCopy(body)
	}
	return body, err
}

// ReadListCopy reads the copy, including an unfinished writing, without deciding which entry counts.
// Where the copy does not say when the log took an entry, LoggedAt is the time of the copy itself. The entry can only be
// older than that.
func (s *Store) ReadListCopy(ctx context.Context, session string) (Record, ListCopy, error) {
	return s.readListCopy(ctx, session, false)
}

// ReadListCopyAgain is ReadListCopy for a caller that looks whether the copy still is as it was read. No answer that the
// leader's index gave before serves it, since another replica can have written the first copy after that.
func (s *Store) ReadListCopyAgain(ctx context.Context, session string) (Record, ListCopy, error) {
	return s.readListCopy(ctx, session, true)
}

func (s *Store) readListCopy(ctx context.Context, session string, again bool) (Record, ListCopy, error) {
	return listCopyIn(session, func(key string) (Record, error) { return s.readRecord(ctx, key, again) })
}

func listCopyIn(session string, read func(key string) (Record, error)) (Record, ListCopy, error) {
	key, err := recordKey("list", session)
	if err != nil {
		return Record{}, ListCopy{}, err
	}
	record, err := read(key)
	if err != nil || record.Value.Data == nil {
		return record, ListCopy{}, err
	}
	value, err := DecodeListCopy(record.Value.Data)
	for _, entry := range []*FinishedList{value.Newest, value.Before} {
		if entry != nil && entry.LoggedAt == 0 {
			entry.LoggedAt = record.Value.StoredAt.UnixMilli()
		}
	}
	return record, value, err
}

// FindListCopy reads the copy for a caller to whom one that is not found is as good as none. It asks no index, and ends
// in bus.ErrNoMessage then, which proves nothing.
func (s *Store) FindListCopy(ctx context.Context, session string) (ListCopy, error) {
	key, err := recordKey("list", session)
	if err != nil {
		return ListCopy{}, err
	}
	value, _, err := settledRead(ctx, s, recordsStream, func(api bus.JetStreamAPI, _ bus.StreamInfo) (readFacts[bus.StreamValue], error) {
		value, err := bus.FindLastValue(ctx, api, recordsStream, recordsSubject+key)
		return readFacts[bus.StreamValue]{value: value, last: value.Seq}, err
	})
	if err != nil || value.Data == nil {
		return ListCopy{}, err
	}
	return DecodeListCopy(value.Data)
}

// WriteListCopy uses the exact records identity and revision on which the caller decided.
func (s *Store) WriteListCopy(ctx context.Context, timeout time.Duration, at Record, value ListCopy, prior bool) (RecordWrite, error) {
	if err := keyKind(at.Key, "list"); err != nil {
		return RecordWrite{}, err
	}
	body, err := EncodeListCopy(value)
	if err != nil {
		return RecordWrite{}, err
	}
	return s.WriteRecord(ctx, timeout, at, body, prior)
}
