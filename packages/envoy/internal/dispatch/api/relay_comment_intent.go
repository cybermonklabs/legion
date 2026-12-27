package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/listenerwire"
)

type commentRelay struct {
	s          *server
	intent     model.DeliveryIntent
	comment    model.Comment
	schema     sendSchema
	send       commentSend
	read       model.CommentDelivery
	actor      model.Actor
	superseded bool
	target     ResolvedMention
	recorded   model.CommentDelivery
	renewed    attemptClaim
}

func (c *commentRelay) load(ctx context.Context) (bool, error) {
	comment, err := c.s.loadComment(ctx, c.s.deps.Store.Pool, c.intent.PostID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	c.comment, c.actor = comment, comment.Author
	return true, nil
}

func (c *commentRelay) inspectAndClaim(ctx context.Context) (relayAttemptState, error) {
	intent := c.intent
	tx, err := c.s.begin(ctx)
	if err != nil {
		return relayAttemptState{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, c.schema, err = c.s.enterAttemptWrite(ctx, tx); err != nil {
		return relayAttemptState{}, err
	}

	var requestedBy *model.Actor
	var heldUntil *time.Time
	attempt, err := scanCommentDelivery(tx.QueryRow(ctx, `
		select `+inboxsql.CommentDeliveryColumns+`, d.requested_by, d.claimed_at + `+model.DeliveryClaimLapseInterval+`
		from comment_deliveries d
		where d.comment_id = $1 and d.target = $2 and d.attempt = $3
		for update
	`, intent.PostID, intent.Target, intent.Attempt), &requestedBy, &heldUntil)
	if errors.Is(err, pgx.ErrNoRows) {
		return relayAttemptState{done: true, doneState: model.IntentRefused}, nil
	}
	if err != nil {
		return relayAttemptState{}, err
	}
	c.read = attempt
	if requestedBy != nil {
		c.actor = *requestedBy
	}
	if state, decided, err := passedOverThenDone(ctx, tx, `
		select `+model.LaterReleaseCommentAttemptSQL(c.schema.witness, "d")+`,
		       `+model.MessageIntentNamesCommentAttemptSQL(c.schema.witness, "d")+`
		from comment_deliveries d
		where d.comment_id = $1 and d.target = $2 and d.attempt = $3`,
		[]any{intent.PostID, intent.Target, intent.Attempt}, attempt.State, attempt.Error); err != nil || decided {
		return state, err
	}

	var deliveredLater, modeChanged, mentionGone, documentGone, commentDeleted bool
	if err := tx.QueryRow(ctx, `
		select `+model.MentionAttemptDeliveredLaterSQL("d")+`,
		       `+c.schema.newerModeStands("d")+`,
		       `+commentAttemptMentionGone+`,
		       `+commentAttemptDocumentGone+`,
		       coalesce((select c.deleted_at is not null from comments c where c.id = d.comment_id), true)
		from comment_deliveries d
		where d.comment_id = $1 and d.target = $2 and d.attempt = $3
	`, intent.PostID, intent.Target, intent.Attempt).Scan(
		&deliveredLater, &modeChanged, &mentionGone, &documentGone, &commentDeleted,
	); err != nil {
		return relayAttemptState{}, err
	}

	var renewed time.Time
	var firstTried *time.Time
	if err := tx.QueryRow(ctx, intentClaimMirrorSQL("comment_deliveries", "",
		`comment_id = $1 and target = $2 and attempt = $3 and state = 'pending'
			  and `+intentClaimHeldHere("$4"), "claimed_at", "$4"),
		intent.PostID, intent.Target, intent.Attempt, intent.ID).Scan(&renewed, &firstTried); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			if heldUntil == nil {
				return relayAttemptState{}, errors.New("held comment attempt has no claim time")
			}
			return relayAttemptState{heldByOther: true, heldUntil: *heldUntil}, nil
		}
		return relayAttemptState{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return relayAttemptState{}, err
	}

	state := relayAttemptState{claim: attemptClaim{attempt: attempt.Attempt, claimedAt: renewed}, firstTried: firstTried}
	switch {
	case commentDeleted:
		state.refuseReason = deletedPostDeliveryError
	case mentionGone:
		state.refuseReason = undeliverableMentionGone
	case documentGone:
		state.refuseReason = undeliverableDocumentGone
	case modeChanged:
		state.refuseReason = supersededByModeChangeText
	case deliveredLater:
		state.refuseReason = mentionSupersededError
		c.superseded = true
	}
	return state, nil
}

func (c *commentRelay) prepare(ctx context.Context, claim attemptClaim) (resolvedDelivery, *relaySettle, error) {
	comment, err := c.s.loadComment(ctx, c.s.deps.Store.Pool, c.intent.PostID)
	if err != nil {
		return resolvedDelivery{}, nil, err
	}
	c.comment = comment
	resolveFrom := &c.read
	if c.intent.AttemptCount > 0 && c.read.SessionID == nil {
		resolveFrom = nil
	}
	target, resolveError := c.s.commentMentionResolution(ctx,
		ResolvedMention{Target: c.intent.Target, Delivery: c.read.Delivery}, resolveFrom, comment.IssueKey)
	recorded, sending, renewed, held, err := c.s.recordCommentIntentResolution(ctx, c.schema, c.intent, comment, target, claim, resolveError)
	if err != nil {
		return resolvedDelivery{}, nil, err
	}
	if !held {
		return resolvedDelivery{}, &relaySettle{
			claim: claim, intentState: model.IntentFailed, attemptState: model.DeliveryStateFailed, updateAttempt: true,
		}, nil
	}
	c.target, c.recorded, c.renewed, c.send = target, recorded, renewed, sending

	answered, err := sending.answeredBy(ctx, c.s.deps.Store.Pool, deref(recorded.SessionID))
	if err != nil {
		return resolvedDelivery{}, nil, err
	}
	if answered {
		return resolvedDelivery{}, &relaySettle{
			claim: renewed, intentState: model.IntentSent, attemptState: model.DeliveryStateSent, duplicate: true, updateAttempt: true,
		}, nil
	}
	frame, err := c.s.commentSendFrame(ctx, c.s.deps.Store.Pool, comment, sending)
	if err != nil {
		return resolvedDelivery{}, nil, err
	}
	return resolvedDelivery{
		target: target, route: target.Target, post: c.post(),
		body: sending.body, idempotencyKey: c.intent.DedupeID, wanted: commentExpectsReply(comment), frame: frame,
	}, nil, nil
}

func (c *commentRelay) numbered(ctx context.Context, send resolvedDelivery, outcome sendOutcome) (*resolvedDelivery, error) {
	return c.s.numberedSend(ctx, c.intent.ID, c.comment, &c.send, send, outcome)
}

func (c *commentRelay) recordUnknownResult(ctx context.Context) error {
	return c.s.recordUnknownSendResult(ctx, c.send)
}

func (c *commentRelay) undoStopped(ctx context.Context) error {
	if err := c.s.undoFirstTry(ctx, c.intent.ID, c.send); err != nil {
		return err
	}
	return c.s.undoStoppedMentionResolution(ctx, c.intent, c.read, c.recorded)
}

func (c *commentRelay) createdAt() time.Time { return c.read.CreatedAt }

func (c *commentRelay) answer(_ context.Context, outcome sendOutcome) (relayAnswer, error) {
	answered := listenerAnswered{sessionID: c.recorded.SessionID, resolveError: c.recorded.ResolveError}
	if answer := refusedMentionAnswer(c.target, &c.read, outcome.refused); answer != nil {
		answered.sessionID, answered.resolveError = answer.SessionID, &answer.ResolveError
		outcome.failure = answer.ResolveError
	}
	if outcome.reached != "" {
		answered.sessionID = &outcome.reached
	}
	return relayAnswer{outcome: outcome, claim: c.renewed, answered: answered, handOn: true}, nil
}

func (c *commentRelay) post() listenerwire.DispatchPost {
	return listenerwire.DispatchPost{Kind: listenerwire.DispatchPostComment, ID: c.intent.PostID}
}

func (c *commentRelay) ownerEvent() model.Event {
	return commentDeliveryReceipt(c.comment, c.actor, model.CommentDelivery{})
}

func (c *commentRelay) lockRow(ctx context.Context, tx pgx.Tx) error {
	return lockCommentAttemptTx(ctx, tx, c.intent.PostID, c.intent.Target, c.intent.Attempt)
}

func (c *commentRelay) settleRow(ctx context.Context, tx pgx.Tx, in relaySettle) (settledAttempt, error) {
	intent := c.intent
	if c.superseded {
		row, err := scanCommentDelivery(tx.QueryRow(ctx, `
			update comment_deliveries d
			set state = $5, error = $6, claimed_at = null,
			    session_id = `+model.MentionSessionSQL("d")+`
			from delivery_intents i
			where i.id = $7 and i.state = 'pending'
			  and d.comment_id = $1 and d.target = $2 and d.attempt = $3
			  and d.state = 'pending'
			  and (d.claimed_at = $4 or d.claimed_at = i.claimed_at)
			returning d.comment_id::text, d.target, d.attempt, d.delivery, d.session_id, d.envelope_id, d.duplicate, d.state, d.error, d.resolve_error, d.reply_id::text, d.created_at, d.error_session_id, coalesce(d.shown_as_comment, false)`,
			intent.PostID, intent.Target, in.claim.attempt, in.claim.claimedAt,
			in.attemptState, in.failure, intent.ID,
		))
		return c.settled(row, false), err
	}
	answered := in.answered != nil
	var sessionID, resolveError *string
	if answered {
		sessionID, resolveError = in.answered.sessionID, in.answered.resolveError
	}
	row, err := scanCommentDelivery(tx.QueryRow(ctx, `
		update comment_deliveries d
		set envelope_id = $5, kept_sequence = nullif($13::bigint, 0), state = $6, error = $7, duplicate = $8,
		    shown_as_comment = d.shown_as_comment or $14::boolean,
		    session_id = case when $10::boolean then $11::text else d.session_id end,
		    resolve_error = case when $10::boolean then $12::text else d.resolve_error end
		from delivery_intents i
		where i.id = $9 and i.state = 'pending'
		  and d.comment_id = $1 and d.target = $2 and d.attempt = $3
		  and d.state = 'pending'
		  and (d.claimed_at = $4 or d.claimed_at = i.claimed_at)
		returning d.comment_id::text, d.target, d.attempt, d.delivery, d.session_id, d.envelope_id, d.duplicate, d.state, d.error, d.resolve_error, d.reply_id::text, d.created_at, d.error_session_id, coalesce(d.shown_as_comment, false)`,
		intent.PostID, intent.Target, in.claim.attempt, in.claim.claimedAt,
		in.envelopeID, in.attemptState, in.failure, in.duplicate, intent.ID,
		answered, sessionID, resolveError, int64(in.keptSequence), in.shown,
	))
	return c.settled(row, true), err
}

func (c *commentRelay) readRow(ctx context.Context, tx pgx.Tx, claim attemptClaim) (settledAttempt, bool, error) {
	var mine bool
	row, err := scanCommentDelivery(tx.QueryRow(ctx, `
		select `+inboxsql.CommentDeliveryColumns+`, claimed_at is not distinct from $4
		from comment_deliveries
		where comment_id = $1 and target = $2 and attempt = $3
	`, c.intent.PostID, c.intent.Target, claim.attempt, claim.claimedAt), &mine)
	return c.settled(row, false), mine, err
}

func (c *commentRelay) settled(row model.CommentDelivery, reached bool) settledAttempt {
	session := ""
	if row.SessionID != nil {
		session = *row.SessionID
	}
	return settledAttempt{
		state: row.State, error: row.Error, replied: row.ReplyID != nil, sessionID: session,
		createdAt: row.CreatedAt, receipt: commentDeliveryReceipt(c.comment, c.actor, row), reached: reached,
	}
}

func (c *commentRelay) endUnreadable(ctx context.Context, tx pgx.Tx, _ sendSchema, failure string) (state string, lastError *string, err error) {
	err = tx.QueryRow(ctx, `
		with ended as (
			update comment_deliveries
			set state = 'failed', error = $2, claimed_at = null
			where comment_id = $3 and target = $4 and attempt = $5 and state = 'pending' and `+intentClaimHeldHere("$1")+`
			returning state, error
		)
		select state, error from ended
		union all
		select state, error from comment_deliveries
		where comment_id = $3 and target = $4 and attempt = $5 and not exists (select 1 from ended)
	`,
		c.intent.ID, failure, c.intent.PostID, c.intent.Target, c.intent.Attempt).Scan(&state, &lastError)
	return state, lastError, err
}

func (s *server) recordCommentIntentResolution(
	ctx context.Context,
	schema sendSchema,
	intent model.DeliveryIntent,
	comment model.Comment,
	target ResolvedMention,
	claim attemptClaim,
	resolveError *string,
) (recorded model.CommentDelivery, send commentSend, renewed attemptClaim, held bool, err error) {
	unheld := model.CommentDelivery{
		CommentID: comment.ID, Target: target.Target, Attempt: claim.attempt,
		Delivery: target.Delivery, SessionID: target.SessionID,
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return unheld, send, claim, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := store.EnterPostAttemptWrite(ctx, tx, nil); err != nil {
		return unheld, send, claim, false, err
	}
	if err := lockCommentAttemptTx(ctx, tx, comment.ID, target.Target, claim.attempt); err != nil {
		return unheld, send, claim, false, err
	}
	renewed = claim
	recorded, err = scanCommentDelivery(tx.QueryRow(ctx, intentClaimMirrorSQL("comment_deliveries",
		`,
			    delivery = $4,
			    session_id = coalesce(session_id, $5),
			    resolve_error = $6`,
		`comment_id = $1 and target = $2 and attempt = $3 and state = 'pending' and `+intentClaimHeldHere("$7"),
		inboxsql.CommentDeliveryColumns+", claimed_at", "$7"),
		comment.ID, target.Target, claim.attempt, target.Delivery, target.SessionID, resolveError, intent.ID),
		&renewed.claimedAt, nil)
	if errors.Is(err, pgx.ErrNoRows) {
		return unheld, send, claim, false, nil
	}
	if err != nil {
		return unheld, send, claim, false, err
	}
	if send, err = readCommentSend(ctx, tx, schema, comment.ID, target.Target, claim.attempt); err != nil {
		return unheld, send, claim, false, err
	}
	if err := send.storeFirstTry(ctx, tx); err != nil {
		return unheld, send, claim, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return unheld, send, claim, false, err
	}
	return recorded, send, renewed, true, nil
}

func lockCommentAttemptTx(ctx context.Context, tx pgx.Tx, commentID, target string, attempt int) error {
	return store.ExecLockWait(ctx, tx, `select 1 from comment_deliveries where comment_id = $1 and target = $2 and attempt = $3 for update`, commentID, target, attempt)
}

func (s *server) undoStoppedMentionResolution(
	ctx context.Context, intent model.DeliveryIntent, read, recorded model.CommentDelivery,
) error {
	if read.Delivery == recorded.Delivery && equalStringPointers(read.SessionID, recorded.SessionID) &&
		equalStringPointers(read.ResolveError, recorded.ResolveError) {
		return nil
	}
	err := s.inAttemptWrite(ctx, func(tx pgx.Tx) error {
		if err := lockCommentAttemptTx(ctx, tx, intent.PostID, intent.Target, intent.Attempt); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			update comment_deliveries
			set delivery = $4, session_id = $5, resolve_error = $6
			where comment_id = $1 and target = $2 and attempt = $3 and state = 'pending'
			  and delivery = $7 and session_id is not distinct from $8 and resolve_error is not distinct from $9
			  and `+intentClaimHeldHere("$10"),
			intent.PostID, intent.Target, intent.Attempt, read.Delivery, read.SessionID, read.ResolveError,
			recorded.Delivery, recorded.SessionID, recorded.ResolveError, intent.ID)
		return err
	})
	if err != nil {
		slog.Error("dispatch: put back the resolution of a mention whose relay its turn stopped",
			"intent", intent.ID, "comment", intent.PostID, "target", intent.Target, "attempt", intent.Attempt, "error", err)
		return fmt.Errorf("put back the resolution of a mention whose relay its turn stopped: %w", err)
	}
	return nil
}
