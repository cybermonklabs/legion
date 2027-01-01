package bus

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const KeptRoleWindowMax = 3 * time.Hour

// KeptCopyMargin is how much of its hour an event's old kept copy must have left to serve for the copy
// that Dispatch's outbox keeps again. The notice of the copy's end is passed over while the event has no
// record, so the copy must outlive the batch that writes the record: every send of a chain as long as a
// batch, each answered at the end of its wait, and then the record.
const KeptCopyMargin = 46 * time.Minute

// KeptCopyStoreWait is the longest that one keep of Dispatch's outbox waits for the stream when it meets
// one ended copy: the answer that names the copy, the read of it, and the answer to the next store.
const KeptCopyStoreWait = 3 * publishAcknowledgementTimeout

// KeptCopyStart is when the message of a kept copy was first kept, which a takeover's copy carries.
func KeptCopyStart(stored StoredMessage) time.Time {
	if !stored.Keep.Since.IsZero() {
		return stored.Keep.Since
	}
	return stored.Time
}

// KeptCopyWindow is how long a copy is kept: the keep time that its sender asked for, else usual.
func KeptCopyWindow(stored StoredMessage, usual time.Duration) time.Duration {
	if stored.Keep.For > 0 {
		return stored.Keep.For
	}
	return usual
}

// KeptCopyDeadline is the end of a copy's keep.
func KeptCopyDeadline(stored StoredMessage, usual time.Duration) time.Time {
	return KeptCopyStart(stored).Add(KeptCopyWindow(stored, usual))
}

// KeptCopyExpired reports whether a copy's keep has ended at now.
func KeptCopyExpired(now time.Time, stored StoredMessage, usual time.Duration) bool {
	return now.After(KeptCopyDeadline(stored, usual))
}

const KeptKeepForHeader = "Envoy-Keep-For"

const KeptKeepKeyHeader = "Envoy-Keep-Key"

type Keep struct {
	For         time.Duration
	Key         string
	Since       time.Time
	Receipts    bool
	Keyed       bool
	Receipt     KeptReceipt
	Origin      string
	Copy        *KeptCopyIdentity
	CopyInvalid bool
	WriterCopy  *KeptCopyIdentity
	// OriginDropped runs before each send of a copy that goes out without Origin, since only that
	// header took it past the server's max payload, and is given that copy. No header carries it.
	OriginDropped func(contracts.Envelope)
}

const (
	KeptSinceHeader          = "Envoy-Keep-Since"
	KeptReceiptsHeader       = "Envoy-Keep-Receipts"
	KeptKeyedHeader          = "Envoy-Keep-Keyed"
	KeptReceiptIDHeader      = "Envoy-Receipt-Id"
	KeptReceiptKeyHeader     = "Envoy-Receipt-Key"
	KeptReceiptRoleHeader    = "Envoy-Receipt-Role"
	KeptReceiptProjectHeader = "Envoy-Receipt-Project"
)

type KeptReceipt struct {
	ID, Key, Role string
	// Project is the authenticated recipient of a take receipt for an anonymous daemon outbox frame.
	// Older stored receipts have no project header and still name their sender in the frame.
	Project string
}

func KeepFor(keepFor time.Duration, key string) Keep {
	if keepFor <= 0 {
		return Keep{}
	}
	return Keep{For: keepFor, Key: key}
}

func ForwardKeep(origin string, keep Keep) Keep {
	keep.Origin = origin
	return keep
}

