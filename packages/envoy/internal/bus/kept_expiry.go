package bus

import (
	"context"
	"encoding/json"
	"fmt"
	"net/textproto"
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
	Keyed    bool
	Attempt  int
	Receipt  KeptReceipt
	Origin   string
	// OriginDropped runs before each send of a copy that goes out without Origin, since only that
	// header took it past the server's max payload, and is given that copy. No header carries it.
	OriginDropped func(contracts.Envelope)
}

const (
	KeptSinceHeader          = "Envoy-Keep-Since"
	KeptReceiptsHeader       = "Envoy-Keep-Receipts"
	KeptKeyedHeader          = "Envoy-Keep-Keyed"
	KeptAttemptHeader        = "Envoy-Keep-Attempt"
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
	keep := Keep{Receipts: header.Get(KeptReceiptsHeader) == "true", Origin: subject}
	if _, _, kept := ParseKeptRoleSubject(subject); kept {
		keep.Keyed = header.Get(KeptKeyedHeader) == "true"
		keep.Attempt = laterAttempt(header.Get(KeptAttemptHeader))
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
	return keep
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
	if k.Receipts || k.Keyed || k.Attempt > 1 || k.Receipt.ID != "" || !k.Since.IsZero() || k.Origin != "" {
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
		if k.Attempt > 1 {
			header.Set(KeptAttemptHeader, strconv.Itoa(k.Attempt))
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

// RolePublicationID is the publication id that a role send states for its attempt at keeping a
// message for role: dedupeKey itself for the first, and for each later one a clear text that names it.
// Only another publication id is compared with it: KeptAttemptMsgID makes a stored copy's message id,
// whose form may differ.
func RolePublicationID(dedupeKey, role string, attempt int) string {
	if attempt <= 1 {
		return dedupeKey
	}
	return laterPublicationPrefix(dedupeKey, role) + strconv.Itoa(attempt)
}

// RolePublicationAttempt is the attempt, 1 for the first, that publicationID names at keeping the
// message of dedupeKey for role, where stated is the attempt that the request states beside it, or 0
// for none. A later attempt's id counts without a stated one, since a sender can leave it out. It is
// 0 where the id is not the exact text of RolePublicationID, or names another attempt than stated.
// Only Dispatch may make a later attempt, which the caller checks.
func RolePublicationAttempt(publicationID, dedupeKey, role string, stated int) int {
	if publicationID == dedupeKey {
		if stated != 0 {
			return 0
		}
		return 1
	}
	digits, later := strings.CutPrefix(publicationID, laterPublicationPrefix(dedupeKey, role))
	attempt := laterAttempt(digits)
	if !later || digits != strconv.Itoa(attempt) || stated != 0 && stated != attempt {
		return 0
	}
	return attempt
}

func laterPublicationPrefix(dedupeKey, role string) string {
	return dedupeKey + ":" + KeptRoleSubject(role) + ":attempt:"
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

// KeptCopyAttempt is the attempt that a stored copy was kept for, as its KeptAttemptHeader names it.
// A first attempt, an older release or size fitting can leave that header absent;
// the clear stored id then names the attempt. NATS strips outer ASCII white space and changes CR
// and LF to spaces in Nats-Msg-Id, which holds that id, and changes neither KeptAttemptHeader nor
// the envelope's key.
func KeptCopyAttempt(stored StoredMessage, dedupeKey, role string) int {
	if stored.Keep.Attempt > 1 {
		return stored.Keep.Attempt
	}
	return max(attemptInKeptMsgID(stored.MsgID, dedupeKey, role), 1)
}

func attemptInKeptMsgID(msgID, dedupeKey, role string) int {
	digits, named := strings.CutPrefix(storedHeaderValue(msgID), storedHeaderValue(KeptMsgID(dedupeKey, role)+keptAttemptSeparator))
	if !named {
		return 0
	}
	digits, _, _ = strings.Cut(digits, ":")
	return laterAttempt(digits)
}

var headerLineBreaks = strings.NewReplacer("\r", " ", "\n", " ")

func storedHeaderValue(value string) string {
	return headerLineBreaks.Replace(textproto.TrimString(value))
}

func laterAttempt(digits string) int {
	attempt, err := strconv.Atoi(digits)
	if err != nil || attempt < native.RoleAttemptMin {
		return 0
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
