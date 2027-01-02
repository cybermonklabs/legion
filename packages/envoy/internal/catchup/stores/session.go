package stores

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/catchup/jsonobject"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// CopyPosition names a mailbox copy and its source log number. LogID is set only where that number
// counts under another log than the record's, so whoever changes LogSeq sets or clears it too.
type CopyPosition struct {
	Seq    uint64 `json:"seq"`
	LogSeq uint64 `json:"log_seq"`
	LogID  string `json:"log_id,omitempty"`

	fields Fields
}

// UnmarshalJSON keeps the fields that this build does not know for the next write.
func (p *CopyPosition) UnmarshalJSON(body []byte) (err error) {
	type plain CopyPosition
	p.fields, err = jsonobject.DecodeInto(body, (*plain)(p))
	return err
}

// MarshalJSON writes the unknown fields back beside the known ones.
func (p CopyPosition) MarshalJSON() ([]byte, error) {
	type plain CopyPosition
	return jsonobject.EncodeFrom(p.fields, plain(p))
}

// Leaving names the replaced sessions that a first look has found finished, by their places in Session.Unfinished.
// Whoever changes those names otherwise than by the rules of forms sets it to nil.
type Leaving struct {
	Since int64 `json:"since"`
	At    []int `json:"at"`

	fields Fields
}

// UnmarshalJSON keeps the fields that this build does not know for the next write.
func (l *Leaving) UnmarshalJSON(body []byte) (err error) {
	type plain Leaving
	l.fields, err = jsonobject.DecodeInto(body, (*plain)(l))
	return err
}

// MarshalJSON writes the unknown fields back beside the known ones.
func (l Leaving) MarshalJSON() ([]byte, error) {
	type plain Leaving
	return jsonobject.EncodeFrom(l.fields, plain(l))
}

// Session retains fields whose detailed policy belongs to the mail rules as their original JSON.
// NotedListLost and NotedListAgain are numbers of the log under LogID, and a new one starts both anew.
// CoveredUpTo is the newest number of the mailbox when a gap with an open start was noted that the session's own place
// has not reached yet.
// MoveLost is the number of a move whose losses (native.TransferStart.Lost) no page of mail has judged yet.
// FormerHandled is the number of the log up to which the former reader had handled mail, or confirmed it in its own
// mailbox, when this session woke.
type Session struct {
	MailboxID          string          `json:"mailbox_id"`
	LogID              string          `json:"log_id"`
	RecordsID          string          `json:"records_id"`
	FanoutID           string          `json:"fanout_id"`
	Place              CopyPosition    `json:"place"`
	Handled            json.RawMessage `json:"handled,omitempty"`
	Gaps               json.RawMessage `json:"gaps,omitempty"`
	PassedUnseen       json.RawMessage `json:"passed_unseen,omitempty"`
	Refused            json.RawMessage `json:"refused,omitempty"`
	ContextID          string          `json:"context_id,omitempty"`
	Withheld           [][2]uint64     `json:"withheld,omitempty"`
	NotedLost          [][2]uint64     `json:"noted_lost,omitempty"`
	NotedListLost      uint64          `json:"noted_list_lost,omitempty"`
	NotedListAgain     uint64          `json:"noted_list_again,omitempty"`
	MustAsk            json.RawMessage `json:"must_ask,omitempty"`
	Late               json.RawMessage `json:"late,omitempty"`
	GivenAgain         json.RawMessage `json:"given_again,omitempty"`
	LastGivenAgain     json.RawMessage `json:"last_given_again,omitempty"`
	Unfinished         []string        `json:"unfinished,omitempty"`
	Leaving            *Leaving        `json:"leaving,omitempty"`
	StatedRecordsID    string          `json:"stated_records_id,omitempty"`
	OthersPlace        json.RawMessage `json:"others_place,omitempty"`
	OthersPassedUnseen json.RawMessage `json:"others_passed_unseen,omitempty"`
	MaybeUpTo          json.RawMessage `json:"maybe_up_to,omitempty"`
	CoveredUpTo        json.RawMessage `json:"covered_up_to,omitempty"`
	PlaceSetFor        uint64          `json:"place_set_for,omitempty"`
	FirstListOpen      bool            `json:"first_list_open,omitempty"`
	MoveLost           uint64          `json:"move_lost,omitempty"`
	FormerHandled      json.RawMessage `json:"former_handled,omitempty"`
	Fields             Fields          `json:"-"`
}

