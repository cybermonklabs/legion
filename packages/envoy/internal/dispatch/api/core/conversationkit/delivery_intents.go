package conversationkit

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type DeliveryIntentInsert struct {
	PostKind        string `json:"-" dispatch:"private"`
	PostID          string `json:"-" dispatch:"private"`
	Target          string `json:"-" dispatch:"private"`
	Attempt         int    `json:"-" dispatch:"private"`
	EventOwner      string `json:"-" dispatch:"private"`
	Addressee       string `json:"-" dispatch:"private"`
	Reason          string `json:"-" dispatch:"private"`
	Delivery        string `json:"-" dispatch:"private"`
	ConnectedOnly   bool   `json:"-" dispatch:"private"`
	DedupeID        string `json:"-" dispatch:"private"`
	ControllerBound bool   `json:"-" dispatch:"private"`
}

var errControllerClaimsUnread = errors.New("no reader of the controller role claims is set")

// ControllerBound reads the controller role holders once for the session targets of one write of
// the post postKind postID, and answers, for each of them, whether its session held a controller
// role then (model.DeliveryIntent.ControllerBound). It reads only for a write whose intents are
// deliberate (model.ClassifyIntentDelivery), since no other class waits with no end. A reader that
// is not set, fails or runs out of time binds each session target and logs one line for its intent.
func ControllerBound(
	ctx context.Context, holders func(context.Context) (map[string]struct{}, error),
	actor model.Actor, postKind, reason, postID string, attempt int, targets ...string,
) map[string]bool {
	if model.ClassifyIntentDelivery(model.DeliveryIntent{PostKind: postKind, Reason: reason}, actor) != contracts.ControllerDeliveryDeliberate {
		return nil
	}
	var sessions []string
	for _, target := range targets {
		if strings.HasPrefix(target, "session:") {
			sessions = append(sessions, target)
		}
	}
	if len(sessions) == 0 {
		return nil
	}
	held, err := map[string]struct{}(nil), errControllerClaimsUnread
	if holders != nil {
		held, err = holders(ctx)
	}
	bound := make(map[string]bool, len(sessions))
	for _, target := range sessions {
		if err != nil {
			bound[target] = true
			slog.Warn("dispatch: the controller role claims were not read at a write, so its delivery intent keeps a controller's wait",
				"post_kind", postKind, "post", postID, "target", target, "attempt", attempt, "error", err)
			continue
		}
		_, bound[target] = held[strings.TrimPrefix(target, "session:")]
	}
	return bound
}

// CopyControllerBound gives a later attempt's intent what its post's earlier intent to the same
// target recorded at the write (model.EarlierControllerBoundSQL). An attempt with no earlier intent,
// which an older build wrote, is bound, since no write recorded whether its session held a
// controller role, and unread reports it, so that the caller logs the intent it writes.
func CopyControllerBound(ctx context.Context, q core.Queryer, intent *DeliveryIntentInsert) (unread bool, err error) {
	var earlier *bool
	if err := q.QueryRow(ctx, `select `+model.EarlierControllerBoundSQL("$1", "$2::uuid", "$3", "$4"),
		intent.PostKind, intent.PostID, intent.Target, intent.Attempt).Scan(&earlier); err != nil {
		return false, err
	}
	if earlier != nil {
		intent.ControllerBound = *earlier
		return false, nil
	}
	intent.ControllerBound = true
	return strings.HasPrefix(intent.Target, "session:"), nil
}

// LogUnreadControllerBound logs the one line that names an intent bound because no read or earlier
// intent said whether its session held a controller role at the write.
func LogUnreadControllerBound(id string, intent DeliveryIntentInsert) {
	slog.Warn("dispatch: a later attempt has no earlier delivery intent, so its intent keeps a controller's wait",
		"intent", id, "post_kind", intent.PostKind, "post", intent.PostID, "target", intent.Target, "attempt", intent.Attempt)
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
	owner := store.OwnerOf(comment.IssueKey, comment.ArtifactID)
	if owner == nil {
		return ""
	}
	return owner.LockKey()
}

func MessageEventOwnerKey(message model.Message, target string) string {
	if message.IssueKey != nil {
		return store.IssueOwner(*message.IssueKey).LockKey()
	}
	return "agent:" + IntentAddressee(target)
}

func QueueMentionAttempt(
	ledger *docs.Ledger, commentID string, mention model.Mention, attempt *model.CommentDelivery,
) error {
	return ledger.Queue(func(b *store.WriteBatch) error {
		b.Queue("", `
			insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, resolve_error, state, claimed_at)
			values ($1, $2, 1, $3, null, null, 'pending', now())
			returning `+inboxsql.CommentDeliveryColumns,
			commentID, mention.Target, mention.Delivery,
		).QueryRow(func(row pgx.Row) error {
			read, err := ScanCommentDelivery(row)
			*attempt = read
			return err
		})
		return nil
	})
}

func QueueMentionIntents(
	ledger *docs.Ledger, comment model.Comment, mentions []model.Mention, bound map[string]bool, ids *[]string,
) error {
	ownerKey := CommentEventOwnerKey(comment)
	return ledger.Queue(func(b *store.WriteBatch) error {
		for _, mention := range mentions {
			QueueLatestEventDeliveryIntent(b, DeliveryIntentInsert{
				PostKind:        model.IntentPostComment,
				PostID:          comment.ID,
				Target:          mention.Target,
				Attempt:         1,
				EventOwner:      ownerKey,
				Addressee:       IntentAddressee(mention.Target),
				Reason:          model.IntentReasonMention,
				Delivery:        mention.Delivery,
				DedupeID:        model.CommentMentionIdempotencyKey(comment.ID, mention.Target, mention.Delivery, 1),
				ControllerBound: bound[mention.Target],
			}, ids)
		}
		return nil
	})
}

// MentionTargets is the target of each of mentions, in their order.
func MentionTargets(mentions []model.Mention) []string {
	targets := make([]string, len(mentions))
	for index, mention := range mentions {
		targets[index] = mention.Target
	}
	return targets
}

func QueueLatestEventDeliveryIntent(b *store.WriteBatch, intent DeliveryIntentInsert, ids *[]string) {
	b.Queue("insert delivery intent", `
		insert into delivery_intents (`+model.DeliveryIntentInsertColumns+`)
		select
			$1, $2, $3, $4, e.id, $5, e.seq,
			$6, $7, $8, $9, $10, now(), $11
		from events e
		where e.id = `+store.LatestEventID+`
		returning id::text
	`,
		intent.PostKind, intent.PostID, intent.Target, intent.Attempt, intent.EventOwner,
		intent.Addressee, intent.Reason, intent.Delivery, intent.ConnectedOnly, intent.DedupeID, intent.ControllerBound,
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
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
		on conflict (post_kind, post_id, target, attempt) do nothing
		returning id::text
	`,
		intent.PostKind, intent.PostID, intent.Target, intent.Attempt, eventID, intent.EventOwner, eventSeq,
		intent.Addressee, intent.Reason, intent.Delivery, intent.ConnectedOnly, intent.DedupeID, claimedAt, intent.ControllerBound,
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
