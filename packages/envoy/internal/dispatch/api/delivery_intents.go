package api

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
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

// committedIntentNamesSession reports whether attempt, still pending and pinned to no session, is
// session's by the delivery intent committed for it: the intent's addressee (intentAddressee) is
// the session the relay sends the attempt to, which may answer or take the attempt before the relay
// pins it there. It is the one rule of a comment's reply and of the take; an attempt already pinned
// or settled is judged by the session it names.
func committedIntentNamesSession(ctx context.Context, tx pgx.Tx, attempt model.CommentDelivery, session string) (bool, error) {
	if attempt.SessionID != nil || attempt.State != model.DeliveryStatePending {
		return false, nil
	}
	var named bool
	err := tx.QueryRow(ctx, `
		select exists (
			select 1 from delivery_intents
			where post_kind = $1 and post_id = $2 and target = $3 and attempt = $4 and addressee = $5
		)
	`, model.IntentPostComment, attempt.CommentID, attempt.Target, attempt.Attempt, session).Scan(&named)
	return named, err
}

// mentionForTarget builds the mention shape a comment create or edit stores in comment_mentions,
// its event payload and its answer: resolved_session_id names the session for a session: target
// and is nil for a role: target, whose holder the relay resolves at delivery
// (model.MentionSession, the one rule for the session a target names).
func mentionForTarget(target, delivery string) model.Mention {
	var sessionID *string
	if id, named := model.MentionSession("", target); named {
		sessionID = &id
	}
	return model.Mention{Target: target, Delivery: delivery, SessionID: sessionID}
}

// commentEventOwnerKey is the ordering owner key of comment's events: issue:<key> or
// artifact:<id>, the spelling the event broker orders owners by (store.Owner.LockKey), or
// agent:<session> for a post of a direct conversation, which no owner of the store names.
func commentEventOwnerKey(comment model.Comment) string {
	if comment.IssueKey == nil && comment.ArtifactID == nil && comment.DirectSessionID != nil {
		return "agent:" + *comment.DirectSessionID
	}
	owner := store.OwnerOf(comment.IssueKey, comment.ArtifactID)
	if owner == nil {
		return ""
	}
	return owner.LockKey()
}

// messageEventOwnerKey is the ordering owner key of message's events: issue:<key> for an issue
// message, or agent:<session> for a direct message or broadcast copy, which no owner of the
// store names.
func messageEventOwnerKey(message model.Message, target string) string {
	if message.IssueKey != nil {
		return store.IssueOwner(*message.IssueKey).LockKey()
	}
	return "agent:" + intentAddressee(target)
}

// attemptDelivery is what attempt 1 of a post carries beside its mode. A direct post's carries the
// urgency the person set, whether it may reach only a running session, and the person who asked
// for it (comment_deliveries.requested_by), whose post the take holds a person to have requested,
// as a direct message's first attempt records its author; every other comment's carries none of
// them. queuesUnknownSession marks the attempt of a post a message route wrote
// (comment_deliveries.queues_unknown_session), which every later attempt of its mention keeps.
// createdAt, where set, is the attempt's creation time: a post a message route wrote opens its
// attempt 1 at the post's own creation time, as every message's first attempt was; nil leaves it
// the transaction's.
type attemptDelivery struct {
	urgency              *string
	connectedOnly        bool
	requestedBy          *model.Actor
	queuesUnknownSession bool
	createdAt            *time.Time
}

// queueMentionAttempt queues attempt 1 of one mention of commentID on the writer's ledger and
// leaves the row it inserted in attempt: pending and claimed, with session_id and resolve_error
// null, since the outbox's relay names the session when it sends and keeps the claim while the
// intent is pending so an older build's sender does not send it again. The comment's create and
// its edit write the same row; only the comment_mentions row beside it differs (added_at).
func queueMentionAttempt(
	ledger *docs.Ledger, commentID string, mention model.Mention, delivery attemptDelivery, attempt *model.CommentDelivery,
) error {
	var requester []byte
	if delivery.requestedBy != nil {
		encoded, err := json.Marshal(delivery.requestedBy)
		if err != nil {
			return err
		}
		requester = encoded
	}
	return ledger.Queue(func(b *store.WriteBatch) error {
		b.Queue("", `
			insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, resolve_error, state, claimed_at,
			                                urgency, connected_only, requested_by, queues_unknown_session, created_at)
			values ($1, $2, 1, $3, null, null, 'pending', now(), $4, $5, $6, $7, coalesce($8::timestamptz, now()))
			returning `+inboxsql.CommentDeliveryColumns,
			commentID, mention.Target, mention.Delivery, delivery.urgency, model.ConnectedOnlyColumn(delivery.connectedOnly), requester,
			delivery.queuesUnknownSession, delivery.createdAt,
		).QueryRow(func(row pgx.Row) error {
			read, err := scanCommentDelivery(row)
			*attempt = read
			return err
		})
		return nil
	})
}