func KeepOf(subject string, header nats.Header) Keep {
	if !keepHeadersTrusted(subject) {
		return Keep{Origin: subject}
	}
	keep := Keep{Receipts: header.Get(KeptReceiptsHeader) == "true", Origin: subject}
	if _, _, kept := ParseKeptRoleSubject(subject); kept {
		keep.Keyed = header.Get(KeptKeyedHeader) == "true"
	}
	if millis, err := strconv.ParseInt(header.Get(KeptSinceHeader), 10, 64); err == nil && millis > 0 {
		keep.Since = time.UnixMilli(millis)
	}
	if receipt := (KeptReceipt{ID: header.Get(KeptReceiptIDHeader), Key: header.Get(KeptReceiptKeyHeader),
		Role: header.Get(KeptReceiptRoleHeader), Project: header.Get(KeptReceiptProjectHeader)}); receipt.ID != "" && receipt.Key != "" && receipt.Role != "" {
		keep.Receipt = receipt
	}
	if keepFor, ok := ParseKeepFor(header.Get(KeptKeepForHeader)); ok {
		keep.For, keep.Key = keepFor, header.Get(KeptKeepKeyHeader)
	}
	if origin := header.Get(native.HeaderOriginSubject); ConcreteSubject(origin) && OriginHeaderTrusted(subject) {
		keep.Origin = origin
	}
	keep.Copy, keep.CopyInvalid = keptIdentityOf(subject, header)
	return keep
}

func keepHeadersTrusted(subject string) bool {
	form, ok := contracts.PerSessionFormOf(subject)
	return ok && form.Kind == contracts.PerSessionFormDispatch || OriginHeaderTrusted(subject)
}

// OriginHeaderTrusted reports whether KeepOf takes the origin of a message stored on subject from
// its header: on the three-token agent subject and the listener's own lanes.
func OriginHeaderTrusted(subject string) bool {
	if session, agent := strings.CutPrefix(subject, contracts.AgentTopicPrefix); agent {
		return session != "" && !strings.Contains(session, ".")
	}
	return ListenerOwnLaneOf(subject) != ""
}

func (k Keep) header() nats.Header {
	var header nats.Header
	if k.For > 0 {
		header = nats.Header{
			KeptKeepForHeader: {k.For.String()},
			KeptKeepKeyHeader: {k.Key},
		}
	}
	if k.Receipts || k.Keyed || k.Receipt.ID != "" || !k.Since.IsZero() || k.Origin != "" {
		if header == nil {
			header = make(nats.Header, 7)
		}
		if !k.Since.IsZero() {
			header.Set(KeptSinceHeader, strconv.FormatInt(k.Since.UnixMilli(), 10))
		}
		if k.Receipts {
			header.Set(KeptReceiptsHeader, "true")
		}
		if k.Keyed {
			header.Set(KeptKeyedHeader, "true")
		}
		if k.Receipt.ID != "" {
			header.Set(KeptReceiptIDHeader, k.Receipt.ID)
			header.Set(KeptReceiptKeyHeader, k.Receipt.Key)
			header.Set(KeptReceiptRoleHeader, k.Receipt.Role)
			if k.Receipt.Project != "" {
				header.Set(KeptReceiptProjectHeader, k.Receipt.Project)
			}
		}
		if k.Origin != "" {
			header.Set(native.HeaderOriginSubject, k.Origin)
		}
	}
	return header
}

func ParseKeepFor(raw string) (time.Duration, bool) {
	if raw == "" {
		return 0, false
	}
	duration, err := time.ParseDuration(raw)
	if err != nil || duration < time.Minute || duration > KeptRoleWindowMax || duration%time.Minute != 0 {
		return 0, false
	}
	return duration, true
}

const KeptExpiredSubjectPrefix = KeptTopicPrefix + "expired."

// KeptExpiredSubject names the lane of the notices that a kept message of role expired, or that lane
// of every role for role ">".
func KeptExpiredSubject(role string) string {
	return KeptExpiredSubjectPrefix + role
}

const PublishDedupePrefix = "publish."

// DispatchTakeoverKeyPrefix opens the dedupe key of a takeover's copy of a Dispatch message that went out
// under a PublishDedupePrefix key.
const DispatchTakeoverKeyPrefix = PublishDedupePrefix + "takeover."

type KeptCopyKind uint8

const (
	KeptCopySession KeptCopyKind = iota
	KeptCopyUnanswered
	KeptCopyOutbox
	KeptCopyDispatchDelivery
	KeptCopyDispatchKept
)

func (k KeptCopyKind) IsDispatch() bool {
	return k == KeptCopyOutbox || k == KeptCopyDispatchDelivery || k == KeptCopyDispatchKept
}

