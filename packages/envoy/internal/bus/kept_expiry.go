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

// KeptRoleWindowMax is the longest keep window Dispatch can ask the listener to use; a Legion
// daemon's token may ask for no more than the default hour (cmd/listener, parseKeepFor). The
// listener checks the request against these bounds and reads back only headers within this one.
const KeptRoleWindowMax = 3 * time.Hour

// KeptKeepForHeader carries the duration Dispatch or a Legion daemon asked the listener to keep a
// role message for, on both a kept copy and a frame stored for a holder without changing the
// envelope.
const KeptKeepForHeader = "Envoy-Keep-For"

// KeptKeepKeyHeader carries the send's own dedupe key so its expiry notice can name it even
// when a takeover gives the stored copy a different key.
const KeptKeepKeyHeader = "Envoy-Keep-Key"

// Keep is the requested keep time and the send's original dedupe key; whether the send's sender
// asked for receipts (Receipts); and, on a frame the listener forwards to a role's holder, the
// receipt that frame owes the sender (Receipt). Its zero value selects the default keep window,
// asks for no receipt and writes no header.
type Keep struct {
	For time.Duration
	Key string
	// Since is when the message was first kept or stored for a holder, on a copy a takeover made
	// of a frame and on each frame the listener forwards from a kept lane (KeptSinceHeader): the
	// copy's keep window counts from it, not from the copy's own store time, so a message that
	// moves from holder to holder ends within one window of its publish. The zero time is the
	// copy's own store time.
	Since time.Time
	// Receipts says the send's sender asked to be told when a session takes its message: the
	// listener sets it only for a publish a Legion daemon's own broker token made under its own
	// session (cmd/listener's daemonCaller), which the daemon's notice core reads. It travels on
	// the kept copy, on each frame forwarded to a holder and on a takeover's copy of such a frame
	// (KeptReceiptsHeader), so every later forward of the message owes a receipt too.
	Receipts bool
	// Receipt is the receipt a forwarded frame owes, which the session relay that sends the frame
	// to the holder's session sends once that session answers the frame done (cmd/listener's
	// settleOwedReceipt), on the sender's report subject (LegionReportSubject); zero for every
	// other message.
	Receipt KeptReceipt
}

// KeptSinceHeader carries Keep.Since in Unix milliseconds; KeptReceiptsHeader marks a stored
// message whose sender asked for receipts (Keep.Receipts); and KeptReceiptIDHeader,
// KeptReceiptKeyHeader and KeptReceiptRoleHeader carry the receipt a frame forwarded to a role's
// holder owes (KeptReceipt). Each travels without changing the envelope.
const (
	KeptSinceHeader       = "Envoy-Keep-Since"
	KeptReceiptsHeader    = "Envoy-Keep-Receipts"
	KeptReceiptIDHeader   = "Envoy-Receipt-Id"
	KeptReceiptKeyHeader  = "Envoy-Receipt-Key"
	KeptReceiptRoleHeader = "Envoy-Receipt-Role"
)

// KeptReceipt is the receipt a frame forwarded to a role's holder owes the message's sender once
// the holder's session answered the frame done to the relay that sent it, a kept lane's forward
// and the publish route's own forward alike: ID, the receipt's dedupe key and message id, which
// names the message and the holder, so the stream holds one receipt for them however many relays
// send it; Key, the dedupe key the sender gave the message; and Role, the role it was sent to.
// The zero KeptReceipt is no receipt.
type KeptReceipt struct {
	ID, Key, Role string
}

// KeepFor pairs a positive keep time with the send's original dedupe key. It returns the default
// keep without a key when the duration is zero or negative.
func KeepFor(keepFor time.Duration, key string) Keep {
	if keepFor <= 0 {
		return Keep{}
	}
	return Keep{For: keepFor, Key: key}
}

// KeepOf reads the keep time and original dedupe key from a stored message's headers, when the
// message was first kept, whether its sender asked for receipts, and the receipt the message owes
// where the headers name one with all three of its fields. With no usable keep time, it returns
// the default keep and ignores the key.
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

// header encodes the keep time and the send's original key, when the message was first kept, the
// sender's ask for receipts and the receipt the message owes, or no headers for a default keep
// that names none of them.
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