// queueMentionIntents queues the delivery intent of attempt 1 of each of the mentions on the
// writer's ledger, each naming the event the write appends (queueLatestEventDeliveryIntent) and
// keyed as every send of that mention is (model.CommentMentionIdempotencyKey). The comment's
// create queues one per mention it was written with, its edit one per mention it added.
func queueMentionIntents(
	ledger *docs.Ledger, comment model.Comment, mentions []model.Mention, delivery attemptDelivery, ids *[]string,
) error {
	ownerKey := commentEventOwnerKey(comment)
	return ledger.Queue(func(b *store.WriteBatch) error {
		for _, mention := range mentions {
			queueLatestEventDeliveryIntent(b, deliveryIntentInsert{
				postKind:      model.IntentPostComment,
				postID:        comment.ID,
				target:        mention.Target,
				attempt:       1,
				eventOwner:    ownerKey,
				addressee:     intentAddressee(mention.Target),
				reason:        model.IntentReasonMention,
				delivery:      mention.Delivery,
				connectedOnly: delivery.connectedOnly,
				dedupeID:      model.CommentMentionIdempotencyKey(comment.ID, mention.Target, mention.Delivery),
			}, ids)
		}
		return nil
	})
}

// queueLatestEventDeliveryIntent queues one delivery_intents insert on b right after the post's
// event append, naming that event as store.LatestEventID and taking its seq from that row, with
// claimed_at = now() matching the attempt row inserted in the same transaction. The inserted
// intent's id is appended to ids when the batch runs.
func queueLatestEventDeliveryIntent(b *store.WriteBatch, intent deliveryIntentInsert, ids *[]string) {
	b.Queue("insert delivery intent", `
		insert into delivery_intents (`+model.DeliveryIntentInsertColumns+`)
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
// next_attempt_at is cleared so the relay picks it up at once. id is the attempt's intent either
// way - the row this transaction inserted, or the one it moved - and inserted is true only for
// the first, the one the write seams name (deliveryWrite.IntentIDs).
func insertDeliveryIntentTx(
	ctx context.Context, tx pgx.Tx, intent deliveryIntentInsert, eventID *int64, eventSeq int64, claimedAt time.Time,
) (id string, inserted bool, err error) {
	err = tx.QueryRow(ctx, `
		insert into delivery_intents (`+model.DeliveryIntentInsertColumns+`)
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
	err = tx.QueryRow(ctx, `
		update delivery_intents
		set claimed_at = $5, next_attempt_at = null
		where post_kind = $1 and post_id = $2 and target = $3 and attempt = $4 and state = 'pending'
		returning id::text
	`, intent.postKind, intent.postID, intent.target, intent.attempt, claimedAt).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		// The attempt's intent is settled already: the relay answered it between the claim and
		// this statement, and there is nothing of it left to move or to wait for.
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return id, false, nil
}

// retriedIntent is what a Retry's claim transaction committed for the attempt it took: that
// attempt's delivery intent, by id, which the route's wait for the relay's outcome names
// (awaitRelayOutcome), and the write the seams carry, whose IntentIDs holds that intent only
// where this transaction inserted it - a Retry that resumed an attempt finds its intent
// committed by the request that opened the attempt.
type retriedIntent struct {
	intentID string
	write    deliveryWrite
}

// commitRetryIntent is the part of a Retry that its claim transaction runs before its commit
// (claimCommentDeliveryAttempt, unbound, through the hook the
// Retry route passes): it commits the delivery intent of the attempt the claim took
// (insertDeliveryIntentTx), then runs the beforeDeliveryCommit seam on tx, naming the intent it
// inserted, or none for an attempt that already had one.
func (s *server) commitRetryIntent(
	ctx context.Context, tx pgx.Tx, intent deliveryIntentInsert, eventID *int64, eventSeq int64, claimedAt time.Time,
) (retriedIntent, error) {
	id, inserted, err := insertDeliveryIntentTx(ctx, tx, intent, eventID, eventSeq, claimedAt)
	if err != nil {
		return retriedIntent{}, err
	}
	committed := retriedIntent{intentID: id, write: deliveryWrite{PostKind: intent.postKind, PostID: intent.postID}}
	if inserted {
		committed.write.IntentIDs = []string{id}
	}
	if s.beforeDeliveryCommit == nil {
		return committed, nil
	}
	return committed, s.beforeDeliveryCommit(ctx, tx, committed.write)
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
