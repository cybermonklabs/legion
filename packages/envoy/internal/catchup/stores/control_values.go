package stores

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/catchup/jsonobject"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// ReplacedName retains move history beside a replaced session's name. Led is as in mailrules.Name.
type ReplacedName struct {
	Session string `json:"session"`
	Since   int64  `json:"since"`
	BackBy  uint64 `json:"back_by,omitempty"`
	Led     bool   `json:"led,omitempty"`

	fields Fields
}

// UnmarshalJSON keeps the fields that this build does not know for the next write.
func (n *ReplacedName) UnmarshalJSON(body []byte) (err error) {
	type plain ReplacedName
	n.fields, err = jsonobject.DecodeInto(body, (*plain)(n))
	return err
}

// MarshalJSON writes the unknown fields back beside the known ones.
func (n ReplacedName) MarshalJSON() ([]byte, error) {
	type plain ReplacedName
	return jsonobject.EncodeFrom(n.fields, plain(n))
}

// Replaced is the closed-or-open set of names; truncation is a policy decision, never a codec action.
type Replaced struct {
	Sessions     []ReplacedName `json:"sessions"`
	LeftOut      uint64         `json:"left_out"`
	LeftOutSince *int64         `json:"left_out_since,omitempty"`
	ClosedAt     *uint64        `json:"closed_at,omitempty"`
	Fields       Fields         `json:"-"`
}

// Look is an open request to recover a replaced session's mail.
type Look struct {
	For    string   `json:"for"`
	Since  int64    `json:"since"`
	Former bool     `json:"former,omitempty"`
	Also   []string `json:"also,omitempty"`
	Over   *uint64  `json:"over,omitempty"`
	Fields Fields   `json:"-"`
}

// DutyLists names the duty that compares the lists. Its holder writes under this name for which stores it has compared
// them, and whoever finds no copy of a list looks there.
const DutyLists = "lists"

// Duty retains its lease holder and the list-comparison facts when present.
type Duty struct {
	Holder    string          `json:"holder"`
	Since     int64           `json:"since"`
	DoneFor   json.RawMessage `json:"done_for,omitempty"`
	FirstSeen json.RawMessage `json:"first_seen,omitempty"`
	LastRun   *int64          `json:"last_run,omitempty"`
	// UncopiedFor names the stores for which each session without a copy was looked for in the log and at fan-out. One
	// that has no copy there has no list, although DoneFor does not say yet that all lists were compared.
	UncopiedFor json.RawMessage `json:"uncopied_for,omitempty"`
	// Open names the sessions whose list could not be compared for the stores in DoneFor or UncopiedFor, and those whose
	// name could not be given back to the session that replaced them. They count as not compared.
	Open []string `json:"open,omitempty"`
	// OpenFrom names the stores in which the sessions in Open were last compared: DoneFor as it stood before Open had its
	// first name. It is missing where no comparison came before that, and where an older build named them. An older build
	// can also leave an older one standing, so it can be too old, but never too new.
	OpenFrom json.RawMessage `json:"open_from,omitempty"`
	Fields   Fields          `json:"-"`
}

// Comparison is a session's request for the lists duty to run. Begun is when the run that answers it began, before it
// listed the sessions: a loss that is found after that needs a new request.
type Comparison struct {
	Session string `json:"session"`
	ListSeq uint64 `json:"list_seq"`
	Since   int64  `json:"since"`
	Begun   *int64 `json:"begun,omitempty"`
	Fields  Fields `json:"-"`
}

// DecodeReplaced preserves names in their stored order and refuses malformed or excessive names.
func DecodeReplaced(body []byte) (Replaced, error) {
	var value Replaced
	fields, err := decodeValue("replaced", body, &value)
	if err != nil {
		return Replaced{}, err
	}
	if value.Sessions == nil || len(value.Sessions) > replacedMaxNames ||
		value.LeftOut > native.JSONSequenceMax || (value.ClosedAt != nil && !inRange(*value.ClosedAt)) ||
		(value.LeftOutSince != nil && *value.LeftOutSince < 0) {
		return Replaced{}, errors.New("stores: replaced sessions exceed the stored bounds")
	}
	for _, name := range value.Sessions {
		if !validSession(name.Session) || name.Since < 0 || name.BackBy > native.JSONSequenceMax {
			return Replaced{}, errors.New("stores: replaced session is malformed")
		}
	}
	value.Fields = fields
	return value, nil
}

// EncodeReplaced never shortens a set of names to fit a value.
func EncodeReplaced(value Replaced) ([]byte, error) {
	body, err := encodeValue(value.Fields, value)
	if err == nil {
		_, err = DecodeReplaced(body)
	}
	return body, err
}

// DecodeLook preserves fields from newer builds of the same version.
func DecodeLook(body []byte) (Look, error) {
	var value Look
	fields, err := decodeValue("look", body, &value)
	if err != nil {
		return Look{}, err
	}
	if !validSession(value.For) || value.Since < 0 || len(value.Also) > lookMaxAlso ||
		(value.Over != nil && !inRange(*value.Over)) {
		return Look{}, errors.New("stores: open look is malformed")
	}
	if slices.ContainsFunc(value.Also, func(session string) bool { return !validSession(session) }) {
		return Look{}, errors.New("stores: open look names a malformed session")
	}
	value.Fields = fields
	return value, nil
}

// EncodeLook changes only fields understood by this build.
func EncodeLook(value Look) ([]byte, error) {
	body, err := encodeValue(value.Fields, value)
	if err == nil {
		_, err = DecodeLook(body)
	}
	return body, err
}