func ClassifyKeptCopy(item contracts.Envelope) KeptCopyKind {
	if item.Source == "dispatch" && item.Role == "" {
		if kind := dispatchCopyKind(item.DedupeKey, item.SourceEventID); kind.IsDispatch() {
			return kind
		}
	}
	if item.SourceSession != "" {
		return KeptCopySession
	}
	return KeptCopyUnanswered
}

func ClassifyKeptCopyFor(item contracts.Envelope, keepFor time.Duration) KeptCopyKind {
	kind := ClassifyKeptCopy(item)
	if !kind.IsDispatch() && keepFor > 0 && item.Source == "dispatch" {
		return KeptCopyDispatchKept
	}
	return kind
}

func dispatchCopyKind(dedupeKey, sourceEventID string) KeptCopyKind {
	_, delivers := ParseDispatchPostEventID(sourceEventID)
	switch routeKey := strings.HasPrefix(dedupeKey, PublishDedupePrefix); {
	case routeKey && delivers:
		return KeptCopyDispatchDelivery
	case !routeKey && !delivers:
		return KeptCopyOutbox
	case strings.HasPrefix(dedupeKey, DispatchTakeoverKeyPrefix) && NamesDispatchEvent(sourceEventID):
		return KeptCopyOutbox
	}
	return KeptCopyUnanswered
}

// NamesDispatchEvent reports whether a source event id is the number of an event in Dispatch's store.
func NamesDispatchEvent(sourceEventID string) bool {
	_, err := strconv.ParseUint(sourceEventID, 10, 63)
	return err == nil
}

const dispatchPostEventIDPrefix = "dispatch-post:"

func DispatchPostEventID(post listenerwire.DispatchPost) string {
	return dispatchPostEventIDPrefix + post.Kind + ":" + post.ID
}

func ParseDispatchPostEventID(sourceEventID string) (listenerwire.DispatchPost, bool) {
	rest, ok := strings.CutPrefix(sourceEventID, dispatchPostEventIDPrefix)
	if !ok {
		return listenerwire.DispatchPost{}, false
	}
	kind, id, ok := strings.Cut(rest, ":")
	post := listenerwire.DispatchPost{Kind: kind, ID: id}
	if !ok || !ValidDispatchPost(post) {
		return listenerwire.DispatchPost{}, false
	}
	return post, true
}

func ValidDispatchPost(post listenerwire.DispatchPost) bool {
	if post.Kind != listenerwire.DispatchPostComment && post.Kind != listenerwire.DispatchPostMessage {
		return false
	}
	parsed, err := uuid.Parse(post.ID)
	return err == nil && parsed.String() == post.ID
}

func KeptExpiryMsgID(role string, seq uint64) string {
	return "envoy.kept-expired." + role + "." + strconv.FormatUint(seq, 10)
}

const keptAttemptSeparator = ":attempt:"

func KeptAttemptMsgID(dedupeKey, role string, attempt int) string {
	id := KeptMsgID(dedupeKey, role)
	if attempt <= 1 {
		return id
	}
	return id + keptAttemptSeparator + strconv.Itoa(attempt)
}

// CutKeptMsgID splits an id that KeptAttemptMsgID made for role, whatever its attempt, into its
// dedupe key and what was put behind the id.
func CutKeptMsgID(msgID, role string) (dedupeKey, rest string, ok bool) {
	lane := KeptMsgID("", role)
	at := strings.LastIndex(msgID, lane)
	if at < 0 {
		return "", "", false
	}
	rest = msgID[at+len(lane):]
	if attempt, again := strings.CutPrefix(rest, keptAttemptSeparator); again {
		rest = strings.TrimLeft(attempt, "0123456789")
		if rest == attempt {
			return "", "", false
		}
	}
	return msgID[:at], rest, true
}

func KeptCopyAttempt(msgID, dedupeKey, role string) int {
	rest, ok := strings.CutPrefix(msgID, KeptMsgID(dedupeKey, role))
	if !ok {
		return 1
	}
	digits, ok := strings.CutPrefix(rest, keptAttemptSeparator)
	if !ok {
		return 1
	}
	digits, _, _ = strings.Cut(digits, ":")
	attempt, err := strconv.Atoi(digits)
	if err != nil || attempt < 2 {
		return 1
	}
	return attempt
}

