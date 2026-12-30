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

const KeptKeepForHeader = "Envoy-Keep-For"

const KeptKeepKeyHeader = "Envoy-Keep-Key"

type Keep struct {
	For      time.Duration
	Key      string
	Since    time.Time
	Receipts bool
	Receipt  KeptReceipt
	Origin   string
	// Unconfirmed is whether a forward of the copy may have reached a holder before the copy went to WaitingItemsBucket. The
	// lane's cursor says so of a copy that never left the lane.
	Unconfirmed bool
	// OriginDropped runs before each send of a copy that goes out without Origin, since only that
	// header took it past the server's max payload, and is given that copy. No header carries it.
	OriginDropped func(contracts.Envelope)
}

const (
	KeptSinceHeader          = "Envoy-Keep-Since"
	KeptReceiptsHeader       = "Envoy-Keep-Receipts"
	KeptReceiptIDHeader      = "Envoy-Receipt-Id"
	KeptReceiptKeyHeader     = "Envoy-Receipt-Key"
	KeptReceiptRoleHeader    = "Envoy-Receipt-Role"
	KeptReceiptProjectHeader = "Envoy-Receipt-Project"
	KeptUnconfirmedHeader    = "Envoy-Keep-Unconfirmed"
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
	keep := Keep{Receipts: header.Get(KeptReceiptsHeader) == "true", Unconfirmed: header.Get(KeptUnconfirmedHeader) == "true", Origin: subject}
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
	if origin := header.Get(native.HeaderOriginSubject); ConcreteSubject(origin) && originHeaderTrusted(subject) {
		keep.Origin = origin
	}
	return keep
}

func originHeaderTrusted(subject string) bool {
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
	if k.Receipts || k.Receipt.ID != "" || !k.Since.IsZero() || k.Origin != "" {
		if header == nil {
			header = make(nats.Header, 6)
		}
		if !k.Since.IsZero() {
			header.Set(KeptSinceHeader, strconv.FormatInt(k.Since.UnixMilli(), 10))
		}
		if k.Receipts {
			header.Set(KeptReceiptsHeader, "true")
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
	}
	return KeptCopyUnanswered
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

const keptWaitedSeparator = ":waited:"

// OriginalKeptMsgID leaves out the nonce of a copy that waited, so that its attempt and its mark of a taken or withdrawn
// forward read as before. Only a nonce at the end is one, since a sender's key, which stands before the lane's subject, can
// hold the same words.
func OriginalKeptMsgID(msgID string) string {
	at := strings.LastIndex(msgID, keptWaitedSeparator)
	if at < 0 {
		return msgID
	}
	nonce := msgID[at+len(keptWaitedSeparator):]
	if len(nonce) != 32 || strings.Trim(nonce, "0123456789abcdef") != "" {
		return msgID
	}
	return msgID[:at]
}

// WaitedKeptMsgID gives a copy whose old id the stream still knows a new one without changing which attempt it carries.
func WaitedKeptMsgID(msgID, nonce string) string {
	return OriginalKeptMsgID(msgID) + keptWaitedSeparator + nonce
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
// dedupe key and what was put behind the id. The nonce of a copy that waited is no part of either.
func CutKeptMsgID(msgID, role string) (dedupeKey, rest string, ok bool) {
	msgID = OriginalKeptMsgID(msgID)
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
	msgID = OriginalKeptMsgID(msgID)
	rest, ok := strings.CutPrefix(msgID, KeptMsgID(dedupeKey, role))
	if !ok {
		return 1
	}
	digits, ok := strings.CutPrefix(rest, keptAttemptSeparator)
	if !ok {
		return 1
	}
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

func (c *Client) PublishKeptCopyExpiry(ctx context.Context, notice KeptCopyExpiry) error {
	data, err := json.Marshal(notice)
	if err != nil {
		return fmt.Errorf("encode the expiry notice of role %s's copy %d: %w", notice.Role, notice.Sequence, err)
	}
	msgID := KeptExpiryMsgID(notice.Role, notice.Sequence)
	_, err = c.publishStoredRaw(ctx, KeptExpiredSubject(notice.Role), data, msgIDHeader(msgID))
	return err
}