// DecodeSession rejects an unknown version without discarding the record's unknown fields.
func DecodeSession(body []byte) (Session, error) {
	var value Session
	fields, err := decodeValue("session", body, &value)
	if err != nil {
		return Session{}, err
	}
	if _, ok := fields["place"]; !ok {
		return Session{}, errors.New("stores: the session record has no place")
	}
	if value.MailboxID == "" || value.LogID == "" || value.RecordsID == "" || value.FanoutID == "" ||
		value.Place.Seq > native.JSONSequenceMax || value.Place.LogSeq > native.JSONSequenceMax || (value.Place.Seq == 0 && value.Place.LogSeq != 0) ||
		value.NotedListLost > native.JSONSequenceMax || value.NotedListAgain > native.JSONSequenceMax {
		return Session{}, errors.New("stores: session identities or place are malformed")
	}
	if err := checkRanges("noted_lost", fields, notedLostMaxRanges); err != nil {
		return Session{}, err
	}
	if err := checkRanges("withheld", fields, withheldMaxRanges); err != nil {
		return Session{}, err
	}
	if err := checkLeaving(value.Leaving, len(value.Unfinished)); err != nil {
		return Session{}, err
	}
	value.Fields = fields
	return value, nil
}

func checkRanges(name string, fields Fields, most int) error {
	raw := fields[name]
	if raw == nil {
		return nil
	}
	var ranges [][]uint64
	if err := json.Unmarshal(raw, &ranges); err != nil {
		return err
	}
	if len(ranges) > most || slices.ContainsFunc(ranges, func(each []uint64) bool {
		return len(each) != 2 || !inRange(each[0]) || !inRange(each[1]) || each[1] < each[0]
	}) {
		return fmt.Errorf("stores: the ranges of %s are malformed or exceed the stored bounds", name)
	}
	return nil
}

func checkLeaving(group *Leaving, names int) error {
	if group == nil {
		return nil
	}
	next := 0
	for _, place := range group.At {
		if place < next || place >= names {
			return errors.New("stores: the names that leave are malformed")
		}
		next = place + 1
	}
	if group.Since <= 0 {
		return errors.New("stores: the names that leave have no first look")
	}
	return nil
}

// EncodeSession keeps unknown fields while changing the modeled session fields.
func EncodeSession(value Session) ([]byte, error) {
	body, err := encodeValue(value.Fields, value)
	if err == nil {
		_, err = DecodeSession(body)
	}
	return body, err
}

// ReadSession reads the session's record under the records store's present identity.
func (s *Store) ReadSession(ctx context.Context, session string) (Record, Session, error) {
	key, err := recordKey("session", session)
	if err != nil {
		return Record{}, Session{}, err
	}
	record, err := s.ReadRecord(ctx, key)
	if err != nil || record.Value.Data == nil {
		return record, Session{}, err
	}
	value, err := DecodeSession(record.Value.Data)
	return record, value, err
}

// WriteSession retains the revision and identity from the caller's reading.
func (s *Store) WriteSession(ctx context.Context, timeout time.Duration, at Record, value Session, priorUnanswered bool) (RecordWrite, error) {
	if err := keyKind(at.Key, "session"); err != nil {
		return RecordWrite{}, err
	}
	body, err := EncodeSession(value)
	if err != nil {
		return RecordWrite{}, err
	}
	return s.WriteRecord(ctx, timeout, at, body, priorUnanswered)
}
