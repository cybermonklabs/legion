package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/listenerwire"
)

type messageRelay struct {
	s               *server
	intent          model.DeliveryIntent
	message         model.Message
	schema          sendSchema
	paired          bool
	marked          bool
	send            commentSend
	comment         model.Comment
	read            model.MessageDelivery
	urgency         *string
	connectedOnly   bool
	actor           model.Actor
	title           string
	pending         pendingMessageDelivery
	isConnectedOnly bool
	claimed         relayAttemptState
}

func (m *messageRelay) load(ctx context.Context) (bool, error) {
	message, err := m.s.loadMessage(ctx, m.s.deps.Store.Pool, "", m.intent.PostID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	m.message, m.actor = message, message.Author
	return true, nil
}

func (m *messageRelay) inspectAndClaim(ctx context.Context) (relayAttemptState, error) {
	intent := m.intent
	tx, err := m.s.begin(ctx)
	if err != nil {
		return relayAttemptState{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, m.schema, err = m.s.enterAttemptWrite(ctx, tx); err != nil {
		return relayAttemptState{}, err
	}

	var deleted bool
	var heldUntil *time.Time
	attempt, err := scanMessageDelivery(tx.QueryRow(ctx, `
		select `+messageDeliveryColumns+`,
		       d.urgency, `+model.ConnectedOnlySQL+`,
		       coalesce((select m.deleted_at is not null from messages m where m.id = d.message_id), true),
		       d.claimed_at + `+model.DeliveryClaimLapseInterval+`
		from message_deliveries d
		where d.message_id = $1 and d.attempt = $2 and `+model.MessageAttemptTargetSQL(m.schema.witness, "d")+` = $3
		for update of d
	`, intent.PostID, intent.Attempt, intent.Target), &m.urgency, &m.connectedOnly, &deleted, &heldUntil)
	if errors.Is(err, pgx.ErrNoRows) {
		return relayAttemptState{done: true, doneState: model.IntentRefused}, nil
	}
	if err != nil {
		return relayAttemptState{}, err
	}
	m.read = attempt
	if attempt.RequestedBy != nil {
		m.actor = *attempt.RequestedBy
	}
	if state, decided, err := passedOverThenDone(ctx, tx, `
		select `+model.LaterReleaseMessageAttemptSQL(m.schema.witness, "d")+`, false
		from message_deliveries d
		where d.message_id = $1 and d.attempt = $2`,
		[]any{intent.PostID, intent.Attempt}, attempt.State, attempt.Error); err != nil || decided {
		return state, err
	}
	mentionGone, err := m.readMarkedComment(ctx, tx)
	if err != nil {
		return relayAttemptState{}, err
	}

	var renewed time.Time
	var firstTried *time.Time
	if err := tx.QueryRow(ctx, intentClaimMirrorSQL("message_deliveries", "",
		`message_id = $1 and attempt = $2 and state = 'pending'
			  and (`+intentClaimHeldHere("$3")+` or `+model.PairedCommentIntentHoldsClaimSQL(m.schema.witness, "message_deliveries")+`)`,
		"claimed_at", "$3"),
		intent.PostID, intent.Attempt, intent.ID).Scan(&renewed, &firstTried); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			if heldUntil == nil {
				return relayAttemptState{}, errors.New("held message attempt has no claim time")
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
	case deleted:
		state.refuseReason = deletedPostDeliveryError
	case mentionGone:
		state.refuseReason = undeliverableMentionGone
	}
	m.claimed = state
	return state, nil
}

func (m *messageRelay) readMarkedComment(ctx context.Context, tx pgx.Tx) (mentionGone bool, err error) {
	address, found, err := messageAttemptComment(ctx, tx, m.schema, m.intent.PostID, m.intent.Attempt)
	if err != nil || !found {
		return false, err
	}
	if m.send, err = readCommentSend(ctx, tx, m.schema, m.intent.PostID, address.target, address.attempt); err != nil {
		return false, err
	}
	m.paired, m.send.messageAttempt = true, m.intent.Attempt
	if _, m.marked, err = m.send.marked(); err != nil || !m.marked {
		return false, err
	}
	if m.comment, err = m.s.loadComment(ctx, tx, m.intent.PostID); err != nil {
		return false, err
	}
	err = tx.QueryRow(ctx, `
		select `+commentAttemptMentionGone+` from comment_deliveries d
		where d.comment_id = $1 and d.target = $2 and d.attempt = $3
	`, m.intent.PostID, address.target, address.attempt).Scan(&mentionGone)
	return mentionGone, err
}

func (m *messageRelay) resolve(ctx context.Context) ResolvedMention {
	route := m.intent.Target
	if m.read.SessionID != "" {
		route = "session:" + m.read.SessionID
	}
	resolved := m.s.resolveMentionTarget(ctx, route, m.read.Delivery)
	if m.marked {
		resolved, _ = keptForIssueRole(resolved, m.message.IssueKey)
	}
	return resolved
}

func (m *messageRelay) prepare(ctx context.Context, claim attemptClaim) (resolvedDelivery, *relaySettle, error) {
	resolved := m.resolve(ctx)
	stands, err := m.s.newerMessageAttemptInAnotherModeStands(ctx, m.schema, m.intent, m.read.Delivery)
	if err != nil {
		return resolvedDelivery{}, nil, err
	}
	if stands {
		failure := supersededByModeChangeText
		return resolvedDelivery{}, &relaySettle{
			claim: claim, intentState: model.IntentRefused, attemptState: model.DeliveryStateFailed,
			failure: &failure, updateAttempt: true,
		}, nil
	}
	m.title = resolved.title
	pending, held, err := m.s.prepareMessageIntentSend(ctx, m.intent, m.message, resolved, claim, m.urgency, m.connectedOnly)
	if err != nil {
		return resolvedDelivery{}, nil, err
	}
	if !held {
		return resolvedDelivery{}, &relaySettle{
			claim: claim, intentState: model.IntentFailed, attemptState: model.DeliveryStateFailed, updateAttempt: true,
		}, nil
	}
	m.message, m.pending = pending.message, pending
	m.isConnectedOnly = pending.connectedOnly || isSessionSwitch(m.message, pending.resolved.Delivery)
	if m.marked {
		return m.prepareMarked(ctx)
	}
	var directSend *listenerwire.DirectSend
	if !m.isConnectedOnly && m.message.IssueKey == nil && m.message.BroadcastID == nil &&
		m.message.Author.Kind == "user" && m.message.Author.Act == nil &&
		strings.HasPrefix(m.intent.Target, "session:") &&
		(pending.resolved.Delivery == "steer" || pending.resolved.Delivery == "aside") {
		directSend = &listenerwire.DirectSend{MessageID: m.message.ID, Attempt: pending.attempt}
	}
	return resolvedDelivery{
		target: pending.resolved, route: m.intent.Target, post: m.post(),
		body: m.message.Body, idempotencyKey: m.intent.DedupeID, urgency: pending.urgency,
		wanted: contracts.ExpectsReplyOptional, frame: pending.frame, connectedOnly: m.isConnectedOnly,
		directSend: directSend,
	}, nil, nil
}

func (m *messageRelay) prepareMarked(ctx context.Context) (resolvedDelivery, *relaySettle, error) {
	sending, err := m.s.recordFirstTry(ctx, m.schema, m.send)
	if err != nil {
		return resolvedDelivery{}, nil, err
	}
	m.send = sending
	session := m.pending.resolved.attemptSessionID
	answered, err := sending.answeredBy(ctx, m.s.deps.Store.Pool, session)
	if err != nil {
		return resolvedDelivery{}, nil, err
	}
	if answered {
		return resolvedDelivery{}, &relaySettle{
			claim: m.pending.attemptClaim, intentState: model.IntentSent, attemptState: model.DeliveryStateSent,
			duplicate: true, updateAttempt: true,
		}, nil
	}
	if m.pending.frame, err = m.s.commentSendFrame(ctx, m.s.deps.Store.Pool, m.comment, sending); err != nil {
		return resolvedDelivery{}, nil, err
	}
	return resolvedDelivery{
		target: m.pending.resolved, route: m.intent.Target, post: m.post(),
		body: sending.body, idempotencyKey: m.intent.DedupeID, urgency: m.pending.urgency,
		wanted: commentExpectsReply(m.comment), frame: m.pending.frame, connectedOnly: m.isConnectedOnly,
	}, nil, nil
}

func (m *messageRelay) numbered(ctx context.Context, send resolvedDelivery, outcome sendOutcome) (*resolvedDelivery, error) {
	if !m.marked {
		return nil, nil
	}
	return m.s.numberedSend(ctx, m.intent.ID, m.comment, &m.send, send, outcome)
}

func (m *messageRelay) recordUnknownResult(ctx context.Context) error {
	if !m.paired {
		return nil
	}
	return m.s.recordUnknownSendResult(ctx, m.send)
}

func (m *messageRelay) undoStopped(ctx context.Context) error {
	if err := m.s.undoFirstTry(ctx, m.intent.ID, m.send); err != nil {
		return err
	}
	return m.s.unpinStoppedMessageIntent(ctx, m.intent, m.read.SessionID, m.pending)
}

func (m *messageRelay) createdAt() time.Time { return m.read.CreatedAt }

func (m *messageRelay) answer(ctx context.Context, outcome sendOutcome) (relayAnswer, error) {
	if refused := outcome.refused; refused != nil {
		m.pending.resolved.attemptSessionID, m.pending.resolved.title = refused.attemptSessionID, refused.title
	}
	if outcome.reached != "" {
		m.pending.resolved.attemptSessionID, m.pending.resolved.title = outcome.reached, m.s.storedSessionTitle(ctx, outcome.reached)
	}
	m.title = m.pending.resolved.title
	answer := relayAnswer{handOn: true}
	if m.s.mayQueueForUnknownSession(m.intent.Target, m.pending, m.isConnectedOnly, outcome.failure) {
		renewed, held, err := m.s.renewMessageIntentClaim(ctx, m.message, m.pending, m.intent.ID)
		if err != nil {
			return relayAnswer{}, err
		}
		if held {
			m.pending = renewed
			now, err := m.s.relayNow(ctx)
			if err != nil {
				return relayAnswer{}, err
			}
			if now.Before(m.claimed.deadline(m.intent, m.createdAt(), now)) {
				outcome, answer.cutoff = m.s.queueForUnknownSession(
					ctx, m.message, m.pending, m.intent.DedupeID, contracts.ExpectsReplyOptional, outcome.failure)
			}
		}
		answer.handOn = held
	}
	session := m.pending.resolved.attemptSessionID
	answer.outcome, answer.claim, answer.answered = outcome, m.pending.attemptClaim, listenerAnswered{sessionID: &session}
	return answer, nil
}

func (m *messageRelay) post() listenerwire.DispatchPost {
	kind := listenerwire.DispatchPostMessage
	if m.marked {
		kind = listenerwire.DispatchPostComment
	}
	return listenerwire.DispatchPost{Kind: kind, ID: m.intent.PostID}
}

func (m *messageRelay) ownerEvent() model.Event {
	return messageDeliveryReceipt(m.message, m.actor, model.MessageDelivery{}, m.intent.Target, "")
}

func (m *messageRelay) lockRow(ctx context.Context, tx pgx.Tx) error {
	return lockMessageAttemptTx(ctx, tx, m.intent.PostID, m.intent.Attempt)
}

func (m *messageRelay) settleRow(ctx context.Context, tx pgx.Tx, in relaySettle) (settledAttempt, error) {
	intent := m.intent
	answered := in.answered != nil
	var sessionID *string
	if answered {
		sessionID = in.answered.sessionID
	}
	row, err := scanMessageDelivery(tx.QueryRow(ctx, `
		update message_deliveries d
		set envelope_id = $4, state = $5, error = $6, duplicate = $7,
		    session_id = case when $9::boolean then $10::text else d.session_id end
		from delivery_intents i
		where i.id = $8 and i.state = 'pending'
		  and d.message_id = $1 and d.attempt = $2
		  and d.state = 'pending'
		  and (d.claimed_at = $3 or d.claimed_at = i.claimed_at)
		returning d.message_id::text, d.attempt, d.delivery, d.session_id, d.envelope_id, d.duplicate, d.state, d.error, d.reply_id::text, d.created_at, d.requested_by, d.accepted_at, d.accepted_as, d.withdrawn_at`,
		intent.PostID, in.claim.attempt, in.claim.claimedAt,
		in.envelopeID, in.attemptState, in.failure, in.duplicate, intent.ID,
		answered, sessionID,
	))
	if err != nil || !m.paired {
		return m.settled(row), err
	}
	if _, err := tx.Exec(ctx, `
		update comment_deliveries
		set kept_sequence = nullif($4::bigint, 0), shown_as_comment = shown_as_comment or $5::boolean
		where comment_id = $1 and target = $2 and attempt = $3
		  and (kept_sequence is distinct from nullif($4::bigint, 0) or ($5::boolean and shown_as_comment is not true))
	`, intent.PostID, m.send.facts.Target, m.send.facts.Attempt, int64(in.keptSequence), in.shown); err != nil {
		return settledAttempt{}, fmt.Errorf("store the send of message %s's attempt %d on its comment row: %w", intent.PostID, intent.Attempt, err)
	}
	return m.settled(row), nil
}

func (m *messageRelay) readRow(ctx context.Context, tx pgx.Tx, claim attemptClaim) (settledAttempt, bool, error) {
	var mine bool
	row, err := scanMessageDelivery(tx.QueryRow(ctx, `
		select `+messageDeliveryColumns+`, claimed_at is not distinct from $3
		from message_deliveries
		where message_id = $1 and attempt = $2
	`, m.intent.PostID, claim.attempt, claim.claimedAt), &mine)
	return m.settled(row), mine, err
}

func (m *messageRelay) settled(row model.MessageDelivery) settledAttempt {
	return settledAttempt{
		state: row.State, error: row.Error, replied: row.ReplyID != nil, sessionID: row.SessionID,
		createdAt: row.CreatedAt, receipt: messageDeliveryReceipt(m.message, m.actor, row, m.intent.Target, m.title), reached: true,
	}
}

func (m *messageRelay) endUnreadable(ctx context.Context, tx pgx.Tx, schema sendSchema, failure string) (state string, lastError *string, err error) {
	atTarget := model.MessageAttemptTargetSQL(schema.witness, "d") + ` = $5`
	err = tx.QueryRow(ctx, `
		with ended as (
			update message_deliveries d
			set state = 'failed', error = $2, claimed_at = null
			where d.message_id = $3 and d.attempt = $4 and `+atTarget+` and d.state = 'pending' and `+intentClaimHeldHere("$1")+`
			returning d.state, d.error
		)
		select state, error from ended
		union all
		select d.state, d.error from message_deliveries d
		where d.message_id = $3 and d.attempt = $4 and `+atTarget+` and not exists (select 1 from ended)
	`,
		m.intent.ID, failure, m.intent.PostID, m.intent.Attempt, m.intent.Target).Scan(&state, &lastError)
	return state, lastError, err
}

func (s *server) prepareMessageIntentSend(
	ctx context.Context,
	intent model.DeliveryIntent,
	message model.Message,
	resolved ResolvedMention,
	claim attemptClaim,
	urgency *string,
	connectedOnly bool,
) (pendingMessageDelivery, bool, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return pendingMessageDelivery{}, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := store.EnterPostAttemptWrite(ctx, tx, nil); err != nil {
		return pendingMessageDelivery{}, false, err
	}

	if message.IssueKey != nil {
		var deleted bool
		if err := tx.QueryRow(ctx, `
			select body, edited_at, deleted_at is not null from messages where id = $1
		`, message.ID).Scan(&message.Body, &message.EditedAt, &deleted); err != nil {
			return pendingMessageDelivery{}, false, err
		}
		if deleted {
			return pendingMessageDelivery{}, false, nil
		}
	}

	pending := pendingMessageDelivery{
		attemptClaim:  claim,
		resolved:      resolved,
		urgency:       urgency,
		connectedOnly: connectedOnly,
	}
	held, err := renewMessageIntentClaimTx(ctx, tx, message.ID, intent.ID, &pending)
	if err != nil {
		return pendingMessageDelivery{}, false, err
	}
	if !held {
		return pendingMessageDelivery{}, false, nil
	}
	if err := finishPendingMessageDelivery(ctx, tx, s, message, &pending); err != nil {
		return pendingMessageDelivery{}, false, err
	}
	return pending, true, nil
}

var messageIntentClaimSQL = intentClaimMirrorSQL("message_deliveries",
	`,
			    session_id = coalesce(nullif(session_id, ''), $3)`,
	`message_id = $1 and attempt = $2 and state = 'pending' and `+intentClaimHeldHere("$4"),
	"claimed_at, session_id", "$4")

func renewMessageIntentClaimTx(
	ctx context.Context, tx pgx.Tx, messageID, intentID string, pending *pendingMessageDelivery,
) (held bool, err error) {
	if err := lockMessageAttemptTx(ctx, tx, messageID, pending.attempt); err != nil {
		return false, err
	}
	var claimedAt time.Time
	var sessionID string
	err = tx.QueryRow(ctx, messageIntentClaimSQL,
		messageID, pending.attempt, pending.resolved.attemptSessionID, intentID,
	).Scan(&claimedAt, &sessionID, nil)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	pending.claimedAt, pending.resolved.attemptSessionID = claimedAt, sessionID
	return true, nil
}

func (s *server) renewMessageIntentClaim(
	ctx context.Context, message model.Message, pending pendingMessageDelivery, intentID string,
) (pendingMessageDelivery, bool, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return pending, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := store.EnterPostAttemptWrite(ctx, tx, nil); err != nil {
		return pending, false, err
	}
	next := pending
	held, err := renewMessageIntentClaimTx(ctx, tx, message.ID, intentID, &next)
	if err != nil || !held {
		return pending, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return pending, false, err
	}
	return next, true, nil
}

func lockMessageAttemptTx(ctx context.Context, tx pgx.Tx, messageID string, attempt int) error {
	return store.ExecLockWait(ctx, tx, `select 1 from message_deliveries where message_id = $1 and attempt = $2 for update`, messageID, attempt)
}

func (s *server) unpinStoppedMessageIntent(
	ctx context.Context, intent model.DeliveryIntent, pinnedBefore string, pending pendingMessageDelivery,
) error {
	pinned := pending.resolved.attemptSessionID
	if pinnedBefore != "" || pinned == "" {
		return nil
	}
	err := func() error {
		tx, err := s.begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := store.EnterPostAttemptWrite(ctx, tx, nil); err != nil {
			return err
		}
		if err := lockMessageAttemptTx(ctx, tx, intent.PostID, pending.attempt); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			update message_deliveries set session_id = ''
			where message_id = $1 and attempt = $2 and state = 'pending' and session_id = $3
			  and `+intentClaimHeldHere("$4"),
			intent.PostID, pending.attempt, pinned, intent.ID,
		); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}()
	if err != nil {
		slog.Error("dispatch: take back the session a message's relay pinned before its turn stopped it",
			"intent", intent.ID, "message", intent.PostID, "attempt", pending.attempt, "error", err)
		return fmt.Errorf("take back the session a message's relay pinned before its turn stopped it: %w", err)
	}
	return nil
}

func (s *server) newerMessageAttemptInAnotherModeStands(
	ctx context.Context, schema sendSchema, intent model.DeliveryIntent, mode string,
) (bool, error) {
	var stands bool
	if err := s.deps.Store.Pool.QueryRow(ctx, `
		select exists (
			select 1 from message_deliveries d
			where d.message_id = $1::uuid and d.attempt > $2 and d.state <> 'failed' and d.delivery <> $3
			  and `+model.MessageAttemptTargetSQL(schema.witness, "d")+` = $4
		)
	`, intent.PostID, intent.Attempt, mode, intent.Target).Scan(&stands); err != nil {
		return false, fmt.Errorf("read whether a newer attempt of message %s stands in another mode: %w",
			intent.PostID, err)
	}
	return stands, nil
}