// ParseKeepFor reads a Go duration in whole minutes from one minute through KeptRoleWindowMax,
// from either a request or a stored message's header. It returns zero and false when the duration
// cannot be used.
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

// KeptExpiredSubjectPrefix begins the expiry notice of every role (KeptExpiredSubject): what
// Dispatch's outbox reads all of them by, from the stream sequence it last read
// (internal/dispatch/outbox, readKeptExpiries). It lies under KeptTopicPrefix, so the stream
// carries it as one of the listener's own lanes: no consumer filter takes it, no session may
// register an interest reaching it, the publish route refuses a topic under it, and only a NATS
// user whose grant publishes every notification topic - a listener's - can write it
// (natsgrant.listenerGrant).
const KeptExpiredSubjectPrefix = KeptTopicPrefix + "expired."

// KeptExpiredSubject is the subject of notices for copies on a role's kept lane that Dispatch
// answers for. The listener writes a notice when the copy expires, meets a terminal key
// conflict, or the holder cannot take its delivery mode.
func KeptExpiredSubject(role string) string {
	return KeptExpiredSubjectPrefix + role
}

// PublishDedupePrefix opens every dedupe key the listener's publish route makes for a request that
// chose none: publish.<a new id>, or publish.<the request's idempotency_key> (cmd/listener,
// publishHandler). The route refuses a dedupe key chosen for an envelope with source dispatch, so
// every copy it keeps of a dispatch envelope carries the prefix, and a takeover's copy of such a
// message keeps it in its own key (cmd/listener, takenFrameDedupeKey). Dispatch's outbox keeps
// its copies under keys of its own, dispatch-<id> or a mention's key, which never begin with it,
// so the prefix tells a copy the route kept from one the outbox kept (ClassifyKeptCopy).
const PublishDedupePrefix = "publish."

// KeptCopyKind is who answers for a copy on a role's kept lane that ends with no session taking
// it, and so what the listener's walk does at its end (ClassifyKeptCopy).
type KeptCopyKind uint8

const (
	// KeptCopySession is a copy the listener kept whose publish named a source session, which the
	// walk sends the copy's dead letter.
	KeptCopySession KeptCopyKind = iota
	// KeptCopyUnanswered is a copy the listener kept whose publish named no source session: no
	// one hears of its end, and the walk's line for that end is an ERROR. The publish route
	// refuses this copy for a role with no live holder by default (cmd/listener, roleSend.noHolder).
	// Old-daemon compatibility mode can keep it. The send route still refuses it for a send
	// Dispatch marked with its role (handOffOrKeepRoleSend). A message published straight onto
	// the role's subject, or a marked send kept for a session that holds the role live, can leave one.
	KeptCopyUnanswered
	// KeptCopyOutbox is a copy Dispatch's outbox kept for a role-routed event, under a key of its
	// own and the event's decimal id as its source event id. The walk ends it with an expiry
	// notice, and Dispatch's outbox keeps the event again or records it undelivered. It raises no
	// wake, as the outbox's own keep raises none.
	KeptCopyOutbox
	// KeptCopyDispatchDelivery is a copy of Dispatch's delivery of a post that the publish route
	// kept for a role's first holder (DispatchPostEventID). The walk ends it with an expiry notice,
	// and Dispatch settles the delivery's attempts the copy carried. It is the listener's own copy
	// otherwise: the route raised the role's wake as it kept it.
	KeptCopyDispatchDelivery
	// KeptCopyDispatchKept is a copy the listener kept for a time Dispatch's principal chose: a
	// copy with a keep time whose source is dispatch, which only Dispatch's principal can send. The
	// walk ends it with an expiry notice naming the send's dedupe key. The notice carries KeepFor so
	// its reader can identify this kind of copy without matching an outbox event or a Dispatch post.
	// A copy a Legion daemon's token asked a keep time for is no copy of Dispatch's: it is judged by
	// its envelope alone (ClassifyKeptCopy), a session copy of the daemon's own session.
	KeptCopyDispatchKept
)

