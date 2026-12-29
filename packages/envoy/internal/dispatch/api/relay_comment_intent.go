package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/listenerwire"
)

type commentRelay struct {
	s                    *server
	intent               model.DeliveryIntent
	comment              model.Comment
	read                 model.CommentDelivery
	actor                model.Actor
	superseded           bool
	queuesUnknownSession bool
	target               ResolvedMention
	recorded             model.CommentDelivery
	renewed              attemptClaim
	send                 resolvedDelivery
	// firstTry is whether this is the first try a relay that sends every post as a comment makes of
	// the intent, and repeatsMessageFrame whether the listener answered it as the repeat of an
	// earlier send, which then was the message frame of the release before this one.
	firstTry, repeatsMessageFrame bool
	sendsMessageFrame             bool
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

func isSessionSwitchComment(comment model.Comment, delivery string) bool {
	return comment.IssueKey == nil && comment.ArtifactID == nil && comment.BroadcastID == nil &&
		comment.Author.Kind == "user" && comment.Author.Act == nil &&
		(delivery == "aside" || delivery == "steer") && isSessionSwitchCommand(comment.Body)
}

func (c *commentRelay) inspectAndClaim(ctx context.Context) (relayAttemptState, error) {
	intent := c.intent
	tx, err := c.s.begin(ctx)
	if err != nil {
		return relayAttemptState{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var heldUntil *time.Time
	attempt, err := scanCommentDelivery(tx.QueryRow(ctx, `
		select `+inboxsql.CommentDeliveryColumns+`, d.claimed_at + `+model.DeliveryClaimLapseInterval+`
		from comment_deliveries d
		where d.comment_id = $1 and d.target = $2 and d.attempt = $3
		for update
	`, intent.PostID, intent.Target, intent.Attempt), &heldUntil)
	if errors.Is(err, pgx.ErrNoRows) {
		return relayAttemptState{done: true, doneState: model.IntentRefused}, nil
	}
	if err != nil {
		return relayAttemptState{}, err
	}
	c.read = attempt
	if attempt.RequestedBy != nil {
		c.actor = *attempt.RequestedBy
	}
	if attempt.State != model.DeliveryStatePending {
		return relayAttemptState{
			done: true, doneState: attemptStateToIntentState(attempt.State), doneError: attempt.Error,
		}, nil
	}

	var deliveredLater, mentionGone, documentGone, commentDeleted bool
	var firstOfPair *string
	if err := tx.QueryRow(ctx, `
		select `+model.MentionAttemptDeliveredLaterSQL("d")+`,
		       `+commentAttemptMentionGone+`,
		       `+commentAttemptDocumentGone+`,
		       coalesce((select c.deleted_at is not null from comments c where c.id = d.comment_id), true),
		       d.queues_unknown_session,
		       (select earliest.id::text from delivery_intents earliest
		        where `+attemptTwinOf("earliest")+`
		          and (earliest.created_at, earliest.id) < (select mine.created_at, mine.id from delivery_intents mine where mine.id = $4)
		        order by earliest.created_at, earliest.id limit 1)
		from comment_deliveries d
		where d.comment_id = $1 and d.target = $2 and d.attempt = $3
	`, intent.PostID, intent.Target, intent.Attempt, intent.ID).Scan(
		&deliveredLater, &mentionGone, &documentGone, &commentDeleted, &c.queuesUnknownSession, &firstOfPair,
	); err != nil {
		return relayAttemptState{}, err
	}
	if firstOfPair != nil {
		return relayAttemptState{firstOfPair: *firstOfPair}, nil
	}

	var renewed time.Time
	var firstTried *time.Time
	if err := tx.QueryRow(ctx, intentClaimMirrorSQL("comment_deliveries", "",
		`comment_id = $1 and target = $2 and attempt = $3 and state = 'pending'
			  and (`+intentClaimHeldHere("$4")+` or `+attemptTwinClaimSQL+`)`, "claimed_at", "$4"),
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
		connectedOnly: attempt.ConnectedOnly || isSessionSwitchComment(c.comment, attempt.Delivery),
	}
	switch {
	case commentDeleted:
		state.refuseReason = deletedPostDeliveryError
	case mentionGone:
		state.refuseReason = undeliverableMentionGone
	case documentGone:
		state.refuseReason = undeliverableDocumentGone
	case deliveredLater:
		state.refuseReason = mentionSupersededError
		c.superseded = true
	}
	return state, nil
}

func attemptTwinOf(row string) string {
	return row + `.post_kind in ('` + model.IntentPostComment + `', '` + model.IntentPostMessage + `', '` + model.IntentPostBroadcast + `')
		          and ` + row + `.post_id = $1 and ` + row + `.target = $2 and ` + row + `.attempt = $3
		          and ` + row + `.id <> $4 and ` + row + `.state = 'pending'`
}

var attemptTwinClaimSQL = `exists (
		      select 1 from delivery_intents twin
		      where ` + attemptTwinOf("twin") + `
		        and twin.claimed_at = comment_deliveries.claimed_at
		  )`

func (c *commentRelay) prepare(ctx context.Context, state relayAttemptState) (resolvedDelivery, *relaySettle, error) {
	claim := state.claim
	comment, err := c.s.loadComment(ctx, c.s.deps.Store.Pool, c.intent.PostID)
	if err != nil {
		return resolvedDelivery{}, nil, err
	}
	c.comment = comment
	created, err := c.s.commentFrameEvent(ctx, c.s.deps.Store.Pool, comment)
	if err != nil {
		return resolvedDelivery{}, nil, err
	}
	resolveFrom := &c.read
	if c.intent.AttemptCount > 0 && c.read.SessionID == nil {
		resolveFrom = nil
	}
	var target ResolvedMention
	var resolveError *string
	if c.queuesUnknownSession {
		target, resolveError = c.s.mentionResolutionFor(ctx,
			ResolvedMention{Target: c.intent.Target, Delivery: c.read.Delivery}, resolveFrom)
	} else {
		target, resolveError = c.s.commentMentionResolution(ctx,
			ResolvedMention{Target: c.intent.Target, Delivery: c.read.Delivery}, resolveFrom, comment.IssueKey)
	}
	if delivered, err := c.deliveredLater(ctx); err != nil {
		return resolvedDelivery{}, nil, err
	} else if delivered {
		c.superseded = true
		failure := mentionSupersededError
		return resolvedDelivery{}, &relaySettle{
			claim: claim, intentState: model.IntentRefused, attemptState: model.DeliveryStateFailed,
			failure: &failure, updateAttempt: true,
		}, nil
	}
	if c.queuesUnknownSession && target.SessionID == nil && target.attemptSessionID != "" &&
		strings.HasPrefix(target.Target, "session:") {
		pinned := target.attemptSessionID
		target.SessionID = &pinned
	}
	if comment.IssueKey == nil && comment.ArtifactID == nil {
		if claim.form, err = c.firstForm(ctx); err != nil {
			return resolvedDelivery{}, nil, err
		}
	}
	recorded, renewed, firstTry, held, err := c.s.recordCommentIntentResolution(ctx, c.intent, comment, target, claim, resolveError)
	if err != nil {
		return resolvedDelivery{}, nil, err
	}
	if !held {
		instead := &relaySettle{
			claim: claim, intentState: model.IntentFailed, attemptState: model.DeliveryStateFailed, updateAttempt: true,
		}
		var deleted bool
		if err := c.s.deps.Store.Pool.QueryRow(ctx, `select `+commentDeletedSQL("$1"), c.intent.PostID).Scan(&deleted); err != nil {
			return resolvedDelivery{}, nil, err
		}
		if deleted {
			failure := deletedPostDeliveryError
			instead.intentState, instead.failure = model.IntentRefused, &failure
		}
		return resolvedDelivery{}, instead, nil
	}
	if carriedWithNoOwner(comment) && recorded.SessionID != nil {
		comment.DirectSessionID = recorded.SessionID
		c.comment = comment
	}
	c.target, c.recorded, c.renewed, c.firstTry = target, recorded, renewed, firstTry

	if err := hydrateCommentReplyBlocks(ctx, c.s.deps.Store.Pool, everyReader, &comment); err != nil {
		return resolvedDelivery{}, nil, fmt.Errorf("read the block comment %s answers for its frame: %w", comment.ID, err)
	}
	event := mentionFrameEvent(created, comment)
	delivery := map[string]any{
		"attempt":    renewed.attempt,
		"mode":       target.Delivery,
		"comment_id": comment.ID,
		"target":     target.Target,
	}
	c.sendsMessageFrame = renewed.form == directPostAsMessage
	if c.sendsMessageFrame {
		if event, delivery, err = messageFrameOf(
			ctx, c.s.deps.Store.Pool, comment, c.intent.Target, renewed.attempt, target.Delivery,
		); err != nil {
			return resolvedDelivery{}, nil, err
		}
	} else if renewed.form == directPostAsComment {
		sides := []model.Comment{comment}
		if _, err := hydrateCommentSides(ctx, c.s.deps.Store.Pool, nil, sides); err != nil {
			return resolvedDelivery{}, nil, fmt.Errorf("read the direct post's attempts for its frame: %w", err)
		}
		if event, err = directPostFrame(created, comment, sides[0].Deliveries); err != nil {
			return resolvedDelivery{}, nil, err
		}
	}
	frame, err := json.Marshal(struct {
		Event    model.Event `json:"event"`
		Delivery any         `json:"delivery"`
	}{
		Event: event, Delivery: delivery,
	})
	if err != nil {
		return resolvedDelivery{}, nil, fmt.Errorf("encode comment mention delivery frame: %w", err)
	}
	wanted := commentExpectsReply(comment)
	if (comment.IssueKey == nil && comment.ArtifactID == nil) || c.queuesUnknownSession {
		wanted = contracts.ExpectsReplyOptional
	}
	connectedOnly := state.connectedOnly
	var directSend *listenerwire.DirectSend
	if !connectedOnly && comment.IssueKey == nil && comment.ArtifactID == nil && comment.BroadcastID == nil &&
		comment.Author.Kind == "user" && comment.Author.Act == nil &&
		strings.HasPrefix(c.intent.Target, "session:") &&
		(target.Delivery == "steer" || target.Delivery == "aside") {
		directSend = &listenerwire.DirectSend{MessageID: comment.ID, Attempt: renewed.attempt}
	}
	c.send = resolvedDelivery{
		target: target, route: target.Target,
		post: c.post(),
		body: comment.Body, idempotencyKey: c.intent.DedupeID, urgency: c.read.Urgency,
		wanted: wanted, frame: frame, connectedOnly: connectedOnly, directSend: directSend,
	}
	return c.send, nil, nil
}

// firstForm is the form of an attempt at a direct post that keeps none yet: the one the deployment
// sets, or the message where the release before this one, which sends no other, tried the attempt.
func (c *commentRelay) firstForm(ctx context.Context) (string, error) {
	if c.intent.PostKind != model.IntentPostComment && c.intent.FirstTriedAt != nil {
		return directPostAsMessage, nil
	}
	set, err := directPostFormOf(ctx, c.s.deps.Store.Pool)
	return set.Form, err
}

func (c *commentRelay) deliveredLater(ctx context.Context) (bool, error) {
	var delivered bool
	if err := c.s.deps.Store.Pool.QueryRow(ctx, `
		select `+model.MentionAttemptDeliveredLaterSQL("d")+`
		from comment_deliveries d
		where d.comment_id = $1 and d.target = $2 and d.attempt = $3
	`, c.intent.PostID, c.intent.Target, c.intent.Attempt).Scan(&delivered); err != nil {
		return false, fmt.Errorf("read whether a later attempt delivered comment %s: %w", c.intent.PostID, err)
	}
	return delivered, nil
}

func (c *commentRelay) undoStopped(ctx context.Context) error {
	return c.s.undoStoppedMentionResolution(ctx, c.intent, c.read, c.recorded)
}

// stampFirstTry dates the attempt's first try right before its send, and keeps the form of that
// send, so a relay that its turn stopped leaves neither. It answers when the attempt was first
// tried, and nil where another process tried or ended it since this relay's claim.
func (c *commentRelay) stampFirstTry(ctx context.Context, state relayAttemptState) (*time.Time, error) {
	tried := state.firstTry(c.intent)
	if !c.firstTry {
		return tried, nil
	}
	var stamped *time.Time
	err := c.s.deps.Store.Pool.QueryRow(ctx, stampFirstTrySQL, c.intent.ID, tried, c.renewed.form).Scan(&stamped)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return stamped, err
}

func (c *commentRelay) createdAt() time.Time { return c.read.CreatedAt }

func (c *commentRelay) answer(ctx context.Context, outcome sendOutcome, state relayAttemptState) (relayAnswer, error) {
	c.repeatsMessageFrame = outcome.duplicate && c.firstTry && c.intent.PostKind != model.IntentPostComment
	answered := listenerAnswered{sessionID: c.recorded.SessionID, resolveError: c.recorded.ResolveError}
	if answer := refusedMentionAnswer(c.target, &c.read, outcome.refused); answer != nil {
		answered.sessionID, answered.resolveError = answer.SessionID, &answer.ResolveError
		outcome.failure = answer.ResolveError
	}
	if outcome.reached != "" {
		answered.sessionID = &outcome.reached
	}
	answer := relayAnswer{handOn: true}
	session := c.target.attemptSessionID
	direct := c.comment.IssueKey == nil && c.comment.ArtifactID == nil
	if (direct || c.queuesUnknownSession) &&
		c.s.mayQueueForUnknownSessionOf(c.intent.Target, session, c.send.connectedOnly, outcome.failure) {
		renewed, held, err := c.s.renewCommentIntentClaim(ctx, c.intent, c.renewed)
		if err != nil {
			return relayAnswer{}, err
		}
		if held {
			c.renewed = renewed
			now, err := c.s.relayNow(ctx)
			if err != nil {
				return relayAnswer{}, err
			}
			if now.Before(state.deadline(c.intent, c.createdAt(), now)) {
				outcome, answer.cutoff = c.s.queueForUnknownSession(ctx, queuedSend{
					sessionID: session, delivery: c.target.Delivery, body: c.send.body, urgency: c.send.urgency, frame: c.send.frame,
				}, c.intent.DedupeID, c.send.wanted, outcome.failure)
				answered.sessionID, answered.resolveError = &session, nil
				answer.secondarySend = true
			}
		}
		answer.handOn = held
	}
	answer.outcome, answer.claim, answer.answered = outcome, c.renewed, answered
	return answer, nil
}

func (c *commentRelay) post() listenerwire.DispatchPost {
	if c.intent.PostKind == model.IntentPostComment {
		return listenerwire.DispatchPost{Kind: listenerwire.DispatchPostComment, ID: c.intent.PostID}
	}
	return listenerwire.DispatchPost{Kind: listenerwire.DispatchPostMessage, ID: c.intent.PostID}
}

func (c *commentRelay) ownerEvents() []model.Event {
	if carriedWithNoOwner(c.comment) {
		return nil
	}
	return []model.Event{commentDeliveryReceipt(c.comment, c.actor, model.CommentDelivery{})}
}

func (c *commentRelay) settleRow(ctx context.Context, tx pgx.Tx, in relaySettle) (settledAttempt, error) {
	if carriedWithNoOwner(c.comment) {
		if err := lockCarriedThread(ctx, tx, c.comment); err != nil {
			return settledAttempt{}, err
		}
	}
	settled, err := c.settleAttemptRow(ctx, tx, in)
	if err != nil {
		return settledAttempt{}, err
	}
	if err := c.moveOwnerOnto(ctx, tx, settled); err != nil {
		return settledAttempt{}, err
	}
	return c.settled(settled, !c.superseded), nil
}

func (c *commentRelay) moveOwnerOnto(ctx context.Context, tx pgx.Tx, row model.CommentDelivery) error {
	if !carriedWithNoOwner(c.comment) || row.SessionID == nil {
		return nil
	}
	if err := moveCarriedOwner(ctx, tx, c.comment, *row.SessionID); err != nil {
		return err
	}
	c.comment.DirectSessionID = row.SessionID
	return nil
}

func carriedWithNoOwner(comment model.Comment) bool {
	return comment.IssueKey == nil && comment.ArtifactID == nil && comment.DirectSessionID == nil
}

func commentDeletedSQL(param string) string {
	return `coalesce((select deleted.deleted_at is not null from comments deleted where deleted.id = ` + param + `::uuid), true)`
}

func carriedThreadHead(comment model.Comment) string {
	if comment.ReplyTo != nil {
		return *comment.ReplyTo
	}
	return comment.ID
}

// lockCarriedThread takes the rows of the posts whose owner moveCarriedOwner moves. A relay takes
// them before the attempt's row, the order in which a take, an answer and a delete of a direct post
// lock the two.
func lockCarriedThread(ctx context.Context, tx pgx.Tx, comment model.Comment) error {
	rows, err := tx.Query(ctx, `select id::text from comments where id = $1::uuid or reply_to = $1::uuid`, carriedThreadHead(comment))
	if err != nil {
		return fmt.Errorf("read the carried post's thread: %w", err)
	}
	thread, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read the carried post's thread: %w", err)
	}
	return refs.LockCommentOwners(ctx, tx, thread)
}

func moveCarriedOwner(ctx context.Context, tx pgx.Tx, comment model.Comment, session string) error {
	head := carriedThreadHead(comment)
	if _, err := tx.Exec(ctx, `
		with moved as (
			update comments set direct_session_id = $2
			where (id = $1::uuid or reply_to = $1::uuid)
			  and direct_session_id is null and carried_role is not null and issue_key is null
			returning id
		)
		insert into comment_owner_moves (comment_id, moved_at)
		select id, now() from moved
		on conflict (comment_id) do update set moved_at = excluded.moved_at`, head, session); err != nil {
		return fmt.Errorf("make the session the owner of the carried post: %w", err)
	}
	return restateMovedThread(ctx, tx, head)
}

// restateMovedThread restates the node of each post of head's thread whose owner moved, in the
// transaction that moved it, since a node's parties are set when the node is written. The bridge's
// trigger writes no node, so a move it records for a base write waits for the census's comment
// pass.
func restateMovedThread(ctx context.Context, tx pgx.Tx, head string) error {
	rows, err := tx.Query(ctx, `
		select m.comment_id::text from comment_owner_moves m join comments c on c.id = m.comment_id
		where c.id = $1::uuid or c.reply_to = $1::uuid
		order by m.comment_id`, head)
	if err != nil {
		return fmt.Errorf("read the owner moves of the carried post's thread: %w", err)
	}
	moved, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read the owner moves of the carried post's thread: %w", err)
	}
	if _, err := refs.RestateOwnerMoves(ctx, tx, moved); err != nil {
		return fmt.Errorf("restate the parties of the carried post's thread: %w", err)
	}
	return nil
}

func (c *commentRelay) settleAttemptRow(ctx context.Context, tx pgx.Tx, in relaySettle) (model.CommentDelivery, error) {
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
			returning `+inboxsql.CommentDeliveryColumnsOf("d"),
			intent.PostID, intent.Target, in.claim.attempt, in.claim.claimedAt,
			in.attemptState, in.failure, intent.ID,
		))
		return row, err
	}
	answered := in.answered != nil
	var sessionID, resolveError *string
	if answered {
		sessionID, resolveError = in.answered.sessionID, in.answered.resolveError
	}
	row, err := scanCommentDelivery(tx.QueryRow(ctx, `
		update comment_deliveries d
		set envelope_id = $5, state = $6, error = $7, duplicate = $8,
		    session_id = case when $10::boolean then $11::text else d.session_id end,
		    resolve_error = case when $10::boolean then $12::text else d.resolve_error end
		from delivery_intents i
		where i.id = $9 and i.state = 'pending'
		  and d.comment_id = $1 and d.target = $2 and d.attempt = $3
		  and d.state = 'pending'
		  and (d.claimed_at = $4 or d.claimed_at = i.claimed_at)
		returning `+inboxsql.CommentDeliveryColumnsOf("d"),
		intent.PostID, intent.Target, in.claim.attempt, in.claim.claimedAt,
		in.envelopeID, in.attemptState, in.failure, in.duplicate, intent.ID,
		answered, sessionID, resolveError,
	))
	return row, err
}

func (c *commentRelay) readRow(ctx context.Context, tx pgx.Tx, claim attemptClaim) (settledAttempt, bool, error) {
	if carriedWithNoOwner(c.comment) {
		if err := tx.QueryRow(ctx, `select direct_session_id from comments where id = $1`, c.intent.PostID).
			Scan(&c.comment.DirectSessionID); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return settledAttempt{}, false, err
		}
	}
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
	receipt := commentDeliveryReceipt(c.comment, c.actor, row)
	if c.repeatsMessageFrame || c.sendsMessageFrame {
		payload := receipt.Payload.(model.CommentDeliveryEventPayload)
		payload.DeliveredAsMessage = true
		receipt.Payload = payload
	}
	return settledAttempt{
		state: row.State, error: row.Error, replied: row.ReplyID != nil, sessionID: session,
		createdAt: row.CreatedAt, receipt: receipt, reached: reached,
		unowned: carriedWithNoOwner(c.comment),
	}
}

func (c *commentRelay) endUnreadable(ctx context.Context, tx pgx.Tx, failure string) (state string, lastError *string, err error) {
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
) (recorded model.CommentDelivery, renewed attemptClaim, firstTry, held bool, err error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return model.CommentDelivery{}, claim, false, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if carriedWithNoOwner(comment) {
		if err := lockCarriedThread(ctx, tx, comment); err != nil {
			return model.CommentDelivery{}, claim, false, false, err
		}
	}
	if err := lockCommentAttemptTx(ctx, tx, comment.ID, target.Target, claim.attempt); err != nil {
		return model.CommentDelivery{}, claim, false, false, err
	}
	renewed = claim
	recorded, err = scanCommentDelivery(tx.QueryRow(ctx, intentSendClaimSQL("comment_deliveries",
		`,
			    delivery = $4,
			    session_id = coalesce(session_id, $5),
			    resolve_error = $6`,
		`comment_id = $1 and target = $2 and attempt = $3 and state = 'pending' and `+intentClaimHeldHere("$7")+`
			  and not `+commentDeletedSQL("$1"),
		inboxsql.CommentDeliveryColumns+", claimed_at", "$7", "$8"),
		comment.ID, target.Target, claim.attempt, target.Delivery, target.SessionID, resolveError, intent.ID, claim.form),
		&renewed.claimedAt, &firstTry, &renewed.form)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.CommentDelivery{
			CommentID: comment.ID, Target: target.Target, Attempt: claim.attempt,
			Delivery: target.Delivery, SessionID: target.SessionID,
		}, claim, false, false, nil
	}
	if err != nil {
		return model.CommentDelivery{}, claim, false, false, err
	}
	if carriedWithNoOwner(comment) && recorded.SessionID != nil {
		if err := moveCarriedOwner(ctx, tx, comment, *recorded.SessionID); err != nil {
			return model.CommentDelivery{}, claim, false, false, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return model.CommentDelivery{}, claim, false, false, err
	}
	return recorded, renewed, firstTry, true, nil
}

func (s *server) renewCommentIntentClaim(
	ctx context.Context, intent model.DeliveryIntent, claim attemptClaim,
) (attemptClaim, bool, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return claim, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockCommentAttemptTx(ctx, tx, intent.PostID, intent.Target, claim.attempt); err != nil {
		return claim, false, err
	}
	renewed := claim
	err = tx.QueryRow(ctx, intentClaimMirrorSQL("comment_deliveries", "",
		`comment_id = $1 and target = $2 and attempt = $3 and state = 'pending' and `+intentClaimHeldHere("$4"),
		"claimed_at", "$4"),
		intent.PostID, intent.Target, claim.attempt, intent.ID).Scan(&renewed.claimedAt, nil)
	if errors.Is(err, pgx.ErrNoRows) {
		return claim, false, nil
	}
	if err != nil {
		return claim, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return claim, false, err
	}
	return renewed, true, nil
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
	err := func() error {
		tx, err := s.begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if err := lockCommentAttemptTx(ctx, tx, intent.PostID, intent.Target, intent.Attempt); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			update comment_deliveries
			set delivery = $4, session_id = $5, resolve_error = $6
			where comment_id = $1 and target = $2 and attempt = $3 and state = 'pending' and accepted_at is null
			  and delivery = $7 and session_id is not distinct from $8 and resolve_error is not distinct from $9
			  and `+intentClaimHeldHere("$10"),
			intent.PostID, intent.Target, intent.Attempt, read.Delivery, read.SessionID, read.ResolveError,
			recorded.Delivery, recorded.SessionID, recorded.ResolveError, intent.ID,
		); err != nil {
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
