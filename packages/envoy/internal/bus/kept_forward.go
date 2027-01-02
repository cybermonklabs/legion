package bus

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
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
// names the copy (NoticedCopy), whose EventID is the envelope id every attempt of the post the
// copy carried records and whose SourceEventID names the post (DispatchPostEventID), and adds the
// Unix-millisecond time the walk forwarded it (ForwardedAt). Dispatch's outbox settles each
// attempt of the post the copy carried that is still queued for the role as delivered to Session.
//
// It lives here, as KeptCopyExpiry does, because the listener writes it and Dispatch's outbox
// reads it: a body each spelled out for itself would decode a drifted tag as zero.
type KeptCopyForwarded struct {
	NoticedCopy
	Session     string `json:"session"`
	ForwardedAt int64  `json:"forwarded_at"`
}

// PublishKeptCopyForwarded stores notice on its role's forward subject (KeptForwardedSubject) under
// the copy's own message id (KeptForwardedMsgID), or, for a client that holds the message id key,
// under the storage id derived from it, as PublishKeptCopyExpiry stores an expiry notice; within
// ctx's bound as every stored publish is. A notice the stream already holds under that id is no
// error. Its refusals are those of every raw stored write (publishStoredRaw, sendStored):
// ErrPublishDenied, ErrTooLarge, ErrStreamFull, and a failure that wraps ErrUnacknowledged when the
// stream may hold the notice.
func (c *Client) PublishKeptCopyForwarded(ctx context.Context, notice KeptCopyForwarded) error {
	data, err := json.Marshal(notice)
	if err != nil {
		return fmt.Errorf("encode the forward notice of role %s's copy %d: %w", notice.Role, notice.Sequence, err)
	}
	msgID := c.storageID("kept-forwarded", KeptForwardedMsgID(notice.Role, notice.Sequence))
	_, err = c.publishStoredRaw(ctx, KeptForwardedSubject(notice.Role), data, msgIDHeader(msgID))
	return err
}