// IsDispatch reports whether k is one of the copies Dispatch answers for (KeptCopyOutbox,
// KeptCopyDispatchDelivery or KeptCopyDispatchKept), whose end a walk tells Dispatch with
// an expiry notice.
func (k KeptCopyKind) IsDispatch() bool {
	return k == KeptCopyOutbox || k == KeptCopyDispatchDelivery || k == KeptCopyDispatchKept
}

// ClassifyKeptCopy is the kind of item, a copy on a role's kept lane, by its envelope alone.
// It is the one rule ClassifyKeptCopyFor uses unless a keep duration under Dispatch's source makes
// the copy Dispatch's. A copy whose source is dispatch and that carries no role mark
// (contracts.Envelope.Role) is Dispatch's when its dedupe key and source event id agree on
// which of Dispatch's copies it is (dispatchCopyKind). Every other copy is the listener's:
// a send Dispatch's API marked with its role (the send route kept it, or a takeover copied it
// from its holder's subject), and every copy from any other source, a Legion daemon's copy kept
// for its keep time among them. It is KeptCopySession when it names a source session and
// KeptCopyUnanswered when it names none.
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

// ClassifyKeptCopyFor is the one rule every listener reader of a kept copy decides its kind
// by: the walk, the keep's expiry reports and the wake scan. The send routes use it before a
// copy is stored. A copy's kind is its owner's: a positive keep duration makes a copy
// KeptCopyDispatchKept only when its source is dispatch, which only Dispatch's principal can send,
// and ClassifyKeptCopy did not already identify a copy Dispatch answers for. Every other copy, a
// Legion daemon's copy kept for a time its token asked among them, is the kind its envelope gives.
// A reader of the expiry notice makes the corresponding decision (KeptCopyExpiry.CopyKind).
func ClassifyKeptCopyFor(item contracts.Envelope, keepFor time.Duration) KeptCopyKind {
	kind := ClassifyKeptCopy(item)
	if !kind.IsDispatch() && keepFor > 0 && item.Source == "dispatch" {
		return KeptCopyDispatchKept
	}
	return kind
}

// dispatchCopyKind is which of Dispatch's copies a dispatch copy's dedupe key and source event id
// name, when the two agree on one:
//
//   - KeptCopyDispatchDelivery: the key begins with PublishDedupePrefix, and the source event id
//     names a post (ParseDispatchPostEventID), which only the publish route writes, from
//     Dispatch's own principal;
//   - KeptCopyOutbox: the key does not begin with PublishDedupePrefix, and the source event id
//     names no post.
//
// A key and a source event id that disagree - a key of the outbox's beside a post's source event
// id, or a key of the route's beside none - name neither, and answer KeptCopyUnanswered, which is
// none of Dispatch's (IsDispatch), so no copy is told to Dispatch as an outbox copy by one reader
// and as a delivery by another. It is the one rule both a copy (ClassifyKeptCopy) and a notice of
// one (KeptCopyExpiry.CopyKind) are judged by.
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

// dispatchPostEventIDPrefix begins the source_event_id of the envelope of a role publish that
// delivers a Dispatch post (DispatchPostEventID).
const dispatchPostEventIDPrefix = "dispatch-post:"

// DispatchPostEventID is the source_event_id the listener's publish route writes into the envelope
// it builds for a role publish that delivers post (listenerwire.PublishRequest.DispatchPost, which
// the route takes from Dispatch's own verified principal alone): dispatch-post:<kind>:<id>. No
// other writer of that route produces it - every other envelope the route builds carries a new id
// of 32 hex digits (contracts.MessageEnvelope, internal/id) - and Dispatch's outbox writes its
// event's decimal id there. So a kept copy that carries it under the route's key is a delivery of
// Dispatch's the route kept (KeptCopyDispatchDelivery), and the expiry notice of that copy
// (KeptCopyExpiry) names the post by it, which Dispatch's outbox reads back
// (ParseDispatchPostEventID) to settle the attempts of that post the copy carried. The envelope
// gains no field for it: the envelope's schema takes none
// (packages/contracts/schemas/envelope.schema.json), and the plugins that read envelopes only
// carry this one. post is one ValidDispatchPost takes, which the route checks first.
func DispatchPostEventID(post listenerwire.DispatchPost) string {
	return dispatchPostEventIDPrefix + post.Kind + ":" + post.ID
}

