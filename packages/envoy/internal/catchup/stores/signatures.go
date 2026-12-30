package stores

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// ErrPrivateProjectsUnsynced means that the private projects have no synced key, so their list may be short.
var ErrPrivateProjectsUnsynced = errors.New("stores: private projects have no synced key")

// Identity is the name of a store as the calls carry it, and what stood in the store when it was read.
type Identity struct {
	Name string
	Info bus.StreamInfo
	Loss native.FanoutLoss
}

// Previous is the identity just before this one and the last number that is right in both. known is false where
// the two parts do not name one.
func (i Identity) Previous() (name string, through uint64, known bool) {
	panic("signature only")
}

// ReadLogIdentity reads the log's identity. It returns ErrRecoveryNotSettled while fan-out has drawn no value for
// the store.
func (s *Store) ReadLogIdentity(ctx context.Context) (Identity, error) {
	panic("signature only")
}

// ReadMailboxIdentity reads the mailboxes' identity. It returns ErrRecoveryNotSettled while fan-out has drawn no
// value for the store.
func (s *Store) ReadMailboxIdentity(ctx context.Context) (Identity, error) {
	panic("signature only")
}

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
	panic("signature only")
}

// MarshalJSON writes the unknown fields back beside the known ones.
func (g StoredGap) MarshalJSON() ([]byte, error) {
	panic("signature only")
}

// Numbered is a number of a copy with what stands beside it: the notice of a refusal, or since when a server must be asked.
type Numbered struct {
	Seq     uint64 `json:"seq"`
	LogSeq  uint64 `json:"log_seq,omitempty"`
	Notice  string `json:"notice,omitempty"`
	Since   int64  `json:"since,omitempty"`
	GivenAt int64  `json:"given_at,omitempty"`

	fields Fields
}

// UnmarshalJSON keeps the fields that this build does not know for the next write.
func (n *Numbered) UnmarshalJSON(body []byte) (err error) {
	panic("signature only")
}

// MarshalJSON writes the unknown fields back beside the known ones.
func (n Numbered) MarshalJSON() ([]byte, error) {
	panic("signature only")
}

func DecodeGaps(raw json.RawMessage) ([]StoredGap, error) {
	panic("signature only")
}

func EncodeGaps(gaps []StoredGap) (json.RawMessage, error) {
	panic("signature only")
}

func DecodeNumbered(raw json.RawMessage) ([]Numbered, error) {
	panic("signature only")
}

func EncodeNumbered(values []Numbered) (json.RawMessage, error) {
	panic("signature only")
}

// Compared names the stores for which the lists were compared or first seen.
type Compared struct {
	LogID     string `json:"log_id"`
	RecordsID string `json:"records_id"`
	LogLast   uint64 `json:"log_last,omitempty"`

	fields Fields
}

// UnmarshalJSON keeps the fields that this build does not know for the next write.
func (c *Compared) UnmarshalJSON(body []byte) (err error) {
	panic("signature only")
}

// MarshalJSON writes the unknown fields back beside the known ones.
func (c Compared) MarshalJSON() ([]byte, error) {
	panic("signature only")
}

func DecodeCompared(raw json.RawMessage) (*Compared, error) {
	panic("signature only")
}

func EncodeCompared(value Compared) (json.RawMessage, error) {
	panic("signature only")
}

// FanoutSessions names each session that has a row, from the leader's index.
func (s *Store) FanoutSessions(ctx context.Context) ([]string, error) {
	panic("signature only")
}

// ListedSessions names each session with an entry on its list subject, from the leader's index.
func (s *Store) ListedSessions(ctx context.Context) ([]string, error) {
	panic("signature only")
}
