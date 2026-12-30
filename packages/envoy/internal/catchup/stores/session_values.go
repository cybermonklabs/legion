package stores

import (
	"encoding/json"
	"errors"
	"slices"

	"github.com/sjawhar/envoy/internal/catchup/jsonobject"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// StoredGap is a gap as the record holds it.
type StoredGap struct {
	ID        string `json:"gap_id"`
	Kind      string `json:"kind"`
	Session   string `json:"session"`
	MailboxID string `json:"mailbox_id"`
	LastLost  uint64 `json:"last_lost,omitempty"`
	Since     int64  `json:"since"`
	To        string `json:"to,omitempty"`
	OpenStart bool   `json:"open_start,omitempty"`
	Noted     bool   `json:"noted,omitempty"`
	Reason    string `json:"reason,omitempty"`

	fields Fields
}

// UnmarshalJSON keeps the fields that this build does not know for the next write.
func (g *StoredGap) UnmarshalJSON(body []byte) (err error) {
	type plain StoredGap
	g.fields, err = jsonobject.DecodeInto(body, (*plain)(g))
	return err
}

// MarshalJSON writes the unknown fields back beside the known ones.
func (g StoredGap) MarshalJSON() ([]byte, error) {
	type plain StoredGap
	return jsonobject.EncodeFrom(g.fields, plain(g))
}

func (g StoredGap) malformed() bool {
	return !listentry.ValidWrite(g.ID) || g.Kind == "" || !validSession(g.Session) || g.MailboxID == "" ||
		g.LastLost > native.JSONSequenceMax || g.Since < 0 || (g.To != "" && !validSession(g.To))
}

// Numbered is a number of a copy with what stands beside it: the notice of a refusal and whether its sender has been
// told, or since when a server must be asked. LogID is set only where LogSeq counts under another log than the record's.
type Numbered struct {
	Seq     uint64 `json:"seq"`
	LogSeq  uint64 `json:"log_seq,omitempty"`
	LogID   string `json:"log_id,omitempty"`
	Notice  string `json:"notice,omitempty"`
	Told    bool   `json:"told,omitempty"`
	Since   int64  `json:"since,omitempty"`
	GivenAt int64  `json:"given_at,omitempty"`

	fields Fields
}

// UnmarshalJSON keeps the fields that this build does not know for the next write.
func (n *Numbered) UnmarshalJSON(body []byte) (err error) {
	type plain Numbered
	n.fields, err = jsonobject.DecodeInto(body, (*plain)(n))
	return err
}

// MarshalJSON writes the unknown fields back beside the known ones.
func (n Numbered) MarshalJSON() ([]byte, error) {
	type plain Numbered
	return jsonobject.EncodeFrom(n.fields, plain(n))
}

func (n Numbered) malformed() bool {
	return !inRange(n.Seq) || n.LogSeq > native.JSONSequenceMax || n.Since < 0 || n.GivenAt < 0
}

var (
	errMalformedGap    = errors.New("stores: a gap of the session record is malformed")
	errMalformedNumber = errors.New("stores: a number of the session record is malformed")
)

// DecodeGaps reads the gaps of a session record in their stored order. A record without gaps has none.
func DecodeGaps(raw json.RawMessage) ([]StoredGap, error) {
	gaps, err := decodeList[StoredGap](raw)
	if err != nil {
		return nil, err
	}
	if slices.ContainsFunc(gaps, StoredGap.malformed) {
		return nil, errMalformedGap
	}
	return gaps, nil
}

// EncodeGaps returns no text for no gaps, so that the record leaves the word out.
func EncodeGaps(gaps []StoredGap) (json.RawMessage, error) {
	if slices.ContainsFunc(gaps, StoredGap.malformed) {
		return nil, errMalformedGap
	}
	return encodeList(gaps)
}

// DecodeNumbered reads refused, must_ask or late of a session record in their stored order.
func DecodeNumbered(raw json.RawMessage) ([]Numbered, error) {
	values, err := decodeList[Numbered](raw)
	if err != nil {
		return nil, err
	}
	if slices.ContainsFunc(values, Numbered.malformed) {
		return nil, errMalformedNumber
	}
	return values, nil
}

// EncodeNumbered returns no text for no numbers, so that the record leaves the word out.
func EncodeNumbered(values []Numbered) (json.RawMessage, error) {
	if slices.ContainsFunc(values, Numbered.malformed) {
		return nil, errMalformedNumber
	}
	return encodeList(values)
}

func decodeList[T any](raw json.RawMessage) ([]T, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var values []T
	err := json.Unmarshal(raw, &values)
	return values, err
}

// encodeList goes through jsonobject, since json.Marshal would rewrite the text of the unknown fields.
func encodeList[T json.Marshaler](values []T) (json.RawMessage, error) {
	if len(values) == 0 {
		return nil, nil
	}
	fields, err := jsonobject.Merged(nil, struct {
		List []T `json:"list"`
	}{values})
	return fields["list"], err
}