// ParseDispatchPostEventID is the post a source_event_id in DispatchPostEventID's form names, and
// whether it is in that form: the prefix, then a kind and an id ValidDispatchPost takes, so every
// id it takes is the one spelling DispatchPostEventID writes for its post. An outbox event's
// decimal id, and every id the publish route mints for anything else, is in no such form. A
// Dispatch of an earlier release reads a notice carrying it as one whose source event id is no
// event id of its own (it is not a number), and passes it over with one Error line and its cursor
// moved past it (internal/dispatch/outbox, recordKeptExpiry).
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

// ValidDispatchPost reports whether post names a Dispatch post a role publish may deliver: its kind
// is listenerwire.DispatchPostComment or listenerwire.DispatchPostMessage, and its id a UUID in its
// canonical lower-case form, the one Dispatch's store writes.
func ValidDispatchPost(post listenerwire.DispatchPost) bool {
	if post.Kind != listenerwire.DispatchPostComment && post.Kind != listenerwire.DispatchPostMessage {
		return false
	}
	parsed, err := uuid.Parse(post.ID)
	return err == nil && parsed.String() == post.ID
}

// KeptExpiryMsgID is the Nats-Msg-Id of the expiry notice of the copy stored at seq on role's
// kept lane: envoy.kept-expired.<role>.<seq>, which no other copy has. Every listener whose walk
// drops that copy, and every walk that takes over the claim of one that did, stores the notice
// under it, so the stream holds one notice for each copy, as a dead letter is held once.
func KeptExpiryMsgID(role string, seq uint64) string {
	return "envoy.kept-expired." + role + "." + strconv.FormatUint(seq, 10)
}

// keptAttemptSeparator joins a kept copy's message id to its attempt (KeptAttemptMsgID).
const keptAttemptSeparator = ":attempt:"

// KeptAttemptMsgID is the Nats-Msg-Id Dispatch's outbox keeps the attempt'th copy of a role-routed
// event under, whose dedupe key is dedupeKey, on role's kept lane. The first keep is KeptMsgID,
// the id the listener keeps the same message under, so the two writers of the lane still store one
// copy of it. A later keep - the outbox keeping the event again after its copy's hour ended with
// no session taking it (internal/dispatch/outbox, keepExpiredCopiesAgain) - adds the attempt,
// since the stream's duplicate window spans the whole retained lifetime of a message
// (streamDuplicateWindow) and would otherwise take the new copy for the one it already holds and
// store nothing. The copy's envelope keeps its own dedupe key, so a holder that already took an
// earlier copy drops the later one. The listener reads the attempt back from the stored copy's id
// (KeptCopyAttempt).
func KeptAttemptMsgID(dedupeKey, role string, attempt int) string {
	id := KeptMsgID(dedupeKey, role)
	if attempt <= 1 {
		return id
	}
	return id + keptAttemptSeparator + strconv.Itoa(attempt)
}

// KeptCopyAttempt is the attempt a copy stored on role's kept lane under msgID was kept for, whose
// envelope's dedupe key is dedupeKey: the one KeptAttemptMsgID wrote into the id, and 1 for every
// other id - the first keep, the listener's own keep, a takeover's copy under a key of its own, and
// a copy an earlier outbox kept before it named attempts.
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

