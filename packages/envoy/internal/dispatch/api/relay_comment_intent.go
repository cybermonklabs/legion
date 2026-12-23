package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/listenerwire"
)

// commentRelay is a mention's attempt (comment_deliveries) as relayIntent drives it
// (relayedAttempt). Each step records here what the steps after it read.
type commentRelay struct {
	s      *server
	intent model.DeliveryIntent
	// comment is the mention's comment, re-read once the claim is taken so the send carries an
	// edit committed before it, and created its comment.created event, the frame's event.
	comment model.Comment
	created model.Event
	// read is the attempt as the claim read it, and actor whom its receipt and graph write name:
	// the Retry's requester the row records (comment_deliveries.requested_by), else the comment's
	// author.
	read  model.CommentDelivery
	actor model.Actor
	// superseded is the claim's finding that a later attempt delivered the mention: its settle
	// gives back claimed_at = null and records no reached tuple, as supersedeCommentDelivery does.
	superseded bool
	// target is the resolution prepare took, recorded the attempt as that resolution left it,
	// and renewed the claim it renewed.
	target   ResolvedMention
	recorded model.CommentDelivery
	renewed  attemptClaim
}

func (c *commentRelay) load(ctx context.Context) (bool, error) {
	comment, err := c.s.loadComment(ctx, c.s.deps.Store.Pool, c.intent.PostID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	created, err := c.s.loadCommentCreatedEvent(ctx, c.s.deps.Store.Pool, comment)
	if err != nil {
		return false, err
	}
	c.comment, c.created, c.actor = comment, created, comment.Author
	return true, nil
}

// inspectAndClaim checks the mention's attempt row and re-takes the relay's claim in one short
// transaction (Decision 1), held as every write of the attempt is (holding):
//   - if the attempt is already settled, reports done with its state;
//   - if the claim on it is another sender's and still live, reports heldByOther
//     (intentClaimHeldHere);
//   - if the comment was deleted, the mention removed, the document gone, or a later attempt
//     delivered the mention, re-takes the claim and reports refuseReason, in the order the
//     delivery sweep settles those causes in (settleUndeliverableMention: the mention gone
//     before the document gone);
//   - otherwise renews claimed_at on both comment_deliveries and delivery_intents to the same
//     now() value and stamps the intent's first try.
func (c *commentRelay) inspectAndClaim(ctx context.Context) (relayAttemptState, error) {
	var state relayAttemptState
	if err := c.holding(ctx, RelayClaimApplicationName, func(tx pgx.Tx) (bool, error) {
		var err error
		state, err = c.claimTx(ctx, tx)
		return !state.claim.claimedAt.IsZero(), err
	}); err != nil {
		return relayAttemptState{}, err
	}
	return state, nil
}

// claimTx is inspectAndClaim's reads and its claim in tx. It answers a state with a claim where
// it took one, which its transaction commits, and a done or heldByOther state, which writes
// nothing, otherwise.
func (c *commentRelay) claimTx(ctx context.Context, tx pgx.Tx) (relayAttemptState, error) {
	intent := c.intent
	// The row lock is a statement over comment_deliveries alone, as the Retry's claim
	// (claimCommentDeliveryAttempt) takes it: a `for update` whose from-list named comments or
	// artifacts would lock an owner row, which the owner lock's rule refuses
	// (TestNoForUpdateOnOwnerTables). The facts that decide a refusal are read plainly in the
	// statement after it, inside the same transaction, so they are read under that lock.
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
	if attempt.State != model.DeliveryStatePending {
		return relayAttemptState{
			done: true, doneState: attemptStateToIntentState(attempt.State), doneError: attempt.Error,
		}, nil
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

	// The attempt row is locked by the read above, so the claim this statement reads on the
	// intent and the one it writes on both rows are one act.
	var renewed time.Time
	if err := tx.QueryRow(ctx, intentClaimMirrorSQL("comment_deliveries", "",
		`comment_id = $1 and target = $2 and attempt = $3 and state = 'pending'
			  and `+intentClaimHeldHere("$4"), "claimed_at", "$4"),
		intent.PostID, intent.Target, intent.Attempt, intent.ID).Scan(&renewed); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			if heldUntil == nil {
				return relayAttemptState{}, errors.New("held comment attempt has no claim time")
			}
			return relayAttemptState{heldByOther: true, heldUntil: *heldUntil}, nil
		}
		return relayAttemptState{}, err
	}
	state := relayAttemptState{claim: attemptClaim{attempt: attempt.Attempt, claimedAt: renewed}}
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

func (c *commentRelay) key() mentionKey {
	return mentionKey{comment: c.intent.PostID, target: c.intent.Target, attempt: c.intent.Attempt}
}

func (c *commentRelay) holding(ctx context.Context, prefix string, write func(pgx.Tx) (bool, error)) error {
	_, err := writeHoldingCommentOwners(ctx, c.s, prefix, commentListOwners(c.comment), []mentionKey{c.key()},
		func(tx pgx.Tx) (struct{}, bool, error) {
			commit, err := write(tx)
			return struct{}{}, commit, err
		})
	return err
}

// prepare re-reads the comment's latest body under the claim, so an edit committed before the
// send is carried in the frame and the body; resolves the mention through the listener with no
// transaction held; records that resolution on the attempt (recordCommentIntentResolution); and
// builds the send. On a retry (AttemptCount > 0) it resolves from a pinned session only, so an
// earlier try's resolve error does not short-circuit re-resolution. A mention of an unheld Legion
// role of the comment's own issue resolves to the kept form (commentMentionResolution,
// keptForIssueRole). A claim another sender or a delete moved while it resolved is settled
// instead, which reads which (settleRelayIntent).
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
	recorded, renewed, held, err := c.s.recordCommentIntentResolution(ctx, c.intent, comment, target, claim, resolveError)
	if err != nil {
		return resolvedDelivery{}, nil, err
	}
	if !held {
		return resolvedDelivery{}, &relaySettle{
			claim: claim, intentState: model.IntentFailed, attemptState: model.DeliveryStateFailed, updateAttempt: true,
		}, nil
	}
	c.target, c.recorded, c.renewed = target, recorded, renewed

	frame, err := json.Marshal(struct {
		Event    model.Event `json:"event"`
		Delivery any         `json:"delivery"`
	}{
		Event: mentionFrameEvent(c.created, comment),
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
	}, nil, nil
}

func (c *commentRelay) undoStopped(ctx context.Context) error {
	return c.s.undoStoppedMentionResolution(ctx, c.intent, c.comment, c.read, c.recorded)
}

func (c *commentRelay) createdAt() time.Time { return c.recorded.CreatedAt }

// answer records the session and resolve error the listener's own answer names where it names
// one: a send to a redirected session the listener refused records the listener's own session
// for the route and that answer as its resolve error and failure (refusedMentionAnswer), and a
// role publish records the session it reached - the role's stopped agent or a live holder -
// whose reply answers it. Otherwise the attempt keeps what the resolution recorded.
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
		returning d.comment_id::text, d.target, d.attempt, d.delivery, d.session_id, d.envelope_id, d.duplicate, d.state, d.error, d.resolve_error, d.reply_id::text, d.created_at`,
		intent.PostID, intent.Target, in.claim.attempt, in.claim.claimedAt,
		in.envelopeID, in.attemptState, in.failure, in.duplicate, intent.ID,
		answered, sessionID, resolveError,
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

// settled is row as a settle reads it, with the receipt read off it.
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

// recordCommentIntentResolution records the listener resolution on comment_deliveries and renews
// claimed_at on both comment_deliveries and delivery_intents in one statement so the claim stays
// mirrored while the send runs (Decision 1). It takes the attempt while it carries the intent's
// own claim, renewed by the outbox since the relay's claim or not, or a claim no sender holds
// (intentClaimHeldHere), as the relay's first claim does, and reads that claim under the attempt
// row's lock (lockCommentAttemptTx), in a transaction held as every write of the attempt is
// (writeHoldingCommentOwners). Another sender's live claim, or a settled attempt, leaves held
// false, and the settle that follows reads which.
func (s *server) recordCommentIntentResolution(
	ctx context.Context,
	intent model.DeliveryIntent,
	comment model.Comment,
	target ResolvedMention,
	claim attemptClaim,
	resolveError *string,
) (model.CommentDelivery, attemptClaim, bool, error) {
	renewed, held := claim, false
	recorded, err := writeHoldingCommentOwners(ctx, s, RelayResolutionApplicationName, commentListOwners(comment),
		[]mentionKey{{comment: comment.ID, target: target.Target, attempt: claim.attempt}},
		func(tx pgx.Tx) (model.CommentDelivery, bool, error) {
			if err := lockCommentAttemptTx(ctx, tx, comment.ID, target.Target, claim.attempt); err != nil {
				return model.CommentDelivery{}, false, err
			}
			row, err := scanCommentDelivery(tx.QueryRow(ctx, intentClaimMirrorSQL("comment_deliveries",
				`,
			    delivery = $4,
			    session_id = coalesce(session_id, $5),
			    resolve_error = $6`,
				`comment_id = $1 and target = $2 and attempt = $3 and state = 'pending' and `+intentClaimHeldHere("$7"),
				inboxsql.CommentDeliveryColumns+", claimed_at", "$7"),
				comment.ID, target.Target, claim.attempt, target.Delivery, target.SessionID, resolveError, intent.ID),
				&renewed.claimedAt)
			if errors.Is(err, pgx.ErrNoRows) {
				return model.CommentDelivery{}, false, nil
			}
			held = err == nil
			return row, held, err
		})
	if err != nil {
		return model.CommentDelivery{}, claim, false, err
	}
	if !held {
		return model.CommentDelivery{
			CommentID: comment.ID, Target: target.Target, Attempt: claim.attempt,
			Delivery: target.Delivery, SessionID: target.SessionID,
		}, claim, false, nil
	}
	return recorded, renewed, true, nil
}

// lockCommentAttemptTx locks the mention attempt's row for the rest of tx, as
// commentRelay.inspectAndClaim's read does, before a write that compares the attempt's claim with
// the intent's (intentClaimHeldHere). That write then reads both claims after the lock: a renewal
// by the outbox (renewPendingIntentClaims in internal/dispatch/outbox), which writes the attempt
// row and then the intent in one statement, has committed before it or waits for tx. Without the
// lock, a write that waited on the row a renewal held would compare the renewed attempt with the
// intent's claim as it stood before that renewal, and miss.
func lockCommentAttemptTx(ctx context.Context, tx pgx.Tx, commentID, target string, attempt int) error {
	_, err := tx.Exec(ctx, `
		select 1 from comment_deliveries where comment_id = $1 and target = $2 and attempt = $3 for update
	`, commentID, target, attempt)
	return err
}

// undoStoppedMentionResolution puts back, on a mention's attempt, what
// recordCommentIntentResolution wrote there (recorded) - the mode, the session and the resolve
// error - to what the relay's claim read (read), once the relay's turn stopped it
// (model.ErrSendTurnStopped). The relay sends nothing, and its next try, behind the intent before
// it on its chain, resolves the mention as if this one had never started: a role's holder at
// that try, not the holder this one found. The claim and the intent's first-try stamp stay: the
// relay held the attempt, and the listener take-over window counts from that first try.
//
// It writes only while the attempt is pending, still holds what the record wrote and carries the
// intent's own claim - the one the record left, or the outbox's renewal of it while the relay
// waited for its turn (intentClaimHeldHere) - read under the row's lock (lockCommentAttemptTx);
// an attempt another sender took or settled meanwhile is left as it is. A record that wrote back
// what the claim read - a resumed attempt's, resolved from what its row holds - leaves nothing to
// put back, and the undo writes nothing, as unpinStoppedMessageIntent writes nothing for an
// attempt pinned before its relay. Its transaction is held as every write of the attempt is
// (writeHoldingCommentOwners). A failure is logged and returned as the relay's error, the turn
// having stopped the intents behind it already.
func (s *server) undoStoppedMentionResolution(
	ctx context.Context, intent model.DeliveryIntent, comment model.Comment, read, recorded model.CommentDelivery,
) error {
	if read.Delivery == recorded.Delivery && equalStringPointers(read.SessionID, recorded.SessionID) &&
		equalStringPointers(read.ResolveError, recorded.ResolveError) {
		return nil
	}
	_, err := writeHoldingCommentOwners(ctx, s, RelayUndoApplicationName, commentListOwners(comment),
		[]mentionKey{{comment: intent.PostID, target: intent.Target, attempt: intent.Attempt}},
		func(tx pgx.Tx) (struct{}, bool, error) {
			if err := lockCommentAttemptTx(ctx, tx, intent.PostID, intent.Target, intent.Attempt); err != nil {
				return struct{}{}, false, err
			}
			_, err := tx.Exec(ctx, `
			update comment_deliveries
			set delivery = $4, session_id = $5, resolve_error = $6
			where comment_id = $1 and target = $2 and attempt = $3 and state = 'pending'
			  and delivery = $7 and session_id is not distinct from $8 and resolve_error is not distinct from $9
			  and `+intentClaimHeldHere("$10"),
				intent.PostID, intent.Target, intent.Attempt, read.Delivery, read.SessionID, read.ResolveError,
				recorded.Delivery, recorded.SessionID, recorded.ResolveError, intent.ID,
			)
			return struct{}{}, err == nil, err
		})
	if err != nil {
		slog.Error("dispatch: put back the resolution of a mention whose relay its turn stopped",
			"intent", intent.ID, "comment", intent.PostID, "target", intent.Target, "attempt", intent.Attempt, "error", err)
		return fmt.Errorf("put back the resolution of a mention whose relay its turn stopped: %w", err)
	}
	return nil
}
