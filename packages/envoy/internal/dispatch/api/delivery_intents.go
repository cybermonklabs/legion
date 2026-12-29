package api

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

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

func intentAddressee(target string) string {
	if role, ok := strings.CutPrefix(target, "role:"); ok {
		return role
	}
	return strings.TrimPrefix(target, "session:")
}

func committedIntentNamesSession(ctx context.Context, tx pgx.Tx, attempt model.CommentDelivery, session string) (bool, error) {
	if attempt.SessionID != nil || attempt.State != model.DeliveryStatePending || attempt.Target != "session:"+session {
		return false, nil
	}
	var named bool
	err := tx.QueryRow(ctx, `
		select exists (
			select 1 from delivery_intents
			where post_kind = any($1) and post_id = $2 and target = $3 and attempt = $4 and addressee = $5
		)
	`, model.IntentPostKinds, attempt.CommentID, attempt.Target, attempt.Attempt, session).Scan(&named)
	return named, err
}

func mentionForTarget(target, delivery string) model.Mention {
	var sessionID *string
	if id, named := model.MentionSession("", target); named {
		sessionID = &id
	}
	return model.Mention{Target: target, Delivery: delivery, SessionID: sessionID}
}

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

type attemptDelivery struct {
	urgency              *string
	connectedOnly        bool
	requestedBy          *model.Actor
	queuesUnknownSession bool
	createdAt            *time.Time
}

func queueMentionAttempt(
	ledger writeQueue, commentID string, mention model.Mention, delivery attemptDelivery, attempt *model.CommentDelivery,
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

func queueMentionIntents(
	ledger writeQueue, comment model.Comment, mentions []model.Mention, delivery attemptDelivery, ids *[]string,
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
				dedupeID:      model.CommentMentionIdempotencyKey(comment.ID, mention.Target, mention.Delivery, 1),
			}, ids)
		}
		return nil
	})
}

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
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return id, false, nil
}

type retriedIntent struct {
	intentID string
	write    deliveryWrite
}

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

// retryOrigin is the event that orders a Retry of a mention.
type retryOrigin struct {
	eventID  *int64
	eventSeq int64
}

// loadFindingOrigin reads the first attempt of the finding of a failed CI run that comment is: its
// key, which names the fix that the finding is about (taskFixFindingIntentKey), and the event it
// waited for. The key is "" for every other post.
func loadFindingOrigin(ctx context.Context, q queryer, comment model.Comment, target string) (string, retryOrigin, error) {
	var key string
	var origin retryOrigin
	if comment.Author.Kind != "system" || comment.Author.ID != "dispatch-task-workflow" {
		return key, origin, nil
	}
	err := q.QueryRow(ctx, `
		select dedupe_id, event_id, coalesce(event_seq, 0) from delivery_intents
		where post_kind = any($1) and post_id = $2 and target = $3 and attempt = 1 and dedupe_id like $4 || '%'
		order by created_at, id
		limit 1
	`, model.IntentPostKinds, comment.ID, target, taskFixFindingIntentPrefix).Scan(&key, &origin.eventID, &origin.eventSeq)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", retryOrigin{}, nil
	}
	return key, origin, err
}

// loadRetryOrigin reads the origin of a Retry of comment's mention of target. The event of a finding is
// the one that its first attempt waited for. That of any other post is its comment.created; else the
// event of the mention's first attempt, which is the edit's where an edit added the mention to an
// answer or to a carried post; else the event of the message a carried post was; and none where the
// log holds none of them.
func (s *server) loadRetryOrigin(ctx context.Context, q queryer, comment model.Comment, target string) (retryOrigin, error) {
	finding, origin, err := loadFindingOrigin(ctx, q, comment, target)
	if err != nil || finding != "" {
		return origin, err
	}
	created, err := s.loadCommentCreatedEvent(ctx, q, comment)
	if err == nil {
		return retryOrigin{eventID: &created.ID, eventSeq: int64(created.Seq)}, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return retryOrigin{}, err
	}
	err = q.QueryRow(ctx, `
		select event_id, coalesce(event_seq, 0) from delivery_intents
		where post_kind = any($1) and post_id = $2 and target = $3 and attempt = 1 and event_id is not null
		order by created_at, id
		limit 1
	`, model.IntentPostKinds, comment.ID, target).Scan(&origin.eventID, &origin.eventSeq)
	if errors.Is(err, pgx.ErrNoRows) {
		origin.eventID, origin.eventSeq, err = loadMessageFirstEvent(ctx, q, comment.ID)
	}
	return origin, err
}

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
