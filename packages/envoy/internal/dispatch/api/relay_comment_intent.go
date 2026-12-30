package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/listenerwire"
)

type commentRelay struct {
	s          *server
	intent     model.DeliveryIntent
	comment    model.Comment
	read       model.CommentDelivery
	actor      model.Actor
	superseded bool
	target     ResolvedMention
	recorded   model.CommentDelivery
	renewed    attemptClaim
	epoch      uint64
}

var commentAttemptLeftToLaterRelease = `
	select ` + model.LaterReleaseCommentAttemptSQL("d") + `
	from comment_deliveries d
	where d.comment_id = $1 and d.target = $2 and d.attempt = $3`

func (c *commentRelay) load(ctx context.Context) (bool, error) {
	comment, err := c.s.LoadComment(ctx, c.s.Deps.Store.Pool, c.intent.PostID)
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
	tx, err := c.s.Begin(ctx)
	if err != nil {
		return relayAttemptState{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var requestedBy *model.Actor
	var heldUntil *time.Time
	attempt, err := core.ScanCommentDelivery(tx.QueryRow(ctx, `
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
	if state, decided, err := laterReleaseThenDone(ctx, tx, commentAttemptLeftToLaterRelease,
		[]any{intent.PostID, intent.Target, intent.Attempt}, attempt.State, attempt.Error); err != nil || decided {
		return state, err
	}

	var deliveredLater, mentionGone, documentGone, commentDeleted bool
	if err := tx.QueryRow(ctx, `
		select `+model.MentionAttemptDeliveredLaterSQL("d")+`,
		       `+commentAttemptMentionGone+`,
		       `+commentAttemptDocumentGone+`,
		       coalesce((select c.deleted_at is not null from comments c where c.id = d.comment_id), true)
		from comment_deliveries d
		where d.comment_id = $1 and d.target = $2 and d.attempt = $3
	`, intent.PostID, intent.Target, intent.Attempt).Scan(
		&deliveredLater, &mentionGone, &documentGone, &commentDeleted,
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

	state := relayAttemptState{
		claim: attemptClaim{attempt: attempt.Attempt, claimedAt: renewed}, firstTried: firstTried,
		foundNobody: attempt.ResolveError != nil && attempt.SessionID == nil && (routeRole(intent.Target) == "" || c.s.Deps.RoleSender == nil),
	}
	switch {
	case commentDeleted:
		state.refuseReason = deletedPostDeliveryError
	case mentionGone:
		state.refuseReason = undeliverableMentionGone
	case documentGone:
		state.refuseReason = undeliverableDocumentGone
	case deliveredLater:
		state.refuseReason = mentionSupersededText(state.nothingLeft(c.intent))
		c.superseded = true
	}
	return state, nil
}

func (c *commentRelay) prepare(ctx context.Context, state relayAttemptState) (resolvedDelivery, *relaySettle, error) {
	comment, err := c.s.LoadComment(ctx, c.s.Deps.Store.Pool, c.intent.PostID)
	if err != nil {
		return resolvedDelivery{}, nil, err
	}
	c.comment = comment
	created, err := c.s.commentFrameEvent(ctx, c.s.Deps.Store.Pool, comment)
	if err != nil {
		return resolvedDelivery{}, nil, err
	}
	resolveFrom := &c.read
	if c.intent.AttemptCount > 0 && c.read.SessionID == nil {
		resolveFrom = nil
	}
	target, resolveError := c.s.commentMentionResolution(ctx,
		ResolvedMention{Target: c.intent.Target, Delivery: c.read.Delivery}, resolveFrom, comment.IssueKey)
	recorded, renewed, held, err := c.s.recordCommentIntentResolution(ctx, c.intent, comment, target, state.claim, resolveError)
	if err != nil {
		return resolvedDelivery{}, nil, err
	}
	if !held {
		return resolvedDelivery{}, &relaySettle{
			claim: state.claim, intentState: model.IntentFailed, attemptState: model.DeliveryStateFailed, updateAttempt: true,
		}, nil
	}
	c.target, c.recorded, c.renewed = target, recorded, renewed

	frame, err := json.Marshal(struct {
		Event    model.Event `json:"event"`
		Delivery any         `json:"delivery"`
	}{
		Event: mentionFrameEvent(created, comment),
		Delivery: map[string]any{
			"attempt":    renewed.attempt,
			"mode":       target.Delivery,
			"comment_id": comment.ID,
			"target":     target.Target,
		},
	})
	if err != nil {
		return resolvedDelivery{}, nil, fmt.Errorf("encode comment mention delivery frame: %w", err)
	}
	return resolvedDelivery{
		target: target, route: target.Target,
		post: listenerwire.DispatchPost{Kind: listenerwire.DispatchPostComment, ID: comment.ID},
		body: comment.Body, idempotencyKey: c.intent.DedupeID, wanted: commentExpectsReply(comment), frame: frame,
		project: created.Project,
	}, nil, nil
}

func (c *commentRelay) undoStopped(ctx context.Context, fence model.Fence) error {
	return c.s.undoStoppedMentionResolution(ctx, c.intent, c.read, c.recorded, fence)
}

func (c *commentRelay) createdAt() time.Time { return c.read.CreatedAt }

func (c *commentRelay) answer(_ context.Context, outcome sendOutcome, _ relayAttemptState) (relayAnswer, error) {
	answered := listenerAnswered{sessionID: c.recorded.SessionID, resolveError: c.recorded.ResolveError}
	if answer := refusedMentionAnswer(c.target, &c.read, outcome.refused); answer != nil {
		answered.sessionID, answered.resolveError = answer.SessionID, &answer.ResolveError
		outcome.failure = answer.ResolveError
	}
	if outcome.takenByRoleService() {
		answered.resolveError = nil
		if outcome.queued {
			answered.sessionID = nil
		}
	}
	if outcome.reached != "" {
		answered.sessionID, c.epoch = &outcome.reached, outcome.reachedEpoch()
	}
	return relayAnswer{outcome: outcome, claim: c.renewed, answered: answered, handOn: true}, nil
}

func (c *commentRelay) post() listenerwire.DispatchPost {
	return listenerwire.DispatchPost{Kind: listenerwire.DispatchPostComment, ID: c.intent.PostID}
}

func (c *commentRelay) ownerEvent() model.Event {
	return commentDeliveryReceipt(c.comment, c.actor, model.CommentDelivery{})
}

func (c *commentRelay) settleRow(ctx context.Context, tx pgx.Tx, in relaySettle) (settledAttempt, error) {
	intent := c.intent
	if c.superseded {
		row, err := core.ScanCommentDelivery(tx.QueryRow(ctx, `
			update comment_deliveries d
			set state = $5, error = $6, claimed_at = null,
			    session_id = `+model.MentionSessionSQL("d")+`
			from delivery_intents i
			where i.id = $7 and i.state = 'pending'
			  and d.comment_id = $1 and d.target = $2 and d.attempt = $3
			  and d.state = 'pending'
			  and (d.claimed_at = $4 or d.claimed_at = i.claimed_at)
			returning d.comment_id::text, d.target, d.attempt, d.delivery, d.session_id, d.envelope_id, d.duplicate, d.state, d.error, d.resolve_error, d.reply_id::text, d.created_at`,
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
	epoch := c.epoch
	if answered && epoch != 0 {
		if err := lockCommentAttemptTx(ctx, tx, intent.PostID, intent.Target, in.claim.attempt); err != nil {
			return settledAttempt{}, err
		}
		superseded, err := c.s.raiseRole(ctx, tx, intent.Target, epoch)
		if err != nil {
			return settledAttempt{}, err
		}
		if superseded != "" {
			sessionID, epoch = nil, 0
		}
	}
	row, err := core.ScanCommentDelivery(tx.QueryRow(ctx, `
		update comment_deliveries d
		set envelope_id = $5, state = $6, error = $7, duplicate = $8,
		    session_id = case when $10::boolean then $11::text else d.session_id end,
		    holder_epoch = case when not $10::boolean then d.holder_epoch when $13::bigint > 0 then $13::bigint
		                        when d.session_id = $11::text then d.holder_epoch end,
		    resolve_error = case when $10::boolean then $12::text else d.resolve_error end
		from delivery_intents i
		where i.id = $9 and i.state = 'pending'
		  and d.comment_id = $1 and d.target = $2 and d.attempt = $3
		  and d.state = 'pending'
		  and (d.claimed_at = $4 or d.claimed_at = i.claimed_at)
		returning d.comment_id::text, d.target, d.attempt, d.delivery, d.session_id, d.envelope_id, d.duplicate, d.state, d.error, d.resolve_error, d.reply_id::text, d.created_at`,
		intent.PostID, intent.Target, in.claim.attempt, in.claim.claimedAt,
		in.envelopeID, in.attemptState, in.failure, in.duplicate, intent.ID,
		answered, sessionID, resolveError, epoch,
	))
	return c.settled(row, true), err
}

func (c *commentRelay) readRow(ctx context.Context, tx pgx.Tx, claim attemptClaim) (string, *string, error) {
	var state string
	var failure *string
	err := tx.QueryRow(ctx, `
		select state, error from comment_deliveries
		where comment_id = $1 and target = $2 and attempt = $3
	`, c.intent.PostID, c.intent.Target, claim.attempt).Scan(&state, &failure)
	return state, failure, err
}

func (c *commentRelay) settled(row model.CommentDelivery, reached bool) settledAttempt {
	session := ""
	if row.SessionID != nil {
		session = *row.SessionID
	}
	return settledAttempt{
		state: row.State, sessionID: session, createdAt: row.CreatedAt,
		receipt: commentDeliveryReceipt(c.comment, c.actor, row), reached: reached,
	}
}

func (c *commentRelay) endUnreadable(ctx context.Context, tx pgx.Tx, failure string) (state string, lastError *string, err error) {
	if err := lockCommentAttemptTx(ctx, tx, c.intent.PostID, c.intent.Target, c.intent.Attempt); err != nil {
		return "", nil, err
	}
	var laterRelease bool
	if err := tx.QueryRow(ctx, commentAttemptLeftToLaterRelease, c.intent.PostID, c.intent.Target, c.intent.Attempt).Scan(&laterRelease); err != nil {
		return "", nil, err
	}
	if laterRelease {
		return "", nil, errLeftToLaterRelease
	}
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
	intent model.DeliveryIntent,
	comment model.Comment,
	target ResolvedMention,
	claim attemptClaim,
	resolveError *string,
) (model.CommentDelivery, attemptClaim, bool, error) {
	tx, err := s.Begin(ctx)
	if err != nil {
		return model.CommentDelivery{}, claim, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockCommentAttemptTx(ctx, tx, comment.ID, target.Target, claim.attempt); err != nil {
		return model.CommentDelivery{}, claim, false, err
	}
	renewed := claim
	recorded, err := core.ScanCommentDelivery(tx.QueryRow(ctx, intentClaimMirrorSQL("comment_deliveries",
		`,
			    delivery = $4,
			    session_id = coalesce(session_id, $5),
			    holder_epoch = case when session_id is null and $5::text is not null then nullif($8::bigint, 0) else holder_epoch end,
			    resolve_error = $6`,
		`comment_id = $1 and target = $2 and attempt = $3 and state = 'pending' and `+intentClaimHeldHere("$7"),
		inboxsql.CommentDeliveryColumns+", claimed_at", "$7"),
		comment.ID, target.Target, claim.attempt, target.Delivery, target.SessionID, resolveError, intent.ID, target.holderEpoch),
		&renewed.claimedAt, nil)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.CommentDelivery{
			CommentID: comment.ID, Target: target.Target, Attempt: claim.attempt,
			Delivery: target.Delivery, SessionID: target.SessionID,
		}, claim, false, nil
	}
	if err != nil {
		return model.CommentDelivery{}, claim, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return model.CommentDelivery{}, claim, false, err
	}
	return recorded, renewed, true, nil
}

func lockCommentAttemptTx(ctx context.Context, tx pgx.Tx, commentID, target string, attempt int) error {
	return store.ExecLockWait(ctx, tx, `select 1 from comment_deliveries where comment_id = $1 and target = $2 and attempt = $3 for update`, commentID, target, attempt)
}

func (s *server) undoStoppedMentionResolution(
	ctx context.Context, intent model.DeliveryIntent, read, recorded model.CommentDelivery, fence model.Fence,
) error {
	if read.Delivery == recorded.Delivery && core.EqualStringPointers(read.SessionID, recorded.SessionID) &&
		core.EqualStringPointers(read.ResolveError, recorded.ResolveError) {
		return nil
	}
	err := func() error {
		tx, err := s.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if err := lockCommentAttemptTx(ctx, tx, intent.PostID, intent.Target, intent.Attempt); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			update comment_deliveries
			set delivery = $4, session_id = $5, resolve_error = $6,
			    holder_epoch = case when $5::text is not null then holder_epoch end
			where comment_id = $1 and target = $2 and attempt = $3 and state = 'pending'
			  and delivery = $7 and session_id is not distinct from $8 and resolve_error is not distinct from $9
			  and `+intentClaimHeldHere("$10"),
			intent.PostID, intent.Target, intent.Attempt, read.Delivery, read.SessionID, read.ResolveError,
			recorded.Delivery, recorded.SessionID, recorded.ResolveError, intent.ID,
		); err != nil {
			return err
		}
		if err := fence.Lock(ctx, tx); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}()
	if err != nil {
		slog.Error("dispatch: put back the resolution of a mention whose relay its turn stopped",
			"intent", intent.ID, "comment", intent.PostID, "target", intent.Target, "attempt", intent.Attempt, "error", err)
		return fmt.Errorf("put back the resolution of a mention whose relay its turn stopped: %w", err)
	}
	return nil
}
