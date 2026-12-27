package envoybus

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	KeptExpiredSubjectPrefix string        = bus.KeptExpiredSubjectPrefix
	PublishDedupePrefix      string        = bus.PublishDedupePrefix
	KeptRoleClaimWindow      time.Duration = bus.KeptRoleClaimWindow
)

// Keep is the retention and receipt identity carried by a stored role copy.
type Keep struct {
	For      time.Duration
	Key      string
	Since    time.Time
	Receipts bool
	Receipt  KeptReceipt
}

// KeptReceipt is the semantic receipt identity of a retained role copy.
type KeptReceipt struct{ ID, Key, Role string }

// StoredMessage is a kept-lane message without its private transport handle.
type StoredMessage struct {
	Sequence uint64
	Subject  string
	Time     time.Time
	Data     []byte
	MsgID    string
	Keep     Keep
}

func storedMessage(read bus.StoredMessage) StoredMessage {
	return StoredMessage{Sequence: read.Sequence, Subject: read.Subject, Time: read.Time, Data: read.Data, MsgID: read.MsgID,
		Keep: Keep{For: read.Keep.For, Key: read.Keep.Key, Since: read.Keep.Since, Receipts: read.Keep.Receipts,
			Receipt: KeptReceipt(read.Keep.Receipt)}}
}

// NextStoredKeptRole reads the first kept copy of role at or after seq.
func (p *Publisher) NextStoredKeptRole(ctx context.Context, role string, seq uint64) (StoredMessage, error) {
	read, err := p.client.NextStoredMessage(ctx, bus.KeptRoleSubject(role), seq)
	return storedMessage(read), err
}

// KeptRoleCursor is a role drain's stored position and outstanding claim.
type KeptRoleCursor struct {
	Kept               uint64 `json:"kept"`
	Claiming           uint64 `json:"claiming"`
	DeadLetter         string `json:"dead_letter,omitempty"`
	ForwardUnconfirmed uint64 `json:"forward_unconfirmed,omitempty"`
	EndID              string `json:"end_id,omitempty"`
}

// ClaimOutstanding retains the listener's drain-claim lifetime.
func (c KeptRoleCursor) ClaimOutstanding(written time.Time, now func() time.Time) bool {
	return bus.KeptRoleCursor(c).ClaimOutstanding(written, now)
}

// StoredKeptRoleCursor is the cursor with its stored revision and time.
type StoredKeptRoleCursor struct {
	Cursor   KeptRoleCursor
	Sequence uint64
	Written  time.Time
}

// ReadKeptRoleCursor reads the role's existing drain cursor.
func (p *Publisher) ReadKeptRoleCursor(ctx context.Context, role string) (StoredKeptRoleCursor, error) {
	read, err := p.client.ReadKeptRoleCursor(ctx, role)
	return StoredKeptRoleCursor{Cursor: KeptRoleCursor(read.Cursor), Sequence: read.Sequence, Written: read.Written}, err
}

// StreamID reads the notification stream's current incarnation identity.
func (p *Publisher) StreamID(ctx context.Context) (string, error) { return p.client.StreamID(ctx) }

// KeptCopyKind distinguishes a retained session, outbox or Dispatch-delivery copy.
type KeptCopyKind uint8

const (
	KeptCopySession          KeptCopyKind = KeptCopyKind(bus.KeptCopySession)
	KeptCopyUnanswered       KeptCopyKind = KeptCopyKind(bus.KeptCopyUnanswered)
	KeptCopyOutbox           KeptCopyKind = KeptCopyKind(bus.KeptCopyOutbox)
	KeptCopyDispatchDelivery KeptCopyKind = KeptCopyKind(bus.KeptCopyDispatchDelivery)
	KeptCopyDispatchKept     KeptCopyKind = KeptCopyKind(bus.KeptCopyDispatchKept)
)

// IsDispatch reports whether Dispatch owns the copy's expiry outcome.
func (k KeptCopyKind) IsDispatch() bool { return bus.KeptCopyKind(k).IsDispatch() }

// KeptCopyExpiry is the notice body as stored by the listener.
type KeptCopyExpiry struct {
	EventID            string `json:"event_id"`
	SourceEventID      string `json:"source_event_id"`
	Role               string `json:"role"`
	Attempt            int    `json:"attempt"`
	DedupeKey          string `json:"dedupe_key"`
	Sequence           uint64 `json:"sequence"`
	KeptAt             int64  `json:"kept_at"`
	DroppedAt          int64  `json:"dropped_at"`
	ForwardUnconfirmed bool   `json:"forward_unconfirmed,omitempty"`
	KeepFor            string `json:"keep_for,omitempty"`
}

// CopyKind retains the notice owner's copy classification.
func (n KeptCopyExpiry) CopyKind() KeptCopyKind {
	return KeptCopyKind(bus.KeptCopyExpiry(n).CopyKind())
}

// ClassifyKeptCopy retains the envelope owner's classification rule.
func ClassifyKeptCopy(item listenerwire.Envelope) KeptCopyKind {
	return KeptCopyKind(bus.ClassifyKeptCopy(item))
}

// KeptRoleSubject returns the claim-key lane shared by both builds.
func KeptRoleSubject(role string) string { return bus.KeptRoleSubject(role) }

// KeptExpiredSubject returns the listener's expiry-notice subject.
func KeptExpiredSubject(role string) string { return bus.KeptExpiredSubject(role) }

// KeptMsgID retains a role copy's stored publication identity.
func KeptMsgID(key, role string) string { return bus.KeptMsgID(key, role) }

// KeptAttemptMsgID retains a keep attempt's stored identity.
func KeptAttemptMsgID(key, role string, attempt int) string {
	return bus.KeptAttemptMsgID(key, role, attempt)
}

// KeptCopyAttempt reads the attempt of a stored role copy.
func KeptCopyAttempt(id, key, role string) int { return bus.KeptCopyAttempt(id, key, role) }

// KeptExpiryMsgID retains the listener's expiry receipt identity.
func KeptExpiryMsgID(role string, seq uint64) string { return bus.KeptExpiryMsgID(role, seq) }

// ParseDispatchPostEventID reads a Dispatch post identity without changing it.
func ParseDispatchPostEventID(id string) (listenerwire.DispatchPost, bool) {
	return bus.ParseDispatchPostEventID(id)
}

// DispatchPostEventID returns the stored event identity of a Dispatch post.
func DispatchPostEventID(post listenerwire.DispatchPost) string { return bus.DispatchPostEventID(post) }

// MsgKey is the comparable publisher-owned identity used to match a kept copy.
type MsgKey struct{ key string }

// String returns the existing identity without normalization.
func (k MsgKey) String() string { return k.key }

// MsgIDKey retains the private transport's publication-key rule.
func MsgIDKey(item listenerwire.Envelope) MsgKey { return MsgKey{key: bus.MsgIDKey(item).String()} }
