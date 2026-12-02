package api

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// deliveryIntentInsert is one row a delivery writer inserts into delivery_intents in its own
// transaction (dispatch://INFRA-7343, plan v9 W2 and W3).
type deliveryIntentInsert struct {
	postKind      string
	postID        string
	target        string
	attempt       int
	eventOwner    string
	addressee     string
	reason        string
	delivery      string
	connectedOnly bool
	dedupeID      string
}

// intentAddressee is the addressee a route target names: the session id of session:<id> or the
// role token of role:<name>.
func intentAddressee(target string) string {
	if role, ok := strings.CutPrefix(target, "role:"); ok {
		return role
	}
	return strings.TrimPrefix(target, "session:")
}

// mentionForTarget builds the mention shape a comment create or edit stores in comment_mentions,
// its event payload and its answer: resolved_session_id names the session for a session: target
// and is nil for a role: target, whose holder the relay resolves at delivery.
func mentionForTarget(target, delivery string) model.Mention {
	var sessionID *string
	if id, ok := strings.CutPrefix(target, "session:"); ok && id != "" {
		sessionID = &id
	}
	return model.Mention{Target: target, Delivery: delivery, SessionID: sessionID}
}

// commentEventOwnerKey is the ordering owner key of comment's events: issue:<key> or artifact:<id>.
func commentEventOwnerKey(comment model.Comment) string {
	switch {
	case comment.IssueKey != nil:
		return "issue:" + *comment.IssueKey
	case comment.ArtifactID != nil:
		return "artifact:" + *comment.ArtifactID
	}
	return ""
}

// messageEventOwnerKey is the ordering owner key of message's events: issue:<key> for an issue
// message, or agent:<session> for a direct message or broadcast copy.
func messageEventOwnerKey(message model.Message, target string) string {
	if message.IssueKey != nil {
		return "issue:" + *message.IssueKey
	}
	return "agent:" + intentAddressee(target)
}

// queueLatestEventDeliveryIntent queues one delivery_intents insert on b right after the post's
// event append, naming that event as store.LatestEventID and taking its seq from that row, with
// claimed_at = now() matching the attempt row inserted in the same transaction. The inserted
// intent's id is appended to ids when the batch runs.
func queueLatestEventDeliveryIntent(b *store.WriteBatch, intent deliveryIntentInsert, ids *[]string) {
	b.Queue("insert delivery intent", `
		insert into delivery_intents (
			post_kind, post_id, target, attempt, event_id, event_owner, event_seq,
			addressee, reason, delivery, connected_only, dedupe_id, claimed_at
		)
		select
			$1, $2, $3, $4, e.id, $5, e.seq,
			$6, $7, $8, $9, $10, now()
		from events e
		where e.id = `+store.LatestEventID+`
		returning id::text
	`,
		intent.postKind, intent.postID, intent.target, intent.attempt, intent.eventOwner,
		intent.addressee, intent.reason, intent.delivery, intent.connectedOnly, intent.dedupeID,
	).QueryRow(func(row pgx.Row) error {
		var id string
		if err := row.Scan(&id); err != nil {
			return err
		}
		*ids = append(*ids, id)
		return nil
	})
}

// insertDeliveryIntentTx inserts a Retry's delivery intent in tx unless that attempt already has
// one (unique (post_kind, post_id, target, attempt)). When the attempt already holds a pending
// intent (a resumed attempt), its claimed_at is moved to match the attempt's new claim and its
// next_attempt_at is cleared so the relay picks it up at once. inserted is true only when this
// transaction inserted a new row, in which case id is that row's id.
func insertDeliveryIntentTx(
	ctx context.Context, tx pgx.Tx, intent deliveryIntentInsert, eventID *int64, eventSeq int64, claimedAt time.Time,
) (id string, inserted bool, err error) {
	err = tx.QueryRow(ctx, `
		insert into delivery_intents (
			post_kind, post_id, target, attempt, event_id, event_owner, event_seq,
			addressee, reason, delivery, connected_only, dedupe_id, claimed_at
		)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
		on conflict (post_kind, post_id, target, attempt) do nothing
		returning id::text
	`,
		intent.postKind, intent.postID, intent.target, intent.attempt, eventID, intent.eventOwner, eventSeq,
		intent.addressee, intent.reason, intent.delivery, intent.connectedOnly, intent.dedupeID, claimedAt,
	).Scan(&id)
	if err == nil {
		return id, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", false, err
	}
	if _, err := tx.Exec(ctx, `
		update delivery_intents
		set claimed_at = $5, next_attempt_at = null
		where post_kind = $1 and post_id = $2 and target = $3 and attempt = $4 and state = 'pending'
	`, intent.postKind, intent.postID, intent.target, intent.attempt, claimedAt); err != nil {
		return "", false, err
	}
	return "", false, nil
}

// commitRetryIntent is the part of a Retry that its claim transaction runs before its commit
// (claimCommentDeliveryAttempt or recordPendingMessageDelivery, unbound, through the hook the
// Retry route passes): it commits the delivery intent of the attempt the claim took
// (insertDeliveryIntentTx), then runs the beforeDeliveryCommit seam on tx, naming the intent it
// inserted, or none for an attempt that already had one.
func (s *server) commitRetryIntent(
	ctx context.Context, tx pgx.Tx, intent deliveryIntentInsert, eventID *int64, eventSeq int64, claimedAt time.Time,
) error {
	id, inserted, err := insertDeliveryIntentTx(ctx, tx, intent, eventID, eventSeq, claimedAt)
	if err != nil || s.beforeDeliveryCommit == nil {
		return err
	}
	var ids []string
	if inserted {
		ids = []string{id}
	}
	return s.beforeDeliveryCommit(ctx, tx, deliveryWrite{PostKind: intent.postKind, PostID: intent.postID, IntentIDs: ids})
}

// loadMessageFirstEvent reads the id and seq of messageID's creating event (message.created or
// message.answered), using events_message_state. Returns nil, 0, nil when no event is stored.
func loadMessageFirstEvent(ctx context.Context, q queryer, messageID string) (*int64, int64, error) {
	var id, seq int64
	err := q.QueryRow(ctx, `
		select id, seq
		from events
		where type in ('message.created', 'message.answered')
		  and payload ->> 'id' = $1
		order by id
		limit 1
	`, messageID).Scan(&id, &seq)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	return &id, seq, nil
}
