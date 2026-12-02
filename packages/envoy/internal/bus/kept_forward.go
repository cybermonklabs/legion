package bus

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/nats-io/nats.go"
)

// KeptForwardedSubjectPrefix begins the forward notice of every role (KeptForwardedSubject): what
// Dispatch's outbox reads all of them by, from the stream sequence it last read
// (internal/dispatch/outbox, readKeptForwards). It lies under KeptTopicPrefix, as the expiry
// notices do (KeptExpiredSubjectPrefix), so the stream carries it as one of the listener's own
// lanes: no consumer filter takes it, no session may register an interest reaching it, the publish
// route refuses a topic under it, and only a NATS user whose grant publishes every notification
// topic - a listener's - can write it.
const KeptForwardedSubjectPrefix = KeptTopicPrefix + "forwarded."

// KeptForwardedSubject is the subject of the notices of copies on role's kept lane of Dispatch's
// delivery of a post (KeptCopyDispatchDelivery) that a listener's walk forwarded to the session
// that holds the role.
func KeptForwardedSubject(role string) string {
	return KeptForwardedSubjectPrefix + role
}

// KeptForwardedMsgID is the Nats-Msg-Id of the forward notice of the copy stored at seq on role's
// kept lane: envoy.kept-forwarded.<role>.<seq>, which no other copy has. A walk that forwards the
// copy again - a walk that ended between the notice and its cursor's confirm leaves the copy to
// the next one - stores the notice under the same id, so the stream holds one notice for each
// copy, as it holds one expiry notice for each (KeptExpiryMsgID).
func KeptForwardedMsgID(role string, seq uint64) string {
	return "envoy.kept-forwarded." + role + "." + strconv.FormatUint(seq, 10)
}

// KeptCopyForwarded is the body of a forward notice (KeptForwardedSubject): a copy on Role's kept
// lane of Dispatch's delivery of a post (KeptCopyDispatchDelivery) reached the session that holds
// the role, Session, which a listener's walk forwarded it to, or which had taken it already. It
// names the copy's envelope by EventID, the envelope id every attempt of the post the copy carried
// records, and the post by SourceEventID (DispatchPostEventID), with the copy's DedupeKey, the
// stream Sequence it was stored at on the kept lane, which is where Dispatch reads the copy back,
// and the Unix-millisecond times the stream stored it (KeptAt) and the walk forwarded it
// (ForwardedAt). Dispatch's outbox settles each attempt of the post the copy carried that is still
// queued for the role as delivered to Session.
//
// It lives here, as KeptCopyExpiry does, because the listener writes it and Dispatch's outbox
// reads it: a body each spelled out for itself would decode a drifted tag as zero.
type KeptCopyForwarded struct {
	EventID       string `json:"event_id"`
	SourceEventID string `json:"source_event_id"`
	Role          string `json:"role"`
	Session       string `json:"session"`
	DedupeKey     string `json:"dedupe_key"`
	Sequence      uint64 `json:"sequence"`
	KeptAt        int64  `json:"kept_at"`
	ForwardedAt   int64  `json:"forwarded_at"`
}

// CopyKind is the kind of copy n names, by the one rule a copy and an expiry notice are judged by
// (dispatchCopyKind): KeptCopyDispatchDelivery for a notice of a copy of Dispatch's delivery of a
// post, the one kind a listener stores a forward notice of, and another kind for any other notice.
func (n KeptCopyForwarded) CopyKind() KeptCopyKind {
	return dispatchCopyKind(n.DedupeKey, n.SourceEventID)
}

// PublishKeptCopyForwarded stores notice on its role's forward subject (KeptForwardedSubject) under
// the copy's own message id (KeptForwardedMsgID), within ctx's bound as every stored publish is. A
// notice the stream already holds under that id is no error. Its refusals are those of every raw
// stored write (publishStoredRaw, sendStored): ErrPublishDenied, ErrTooLarge, ErrStreamFull, and a
// failure that wraps ErrUnacknowledged when the stream may hold the notice.
func (c *Client) PublishKeptCopyForwarded(ctx context.Context, notice KeptCopyForwarded) error {
	data, err := json.Marshal(notice)
	if err != nil {
		return fmt.Errorf("encode the forward notice of role %s's copy %d: %w", notice.Role, notice.Sequence, err)
	}
	_, err = c.publishStoredRaw(ctx, KeptForwardedSubject(notice.Role), data, nats.MsgId(KeptForwardedMsgID(notice.Role, notice.Sequence)))
	return err
}
