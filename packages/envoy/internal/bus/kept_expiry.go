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
	For           time.Duration
	Key           string
	Since         time.Time
	Receipts      bool
	Keyed         bool
	Receipt       KeptReceipt
	Origin        string
	Copy          *KeptCopyIdentity
	CopyInvalid   bool
	WriterCopy    *KeptCopyIdentity
	RoleCopy      string
	RoleCopyPlace uint64
	Moved         bool
	On            *LastOn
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
		keep.Keyed, keep.Moved = header.Get(KeptKeyedHeader) == "true", header.Get(native.RoleMoveHeader) != ""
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
	if strings.HasPrefix(subject, contracts.AgentTopicPrefix) {
		keep.RoleCopy = header.Get(RoleCopyHeader)
		keep.RoleCopyPlace, _ = strconv.ParseUint(header.Get(RoleCopyPlaceHeader), 10, 64)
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
	if k.Receipts || k.Keyed || k.Receipt.ID != "" || !k.Since.IsZero() || k.Origin != "" || k.RoleCopy != "" {
		if header == nil {
			header = make(nats.Header, 8)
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
		if k.RoleCopy != "" {
			header.Set(RoleCopyHeader, k.RoleCopy)
			if k.RoleCopyPlace != 0 {
				header.Set(RoleCopyPlaceHeader, strconv.FormatUint(k.RoleCopyPlace, 10))
			}
		}
	}
	if k.On != nil {
		if header == nil {
			header = make(nats.Header, 2)
		}
		k.On.set(header)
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

func (n KeptCopyExpiry) CopyKind() KeptCopyKind {
	kind := dispatchCopyKind(n.DedupeKey, n.SourceEventID)
	if n.KeepFor != "" && kind != KeptCopyDispatchDelivery {
		return KeptCopyDispatchKept
	}
	return kind
}

// PublishKeptCopyExpiry tells Dispatch that a kept copy of a role ended. The write carries the condition that
// WithLastOn put on ctx.
func (c *Client) PublishKeptCopyExpiry(ctx context.Context, notice KeptCopyExpiry) error {
	data, err := json.Marshal(notice)
	if err != nil {
		return fmt.Errorf("encode the expiry notice of role %s's copy %d: %w", notice.Role, notice.Sequence, err)
	}
	msgID := KeptExpiryMsgID(notice.Role, notice.Sequence)
	subject := KeptExpiredSubject(notice.Role)
	_, err = c.publishStoredRaw(ctx, subject, data, withLastOn(ctx, msgIDHeader(c.storageID("kept-expiry", msgID))))
	return err
}
