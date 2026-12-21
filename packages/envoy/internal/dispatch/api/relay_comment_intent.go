package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"time"

	"github.com/jackc/pgx/v5"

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
	// superseded is the claim's finding that a later attempt delivered the mention, or for a
	// carried post stands in its place: its settle gives back claimed_at = null and records no
	// reached tuple, as supersedeCommentDelivery does.
	superseded bool
	// carried is that the post has no comment.created of its own - a carried post, which the copy
	// or the mirror made from a message - so its frame's header is read from its row
	// (carriedCreatedEvent).
	carried bool
	// target is the resolution prepare took, recorded the attempt as that resolution left it,
	// and renewed the claim it renewed; send is the send prepare built.
	target   ResolvedMention
	recorded model.CommentDelivery
	renewed  attemptClaim
	send     resolvedDelivery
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
	if errors.Is(err, pgx.ErrNoRows) {
		c.carried = true
		created, err = c.s.carriedCreatedEvent(ctx, c.s.deps.Store.Pool, comment)
	}
	if err != nil {
		return false, err
	}
	c.comment, c.created, c.actor = comment, created, comment.Author
	return true, nil
}

// carriedCreatedEvent is the comment.created a carried post's frame is built on. A carried post
// has only message.* events, so its header is read from the comment row, as a frame with no
// stored event is built (sendSystemFrame): id and seq 0, not notifying, the post's author and
// creation, its issue and that issue's project for a carried issue post and none for any other,
// and no document; its payload is the post as its row and its attempts hold it. No reader keys a
// frame on its event's id or seq, only on delivery.comment_id and delivery.attempt.
func (s *server) carriedCreatedEvent(ctx context.Context, q queryer, comment model.Comment) (model.Event, error) {
	project := ""
	if comment.IssueKey != nil {
		if err := q.QueryRow(ctx, `select project_key from issues where key = $1`, *comment.IssueKey).Scan(&project); err != nil {
			return model.Event{}, fmt.Errorf("read the project of the carried post's issue: %w", err)
		}
	}
	sides := []model.Comment{comment}
	if err := hydrateCommentSides(ctx, q, sides); err != nil {
		return model.Event{}, fmt.Errorf("read the carried post's mentions and attempts: %w", err)
	}
	return model.Event{
		Type: "comment.created", IssueKey: comment.IssueKey, Project: project,
		Actor: comment.Author, CreatedAt: comment.CreatedAt,
		Payload: model.CommentEventPayload{Comment: sides[0]},
	}, nil
}

// isSessionSwitchComment is isSessionSwitch over a comment: a post of a direct conversation, no
// broadcast's copy, that a person wrote themselves, sent as a Send or an Aside, whose body is one
// switch line. Its sends ask the listener for a session that is running now.
func isSessionSwitchComment(comment model.Comment, delivery string) bool {
	return comment.IssueKey == nil && comment.ArtifactID == nil && comment.BroadcastID == nil &&
		comment.Author.Kind == "user" && comment.Author.Act == nil &&
		(delivery == "aside" || delivery == "steer") && isSessionSwitchCommand(comment.Body)
}

