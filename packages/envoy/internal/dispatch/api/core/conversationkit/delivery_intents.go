package conversationkit

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type DeliveryIntentInsert struct {
	PostKind      string `json:"-" dispatch:"private"`
	PostID        string `json:"-" dispatch:"private"`
	Target        string `json:"-" dispatch:"private"`
	Attempt       int    `json:"-" dispatch:"private"`
	EventOwner    string `json:"-" dispatch:"private"`
	Addressee     string `json:"-" dispatch:"private"`
	Reason        string `json:"-" dispatch:"private"`
	Delivery      string `json:"-" dispatch:"private"`
	connectedOnly bool
	DedupeID      string `json:"-" dispatch:"private"`
}

func IntentAddressee(target string) string {
	if role, ok := strings.CutPrefix(target, "role:"); ok {
		return role
	}
	return strings.TrimPrefix(target, "session:")
}

func MentionForTarget(target, delivery string) model.Mention {
	var sessionID *string
	if id, named := model.MentionSession("", target); named {
		sessionID = &id
	}
	return model.Mention{Target: target, Delivery: delivery, SessionID: sessionID}
}

func CommentEventOwnerKey(comment model.Comment) string {
	if comment.IssueKey == nil && comment.ArtifactID == nil && comment.DirectSessionID != nil {
		return "agent:" + *comment.DirectSessionID
	}
	owner := store.OwnerOf(comment.IssueKey, comment.ArtifactID)
	if owner == nil {
		return ""
	}
	return owner.LockKey()
}

// QueueMention writes a comment's mention and the first attempt to deliver to it.
func QueueMention(
	ledger core.WriteQueue, commentID string, mention model.Mention, delivery core.AttemptDelivery, attempt *model.CommentDelivery,
) error {
	var requester []byte
	if delivery.RequestedBy != nil {
		encoded, err := json.Marshal(delivery.RequestedBy)
		if err != nil {
			return err
		}
		requester = encoded
	}
	return ledger.Queue(func(b *store.WriteBatch) error {
		b.Queue("", `
			insert into comment_mentions (comment_id, target, delivery, resolved_session_id, added_at)
			values ($1, $2, $3, $4, $5)
		`, commentID, mention.Target, mention.Delivery, mention.SessionID, mention.AddedAt)
		b.Queue("", `
			insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, resolve_error, state, claimed_at,
			                                urgency, connected_only, requested_by, queues_unknown_session, created_at)
			values ($1, $2, 1, $3, null, null, 'pending', now(), $4, $5, $6, $7, coalesce($8::timestamptz, now()))
			returning `+inboxsql.CommentDeliveryColumns,
			commentID, mention.Target, mention.Delivery, delivery.Urgency, model.ConnectedOnlyColumn(delivery.ConnectedOnly), requester,
			delivery.QueuesUnknownSession, delivery.CreatedAt,
		).QueryRow(func(row pgx.Row) error {
			read, err := ScanCommentDelivery(row)
			*attempt = read
			return err
		})
		return nil
	})
}

func QueueMentionIntents(
	ledger core.WriteQueue, comment model.Comment, mentions []model.Mention, delivery core.AttemptDelivery, ids *[]string,
) error {
	ownerKey := CommentEventOwnerKey(comment)
	return ledger.Queue(func(b *store.WriteBatch) error {
		for _, mention := range mentions {
			QueueLatestEventDeliveryIntent(b, DeliveryIntentInsert{
				PostKind:      model.IntentPostComment,
				PostID:        comment.ID,
				Target:        mention.Target,
				Attempt:       1,
				EventOwner:    ownerKey,
				Addressee:     IntentAddressee(mention.Target),
				Reason:        model.IntentReasonMention,
				Delivery:      mention.Delivery,
				connectedOnly: delivery.ConnectedOnly,
				DedupeID:      model.CommentMentionIdempotencyKey(comment.ID, mention.Target, mention.Delivery, 1),
			}, ids)
		}
		return nil
	})
}

func QueueLatestEventDeliveryIntent(b *store.WriteBatch, intent DeliveryIntentInsert, ids *[]string) {
	b.Queue("insert delivery intent", `
		insert into delivery_intents (`+model.DeliveryIntentInsertColumns+`)
		select
			$1, $2, $3, $4, e.id, $5, e.seq,
			$6, $7, $8, $9, $10, now()
		from events e
		where e.id = `+store.LatestEventID+`
		returning id::text
	`,
		intent.PostKind, intent.PostID, intent.Target, intent.Attempt, intent.EventOwner,
		intent.Addressee, intent.Reason, intent.Delivery, intent.connectedOnly, intent.DedupeID,
	).QueryRow(func(row pgx.Row) error {
		var id string
		if err := row.Scan(&id); err != nil {
			return err
		}
		*ids = append(*ids, id)
		return nil
	})
}

func InsertDeliveryIntentTx(
	ctx context.Context, tx pgx.Tx, intent DeliveryIntentInsert, eventID *int64, eventSeq int64, claimedAt time.Time,
) (id string, inserted bool, err error) {
	err = tx.QueryRow(ctx, `
		insert into delivery_intents (`+model.DeliveryIntentInsertColumns+`)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
		on conflict (post_kind, post_id, target, attempt) do nothing
		returning id::text
	`,
		intent.PostKind, intent.PostID, intent.Target, intent.Attempt, eventID, intent.EventOwner, eventSeq,
		intent.Addressee, intent.Reason, intent.Delivery, intent.connectedOnly, intent.DedupeID, claimedAt,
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
	`, intent.PostKind, intent.PostID, intent.Target, intent.Attempt, claimedAt).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return id, false, nil
}