// DecodeDuty preserves comparison facts without deciding lease expiry.
func DecodeDuty(body []byte) (Duty, error) {
	var value Duty
	fields, err := decodeValue("duty", body, &value)
	if err != nil {
		return Duty{}, err
	}
	if !listentry.ValidWrite(value.Holder) || value.Since < 0 || (value.LastRun != nil && *value.LastRun < 0) || len(value.Open) > DutyMaxOpen {
		return Duty{}, errors.New("stores: duty is malformed")
	}
	if slices.ContainsFunc(value.Open, func(session string) bool { return !validSession(session) }) {
		return Duty{}, errors.New("stores: duty names a malformed session")
	}
	value.Fields = fields
	return value, nil
}

// EncodeDuty takes times as values rather than asking a clock.
func EncodeDuty(value Duty) ([]byte, error) {
	body, err := encodeValue(value.Fields, value)
	if err == nil {
		_, err = DecodeDuty(body)
	}
	return body, err
}

// DecodeComparison reads a request without deciding when its run is due.
func DecodeComparison(body []byte) (Comparison, error) {
	var value Comparison
	fields, err := decodeValue("compare", body, &value)
	if err != nil {
		return Comparison{}, err
	}
	if !validSession(value.Session) || !inRange(value.ListSeq) || value.Since < 0 || (value.Begun != nil && *value.Begun < 0) {
		return Comparison{}, errors.New("stores: list comparison is malformed")
	}
	value.Fields = fields
	return value, nil
}

// EncodeComparison retains unknown fields of the comparison request.
func EncodeComparison(value Comparison) ([]byte, error) {
	body, err := encodeValue(value.Fields, value)
	if err == nil {
		_, err = DecodeComparison(body)
	}
	return body, err
}

// ReadReplaced reads the set of replaced names, including its conditional revision.
func (s *Store) ReadReplaced(ctx context.Context, session string) (Record, Replaced, error) {
	return replacedIn(session, func(key string) (Record, error) { return s.ReadRecord(ctx, key) })
}

func replacedIn(session string, read func(key string) (Record, error)) (Record, Replaced, error) {
	key, err := recordKey("replaced", session)
	if err != nil {
		return Record{}, Replaced{}, err
	}
	record, err := read(key)
	if err != nil || record.Value.Data == nil {
		return record, Replaced{}, err
	}
	value, err := DecodeReplaced(record.Value.Data)
	return record, value, err
}

// WriteReplaced never drops names to satisfy the byte bound.
func (s *Store) WriteReplaced(ctx context.Context, timeout time.Duration, at Record, value Replaced, prior bool) (RecordWrite, error) {
	if err := keyKind(at.Key, "replaced"); err != nil {
		return RecordWrite{}, err
	}
	body, err := EncodeReplaced(value)
	if err != nil {
		return RecordWrite{}, err
	}
	return s.WriteRecord(ctx, timeout, at, body, prior)
}

// ReadLook retains the exact revision used by a later deletion.
func (s *Store) ReadLook(ctx context.Context, session string) (Record, Look, error) {
	key, err := recordKey("look", session)
	if err != nil {
		return Record{}, Look{}, err
	}
	record, err := s.ReadRecord(ctx, key)
	if err != nil || record.Value.Data == nil {
		return record, Look{}, err
	}
	value, err := DecodeLook(record.Value.Data)
	return record, value, err
}

// WriteLook updates only the reading's key and revision.
func (s *Store) WriteLook(ctx context.Context, timeout time.Duration, at Record, value Look, prior bool) (RecordWrite, error) {
	if err := keyKind(at.Key, "look"); err != nil {
		return RecordWrite{}, err
	}
	body, err := EncodeLook(value)
	if err != nil {
		return RecordWrite{}, err
	}
	return s.WriteRecord(ctx, timeout, at, body, prior)
}

// ReadDuty reads one of the four declared duty keys.
func (s *Store) ReadDuty(ctx context.Context, name string) (Record, Duty, error) {
	record, err := s.ReadRecord(ctx, "duty."+name)
	if err != nil || record.Value.Data == nil {
		return record, Duty{}, err
	}
	value, err := DecodeDuty(record.Value.Data)
	return record, value, err
}

// WriteDuty uses the revision read by the holder or its competitor.
func (s *Store) WriteDuty(ctx context.Context, timeout time.Duration, at Record, value Duty, prior bool) (RecordWrite, error) {
	if err := keyKind(at.Key, "duty"); err != nil {
		return RecordWrite{}, err
	}
	body, err := EncodeDuty(value)
	if err != nil {
		return RecordWrite{}, err
	}
	return s.WriteRecord(ctx, timeout, at, body, prior)
}

// ReadComparison reads the lists duty's pending comparison request.
func (s *Store) ReadComparison(ctx context.Context) (Record, Comparison, error) {
	record, err := s.ReadRecord(ctx, "compare."+DutyLists)
	if err != nil || record.Value.Data == nil {
		return record, Comparison{}, err
	}
	value, err := DecodeComparison(record.Value.Data)
	return record, value, err
}

// WriteComparison retains the request's conditional revision.
func (s *Store) WriteComparison(ctx context.Context, timeout time.Duration, at Record, value Comparison, prior bool) (RecordWrite, error) {
	if err := keyKind(at.Key, "compare"); err != nil {
		return RecordWrite{}, err
	}
	body, err := EncodeComparison(value)
	if err != nil {
		return RecordWrite{}, err
	}
	return s.WriteRecord(ctx, timeout, at, body, prior)
}