// inspectAndClaim checks the mention's attempt row and re-takes the relay's claim in one short
// transaction (Decision 1):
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
	intent := c.intent
	tx, err := c.s.begin(ctx)
	if err != nil {
		return relayAttemptState{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// The row lock is a statement over comment_deliveries alone, as the Retry's claim
	// (claimCommentDeliveryAttempt) takes it: a `for update` whose from-list named comments or
	// artifacts would lock an owner row, which the owner lock's rule refuses
	// (TestNoForUpdateOnOwnerTables). The facts that decide a refusal are read plainly in the
	// statement after it, inside the same transaction, so they are read under that lock.
	var heldUntil *time.Time
	attempt, err := scanCommentDelivery(tx.QueryRow(ctx, `
		select `+commentDeliveryColumns+`, d.claimed_at + `+model.DeliveryClaimLapseInterval+`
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

	var deliveredLater, laterStands, newerOtherMode, mentionGone, documentGone, commentDeleted bool
	if err := tx.QueryRow(ctx, `
		select `+model.MentionAttemptDeliveredLaterSQL("d")+`,
		       not `+model.MentionAttemptStandsSQL("d")+`,
		       exists (
		           select 1 from comment_deliveries later
		           where later.comment_id = d.comment_id and later.target = d.target and later.attempt > d.attempt
		             and later.state <> 'failed' and later.delivery <> d.delivery
		       ),
		       `+commentAttemptMentionGone+`,
		       `+commentAttemptDocumentGone+`,
		       coalesce((select c.deleted_at is not null from comments c where c.id = d.comment_id), true)
		from comment_deliveries d
		where d.comment_id = $1 and d.target = $2 and d.attempt = $3
	`, intent.PostID, intent.Target, intent.Attempt).Scan(
		&deliveredLater, &laterStands, &newerOtherMode, &mentionGone, &documentGone, &commentDeleted,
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
	if err := tx.Commit(ctx); err != nil {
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
	case deliveredLater, c.carried && laterStands:
		// Of a carried post's attempts to one target only the latest is sent: an earlier one
		// still pending, which a later attempt stands in the place of, is superseded unsent.
		state.refuseReason = mentionSupersededError
		c.superseded = true
	case newerOtherMode:
		// A Retry in another mode opened while this relay held the attempt, under that mode's own
		// key, takes its place, as a message's does (newerMessageAttemptInAnotherModeStands): sent
		// too, this attempt would hand the recipient a second copy.
		state.refuseReason = supersededByModeChangeText
		c.superseded = true
	}
	return state, nil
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
	if carriedWithNoOwner(comment) && recorded.SessionID != nil {
		comment.DirectSessionID = recorded.SessionID
		c.comment = comment
	}
	c.target, c.recorded, c.renewed = target, recorded, renewed

	event := mentionFrameEvent(c.created, comment)
	if comment.IssueKey == nil && comment.ArtifactID == nil {
		// A direct post's frame lists the post's attempts as they stand, the one it delivers
		// among them, with the urgency each carries.
		sides := []model.Comment{comment}
		if err := hydrateCommentSides(ctx, c.s.deps.Store.Pool, sides); err != nil {
			return resolvedDelivery{}, nil, fmt.Errorf("read the direct post's attempts for its frame: %w", err)
		}
		event = framedDeliveries(event, sides[0].Deliveries)
	}
	frame, err := json.Marshal(struct {
		Event    model.Event `json:"event"`
		Delivery any         `json:"delivery"`
	}{
		Event: event,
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
	c.send = resolvedDelivery{
		target: target, route: target.Target,
		post: listenerwire.DispatchPost{Kind: listenerwire.DispatchPostComment, ID: comment.ID},
		body: comment.Body, idempotencyKey: c.intent.DedupeID, urgency: c.read.Urgency,
		wanted: commentExpectsReply(comment), frame: frame,
		connectedOnly: c.read.ConnectedOnly || isSessionSwitchComment(comment, target.Delivery),
	}
	return c.send, nil, nil
}

// framedDeliveries is event with its payload's deliveries replaced by deliveries: a copy, never a
// write, since the caller may hand one event to every mention of its comment (mentionFrameEvent).
func framedDeliveries(event model.Event, deliveries []model.CommentDelivery) model.Event {
	switch payload := event.Payload.(type) {
	case model.CommentEventPayload:
		payload.Deliveries = deliveries
		event.Payload = payload
	case map[string]any:
		copied := maps.Clone(payload)
		copied["deliveries"] = deliveries
		event.Payload = copied
	}
	return event
}

func (c *commentRelay) undoStopped(ctx context.Context) error {
	return c.s.undoStoppedMentionResolution(ctx, c.intent, c.read, c.recorded)
}

func (c *commentRelay) createdAt() time.Time { return c.recorded.CreatedAt }

// answer records the session and resolve error the listener's own answer names where it names
// one: a send to a redirected session the listener refused records the listener's own session
// for the route and that answer as its resolve error and failure (refusedMentionAnswer), and a
// role publish records the session it reached - the role's stopped agent or a live holder -
// whose reply answers it. Otherwise the attempt keeps what the resolution recorded.
func (c *commentRelay) answer(ctx context.Context, outcome sendOutcome) (relayAnswer, error) {
	answered := listenerAnswered{sessionID: c.recorded.SessionID, resolveError: c.recorded.ResolveError}
	if answer := refusedMentionAnswer(c.target, &c.read, outcome.refused); answer != nil {
		answered.sessionID, answered.resolveError = answer.SessionID, &answer.ResolveError
		outcome.failure = answer.ResolveError
	}
	if outcome.reached != "" {
		answered.sessionID = &outcome.reached
	}
	answer := relayAnswer{handOn: true}
	// A post of a direct conversation to a session no store of the listener's holds is queued
	// by Dispatch itself, as a direct message is (messageRelay.answer); a mention in an issue's or
	// a document's comment keeps its failure.
	session := c.target.attemptSessionID
	if c.comment.IssueKey == nil && c.comment.ArtifactID == nil &&
		c.s.mayQueueForUnknownSessionOf(c.intent.Target, session, c.send.connectedOnly, outcome.failure) {
		renewed, held, err := c.s.renewCommentIntentClaim(ctx, c.intent, c.renewed)
		if err != nil {
			return relayAnswer{}, err
		}
		if held {
			c.renewed = renewed
			outcome, answer.cutoff = c.s.queueForUnknownSession(ctx, queuedSend{
				sessionID: session, delivery: c.target.Delivery, body: c.send.body, urgency: c.send.urgency, frame: c.send.frame,
			}, c.intent.DedupeID, c.send.wanted, outcome.failure)
			answered.sessionID, answered.resolveError = &session, nil
		}
		answer.handOn = held
	}
	answer.outcome, answer.claim, answer.answered = outcome, c.renewed, answered
	return answer, nil
}

func (c *commentRelay) post() listenerwire.DispatchPost {
	return listenerwire.DispatchPost{Kind: listenerwire.DispatchPostComment, ID: c.intent.PostID}
}

func (c *commentRelay) ownerEvents() []model.Event {
	if carriedWithNoOwner(c.comment) {
		return nil
	}
	return []model.Event{commentDeliveryReceipt(c.comment, c.actor, model.CommentDelivery{})}
}

func (c *commentRelay) settleRow(ctx context.Context, tx pgx.Tx, in relaySettle) (settledAttempt, error) {
	settled, err := c.settleAttemptRow(ctx, tx, in)
	if err != nil {
		return settledAttempt{}, err
	}
	if err := c.moveOwnerOnto(ctx, tx, settled); err != nil {
		return settledAttempt{}, err
	}
	return c.settled(settled, !c.superseded), nil
}

// moveOwnerOnto makes the session row names the owner of a carried post to a role that no session
// owns, in tx and before any event of the post is appended, so its receipt has its session's lane.
// A post that has an owner, and an attempt that names no session, are left as they are.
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

// carriedWithNoOwner is that comment is a carried post to a role that no session owns yet: no
// issue, no document and no owner session.
func carriedWithNoOwner(comment model.Comment) bool {
	return comment.IssueKey == nil && comment.ArtifactID == nil && comment.DirectSessionID == nil
}

// moveCarriedOwner makes session the owner of the thread of comment, a carried post to a role that
// no session owns yet, once: mirror_move_owner sets it on the thread's head and on each of its
// replies that has none, and records each move, whose node's parties the graph census restates at
// its next tick (graphcensus.restateMovedOwners).
func moveCarriedOwner(ctx context.Context, tx pgx.Tx, comment model.Comment, session string) error {
	head := comment.ID
	if comment.ReplyTo != nil {
		head = *comment.ReplyTo
	}
	if _, err := tx.Exec(ctx, `select mirror_move_owner($1::uuid, $2)`, head, session); err != nil {
		return fmt.Errorf("make the session the owner of the carried post: %w", err)
	}
	return nil
}

// settleAttemptRow is settleRow's write of the attempt row.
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
			returning `+commentDeliveryColumnsOf("d"),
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
		returning `+commentDeliveryColumnsOf("d"),
		intent.PostID, intent.Target, in.claim.attempt, in.claim.claimedAt,
		in.envelopeID, in.attemptState, in.failure, in.duplicate, intent.ID,
		answered, sessionID, resolveError,
	))
	return row, err
}

func (c *commentRelay) readRow(ctx context.Context, tx pgx.Tx, claim attemptClaim) (settledAttempt, bool, error) {
	if carriedWithNoOwner(c.comment) {
		// A holder's answer may have set the owner since the claim read the post.
		if err := tx.QueryRow(ctx, `select direct_session_id from comments where id = $1`, c.intent.PostID).
			Scan(&c.comment.DirectSessionID); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return settledAttempt{}, false, err
		}
	}
	var mine bool
	row, err := scanCommentDelivery(tx.QueryRow(ctx, `
		select `+commentDeliveryColumns+`, claimed_at is not distinct from $4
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
		unowned: carriedWithNoOwner(c.comment),
	}
}

// recordCommentIntentResolution records the listener resolution on comment_deliveries and renews
// claimed_at on both comment_deliveries and delivery_intents in one statement so the claim stays
// mirrored while the send runs (Decision 1). It takes the attempt while it carries the intent's
// own claim, renewed by the outbox since the relay's claim or not, or a claim no sender holds
// (intentClaimHeldHere), as the relay's first claim does, and reads that claim under the attempt
// row's lock (lockCommentAttemptTx). Another sender's live claim, or a settled attempt, leaves
// held false, and the settle that follows reads which. A resolution that names a session on an
// attempt of a carried post that no session owns makes that session its owner in the same
// transaction, before the frame is built, so the frame names it.
func (s *server) recordCommentIntentResolution(
	ctx context.Context,
	intent model.DeliveryIntent,
	comment model.Comment,
	target ResolvedMention,
	claim attemptClaim,
	resolveError *string,
) (model.CommentDelivery, attemptClaim, bool, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return model.CommentDelivery{}, claim, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockCommentAttemptTx(ctx, tx, comment.ID, target.Target, claim.attempt); err != nil {
		return model.CommentDelivery{}, claim, false, err
	}
	renewed := claim
	recorded, err := scanCommentDelivery(tx.QueryRow(ctx, intentClaimMirrorSQL("comment_deliveries",
		`,
			    delivery = $4,
			    session_id = coalesce(session_id, $5),
			    resolve_error = $6`,
		`comment_id = $1 and target = $2 and attempt = $3 and state = 'pending' and `+intentClaimHeldHere("$7"),
		commentDeliveryColumns+", claimed_at", "$7"),
		comment.ID, target.Target, claim.attempt, target.Delivery, target.SessionID, resolveError, intent.ID),
		&renewed.claimedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.CommentDelivery{
			CommentID: comment.ID, Target: target.Target, Attempt: claim.attempt,
			Delivery: target.Delivery, SessionID: target.SessionID,
		}, claim, false, nil
	}
	if err != nil {
		return model.CommentDelivery{}, claim, false, err
	}
	if carriedWithNoOwner(comment) && recorded.SessionID != nil {
		if err := moveCarriedOwner(ctx, tx, comment, *recorded.SessionID); err != nil {
			return model.CommentDelivery{}, claim, false, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return model.CommentDelivery{}, claim, false, err
	}
	return recorded, renewed, true, nil
}

// renewCommentIntentClaim renews the relay's claim on a mention's attempt in a transaction of its
// own, under the attempt row's lock (lockCommentAttemptTx), for the relay's re-check before it
// queues a direct post for a session the listener has no record of (queueForUnknownSession), as
// renewMessageIntentClaim does for a message. It answers claim unchanged, and held = false, where
// another sender holds the attempt live or it was settled meanwhile.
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
		intent.PostID, intent.Target, claim.attempt, intent.ID).Scan(&renewed.claimedAt)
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
// attempt pinned before its relay. A failure is logged and returned as the relay's error, the
// turn having stopped the intents behind it already.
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
			where comment_id = $1 and target = $2 and attempt = $3 and state = 'pending'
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