type NoticedCopy struct {
	EventID       string `json:"event_id"`
	SourceEventID string `json:"source_event_id"`
	Role          string `json:"role"`
	DedupeKey     string `json:"dedupe_key"`
	Sequence      uint64 `json:"sequence"`
	KeptAt        int64  `json:"kept_at"`
}

func (c NoticedCopy) CopyKind() KeptCopyKind {
	return dispatchCopyKind(c.DedupeKey, c.SourceEventID)
}

// KeptCopyExpiry is a notice that a kept copy ended undelivered, on its role's expiry subject
// (KeptExpiredSubject). Two writers store it: the listener, which names why in Cause, and Envoy's
// role service, which names why in FinalReason (listenerwire.ReasonExpired, or
// listenerwire.ReasonRecipientRefused where the role's holder took the copy and refused it).
type KeptCopyExpiry struct {
	NoticedCopy
	Attempt            int    `json:"attempt"`
	DroppedAt          int64  `json:"dropped_at"`
	ForwardUnconfirmed bool   `json:"forward_unconfirmed,omitempty"`
	Cause              string `json:"cause,omitempty"`
	Mode               string `json:"mode,omitempty"`
	KeepFor            string `json:"keep_for,omitempty"`
	FinalReason        string `json:"final_reason,omitempty"`
	// keepForUnread is whether the decoded notice holds a keep_for that names no keep time: one
	// that is empty, null, or no string, which KeepFor alone does not tell from a notice that holds
	// no keep_for (NamesKeepFor).
	keepForUnread bool
}

// NamesKeepFor answers whether the notice holds a keep_for, also an empty one, null, or one that is
// no string. Only a notice that holds none was kept for the listener's default window. Such a
// keep_for names no keep time that ParseKeepFor reads.
func (n KeptCopyExpiry) NamesKeepFor() bool {
	return n.KeepFor != "" || n.keepForUnread
}

// UnmarshalJSON decodes the notice's keys as encoding/json does, and records whether a keep_for
// that it holds is empty, null, or no string (NamesKeepFor). A listener of another release can
// write such a keep_for. A keep_for that is no string, such as a number of seconds, decodes as
// one that names no keep time, not as an error: the notice's other keys still name its copy, and
// the copy's keep time is then unknown. An error of another key is answered. This release's
// encoding omits an empty keep_for, so a notice that it encodes decodes as it was.
func (n *KeptCopyExpiry) UnmarshalJSON(data []byte) error {
	type keys KeptCopyExpiry
	var decoded struct {
		keys
		KeepFor json.RawMessage `json:"keep_for"`
	}
	err := json.Unmarshal(data, &decoded)
	*n = KeptCopyExpiry(decoded.keys)
	if decoded.KeepFor == nil {
		return err
	}
	if json.Unmarshal(decoded.KeepFor, &n.KeepFor) != nil {
		n.KeepFor = ""
	}
	n.keepForUnread = n.KeepFor == ""
	return err
}

func (n KeptCopyExpiry) CopyKind() KeptCopyKind {
	kind := dispatchCopyKind(n.DedupeKey, n.SourceEventID)
	if n.KeepFor != "" && kind != KeptCopyDispatchDelivery {
		return KeptCopyDispatchKept
	}
	return kind
}

func (c *Client) PublishKeptCopyExpiry(ctx context.Context, notice KeptCopyExpiry) error {
	data, err := json.Marshal(notice)
	if err != nil {
		return fmt.Errorf("encode the expiry notice of role %s's copy %d: %w", notice.Role, notice.Sequence, err)
	}
	msgID := KeptExpiryMsgID(notice.Role, notice.Sequence)
	subject := KeptExpiredSubject(notice.Role)
	_, err = c.publishStoredRaw(ctx, subject, data, msgIDHeader(c.storageID("kept-expiry", msgID)))
	return err
}