// KeptCopyExpiry is the body of an expiry notice (KeptExpiredSubject): a copy on Role's kept lane
// that Dispatch answers for ended with no session taking it, and a listener's walk dropped it -
// because its keep window ended, because it met a terminal key conflict, or because the
// holder could not take its delivery mode. It names the copy's envelope by EventID and
// SourceEventID: for an outbox copy, the outbox's own event id, which Dispatch reopens the
// event's delivery to the role by; for a delivery's copy, the post it delivers (DispatchPostEventID), whose attempts that
// copy carried Dispatch settles undelivered - the Attempt it was kept for (KeptCopyAttempt), its
// DedupeKey, the stream Sequence it was stored at on the kept lane, which is where Dispatch reads
// the copy back, the Unix-millisecond times its message was first kept (KeptAt: the copy's store
// time, or for a takeover's copy the time the frame it copied was first kept, Keep.Since) and the
// walk dropped it (DroppedAt), and ForwardUnconfirmed, whether a walk claimed the copy to forward
// it and no walk confirmed that forward, so the copy may have reached the session that held the
// role then.
//
// A notice's own id is its Nats-Msg-Id header (KeptExpiryMsgID for the listener's), which a
// reader applies whole, never a field of this body: DedupeKey stays the copy's own message's key.
//
// It lives here, as KeptRoleCursor does, because the listener writes it and Dispatch's outbox
// reads it: a body each spelled out for itself would decode a drifted tag as zero.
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
	// KeepFor is the duration Dispatch asked the listener to keep this copy for, if it asked
	// for one. The notice reader uses it to distinguish a copy kept on Dispatch's request from
	// an outbox copy that owns no post delivery (CopyKind). Earlier Dispatch builds ignore it. No
	// notice is written for a copy a Legion daemon asked a keep time for, which is no copy of
	// Dispatch's (ClassifyKeptCopyFor).
	KeepFor string `json:"keep_for,omitempty"`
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

// The final reasons a KeptCopyExpiry names (KeptCopyExpiry.FinalReason): the copy's keep window
// ended with no session taking it, the copy was lost, or its recipient refused it.
const (
	KeptExpiryFinalReasonExpired          = "expired"
	KeptExpiryFinalReasonLost             = "lost"
	KeptExpiryFinalReasonRecipientRefused = "recipient_refused"
)

// KeptExpiryReadStateUnknown is the read state of a notice whose writer cannot tell whether the
// message was read before it ended (KeptCopyExpiry.ReadState, listenerwire.RoleLaneException's
// ReadState).
const KeptExpiryReadStateUnknown = "unknown"

// KeptDaemonNotice is the body of a stored notice to a project's daemon (KeptDaemonSubject): the
// listener's report of a role message it did not deliver (listenerwire.RoleLaneException), one
// body for both, so the daemon reads a stored notice as it reads that report. The notice's own id
// is its Nats-Msg-Id header, and the body's DedupeKey stays the original message's.
type KeptDaemonNotice = listenerwire.RoleLaneException

// CopyKind is the kind of copy n names. The dedupe key and source event id name a Dispatch
// post delivery under the same rule ClassifyKeptCopy applies (dispatchCopyKind). Otherwise a
// notice that carries KeepFor names the copy the listener kept at Dispatch's request
// (KeptCopyDispatchKept). Without that field the same key and source event id rule gives
// KeptCopyOutbox when they name an outbox copy and KeptCopyUnanswered when they do not agree.
// Readers of a notice can judge its kind here, so the listener and Dispatch's outbox do not
// mistake a request's copy for a post delivery or an outbox copy.
func (n KeptCopyExpiry) CopyKind() KeptCopyKind {
	kind := dispatchCopyKind(n.DedupeKey, n.SourceEventID)
	if n.KeepFor != "" && kind != KeptCopyDispatchDelivery {
		return KeptCopyDispatchKept
	}
	return kind
}

// PublishKeptCopyExpiry stores notice on its role's expiry subject (KeptExpiredSubject) under the
// copy's own message id (KeptExpiryMsgID), within ctx's bound as every stored publish is. A
// notice the stream already holds under that id is no error. Its refusals are those of every raw
// stored write (publishStoredRaw, sendStored): ErrPublishDenied, ErrTooLarge, ErrStreamFull, and a
// failure that wraps ErrUnacknowledged when the stream may hold the notice.
func (c *Client) PublishKeptCopyExpiry(ctx context.Context, notice KeptCopyExpiry) error {
	data, err := json.Marshal(notice)
	if err != nil {
		return fmt.Errorf("encode the expiry notice of role %s's copy %d: %w", notice.Role, notice.Sequence, err)
	}
	msgID := KeptExpiryMsgID(notice.Role, notice.Sequence)
	_, err = c.publishStoredRaw(ctx, KeptExpiredSubject(notice.Role), data, msgIDHeader(msgID))
	return err
}
