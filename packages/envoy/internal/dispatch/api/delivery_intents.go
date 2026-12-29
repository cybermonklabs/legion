package api

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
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
	projects      []string
}

// senderProjects is the list of a sending credential that its post's row does not record: the row holds the writer's
// person, and the one project of a credential that is held to it. The list of any other credential, a personal token of
// one project among them, goes on the post's first intents alone, since whoever tries the post again is not its writer.
// It is empty, and not nil, for a credential that lists none: a null list says that nobody recorded one.
func senderProjects(ctx context.Context) []string {
	lazy, carried := requestViewerIn(ctx)
	if !carried || lazy.caller.Project != nil {
		return nil
	}
	if lazy.caller.Credential == nil || lazy.caller.Credential.Projects == nil {
		return []string{}
	}
	return lazy.caller.Credential.Projects
}

func intentAddressee(target string) string {
	if role, ok := strings.CutPrefix(target, "role:"); ok {
		return role
	}
	return strings.TrimPrefix(target, "session:")
}

func mentionForTarget(target, delivery string) model.Mention {
	var sessionID *string
	if id, named := model.MentionSession("", target); named {
		sessionID = &id
	}
	return model.Mention{Target: target, Delivery: delivery, SessionID: sessionID}
}

func commentEventOwnerKey(comment model.Comment) string {
	owner := store.OwnerOf(comment.IssueKey, comment.ArtifactID)
	if owner == nil {
		return ""
	}
	return owner.LockKey()
}

func messageEventOwnerKey(message model.Message, target string) string {
	if message.IssueKey != nil {
		return store.IssueOwner(*message.IssueKey).LockKey()
	}
	return "agent:" + intentAddressee(target)
}

func queueMentionAttempt(
	ledger *docs.Ledger, commentID string, mention model.Mention, attempt *model.CommentDelivery,
) error {
	return ledger.Queue(func(b *store.WriteBatch) error {
		b.Queue("", `
			insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, resolve_error, state, claimed_at)
			values ($1, $2, 1, $3, null, null, 'pending', now())
			returning `+inboxsql.CommentDeliveryColumns,
			commentID, mention.Target, mention.Delivery,
		).QueryRow(func(row pgx.Row) error {
			read, err := scanCommentDelivery(row)
			*attempt = read
			return err
		})
		return nil
	})
}

func queueMentionIntents(
	ctx context.Context, ledger *docs.Ledger, comment model.Comment, mentions []model.Mention, ids *[]string,
) error {
	ownerKey := commentEventOwnerKey(comment)
	return ledger.Queue(func(b *store.WriteBatch) error {
		for _, mention := range mentions {
			queueLatestEventDeliveryIntent(b, deliveryIntentInsert{
				postKind:   model.IntentPostComment,
				postID:     comment.ID,
				target:     mention.Target,
				attempt:    1,
				eventOwner: ownerKey,
				addressee:  intentAddressee(mention.Target),
				reason:     model.IntentReasonMention,
				delivery:   mention.Delivery,
				dedupeID:   model.CommentMentionIdempotencyKey(comment.ID, mention.Target, mention.Delivery),
				projects:   senderProjects(ctx),
			}, ids)
		}
		return nil
	})
}

func queueLatestEventDeliveryIntent(b *store.WriteBatch, intent deliveryIntentInsert, ids *[]string) {
	b.Queue("insert delivery intent", `
		insert into delivery_intents (`+model.DeliveryIntentInsertColumns+`, writer_projects)
		select
			$1, $2, $3, $4, e.id, $5, e.seq,
			$6, $7, $8, $9, $10, now(), $11
		from events e
		where e.id = `+store.LatestEventID+`
		returning id::text
	`,
		intent.postKind, intent.postID, intent.target, intent.attempt, intent.eventOwner,
		intent.addressee, intent.reason, intent.delivery, intent.connectedOnly, intent.dedupeID, intent.projects,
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

func (s *server) loadMentionRetryEvent(ctx context.Context, q queryer, comment model.Comment, target string) (*int64, int64, error) {
	created, err := s.loadCommentCreatedEvent(ctx, q, comment)
	if err == nil {
		return &created.ID, int64(created.Seq), nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, err
	}
	var id *int64
	var seq int64
	if err := q.QueryRow(ctx, `
		select event_id, coalesce(event_seq, 0) from delivery_intents
		where post_kind = $1 and post_id = $2 and target = $3 and attempt = 1
	`, model.IntentPostComment, comment.ID, target).Scan(&id, &seq); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, err
	}
	return id, seq, nil
}

func loadMessageFirstEvent(ctx context.Context, q queryer, messageID string) (*int64, int64, error) {
	var id, seq int64
	err := q.QueryRow(ctx, `
		select id, seq
		from events
		where type in ('message.created', 'message.answered')
		  and id = any(array(select found.id from public.dispatch_message_state_event_keys(array[$1::text]) found))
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
