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
}

const (
	KeptSinceHeader       = "Envoy-Keep-Since"
	KeptReceiptsHeader    = "Envoy-Keep-Receipts"
	KeptReceiptIDHeader   = "Envoy-Receipt-Id"
	KeptReceiptKeyHeader  = "Envoy-Receipt-Key"
	KeptReceiptRoleHeader = "Envoy-Receipt-Role"
)

type KeptReceipt struct {
	ID, Key, Role string
}

func KeepFor(keepFor time.Duration, key string) Keep {
	if keepFor <= 0 {
		return Keep{}
	}
	return Keep{For: keepFor, Key: key}
}

func KeepOf(header nats.Header) Keep {
	keep := Keep{Receipts: header.Get(KeptReceiptsHeader) == "true"}
	if millis, err := strconv.ParseInt(header.Get(KeptSinceHeader), 10, 64); err == nil && millis > 0 {
		keep.Since = time.UnixMilli(millis)
	}
	if receipt := (KeptReceipt{ID: header.Get(KeptReceiptIDHeader), Key: header.Get(KeptReceiptKeyHeader),
		Role: header.Get(KeptReceiptRoleHeader)}); receipt.ID != "" && receipt.Key != "" && receipt.Role != "" {
		keep.Receipt = receipt
	}
	if keepFor, ok := ParseKeepFor(header.Get(KeptKeepForHeader)); ok {
		keep.For, keep.Key = keepFor, header.Get(KeptKeepKeyHeader)
	}
	return keep
}

func (k Keep) header() nats.Header {
	var header nats.Header
	if k.For > 0 {
		header = nats.Header{
			KeptKeepForHeader: {k.For.String()},
			KeptKeepKeyHeader: {k.Key},
		}
	}
	if k.Receipts || k.Receipt.ID != "" || !k.Since.IsZero() {
		if header == nil {
			header = make(nats.Header, 5)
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

const keptAttemptSeparator = ":attempt:"

func KeptAttemptMsgID(dedupeKey, role string, attempt int) string {
	id := KeptMsgID(dedupeKey, role)
	if attempt <= 1 {
		return id
	}
	return id + keptAttemptSeparator + strconv.Itoa(attempt)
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
	// FinalReason is why the copy ended for good, where its writer names one:
	// KeptExpiryFinalReasonExpired, KeptExpiryFinalReasonLost or
	// KeptExpiryFinalReasonRecipientRefused. The listener names one only where its walk takes over
	// a claim of a loss or a refusal that another writer made, and then names that loss or refusal
	// (cmd/listener's keptCopyFinalReason); for its own ends, any of those this type's doc names, it
	// names none. It is an open string: a reader keeps a value it does not know verbatim and decodes
	// the notice as before, and the empty value is left out.
	FinalReason string `json:"final_reason,omitempty"`
	// ReadState is what the writer knows of whether the copy's message was read before it ended:
	// KeptExpiryReadStateUnknown where it cannot tell, as for a message it imported or recovered,
	// and any other string a later writer adds. It is an open string: an absent field is the
	// native path, and a present value, the empty string included, is kept verbatim apart from
	// absence. A present value never shows that nobody read the message, and it decides no
	// outcome. The listener writes none.
	ReadState *string `json:"read_state,omitempty"`
}

const (
	KeptExpiryFinalReasonExpired          = "expired"
	KeptExpiryFinalReasonLost             = "lost"
	KeptExpiryFinalReasonRecipientRefused = "recipient_refused"
)

const KeptExpiryReadStateUnknown = "unknown"

type KeptDaemonNotice = listenerwire.RoleLaneException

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
	_, err = c.publishStoredRaw(ctx, KeptExpiredSubject(notice.Role), data, contextPublishHeaders(ctx, msgIDHeader(msgID)))
	return err
}
