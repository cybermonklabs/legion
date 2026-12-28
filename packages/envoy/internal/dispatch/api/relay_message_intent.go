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
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/listenerwire"
)

type messageRelay struct {
	s               *server
	intent          model.DeliveryIntent
	message         model.Message
	read            model.MessageDelivery
	urgency         *string
	connectedOnly   bool
	actor           model.Actor
	title           string
	pending         pendingMessageDelivery
	isConnectedOnly bool
	// unseen is that the writer may not see what the message is addressed to, as this try read it.
	unseen bool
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

	var deleted, seen bool
	var heldUntil *time.Time
	attempt, err := scanMessageDelivery(tx.QueryRow(ctx, `
		select `+messageDeliveryColumns+`,
		       d.urgency, `+model.ConnectedOnlySQL+`,
		       coalesce((select m.deleted_at is not null from messages m where m.id = d.message_id), true),
		       d.claimed_at + `+model.DeliveryClaimLapseInterval+`,
		       `+access.WriterSeesTargetSQL("messages", "d.message_id", "$3::text")+`
		from message_deliveries d
		where d.message_id = $1 and d.attempt = $2
		for update
	`, intent.PostID, intent.Attempt, messageTarget(m.message.Target)), &m.urgency, &m.connectedOnly, &deleted, &heldUntil, &seen)
	if errors.Is(err, pgx.ErrNoRows) {
		return relayAttemptState{done: true, doneState: model.IntentRefused}, nil
	}
	if err != nil {
		return relayAttemptState{}, err
	}
	m.read, m.unseen = attempt, !seen
	if attempt.RequestedBy != nil {
		m.actor = *attempt.RequestedBy
	}
	if attempt.State != model.DeliveryStatePending {
		return relayAttemptState{
			done: true, doneState: attemptStateToIntentState(attempt.State), doneError: attempt.Error,
		}, nil
	}

	var renewed time.Time
	if err := tx.QueryRow(ctx, intentClaimMirrorSQL("message_deliveries", "",
		`message_id = $1 and attempt = $2 and state = 'pending'
			  and `+intentClaimHeldHere("$3"), "claimed_at", "$3"),
		intent.PostID, intent.Attempt, intent.ID).Scan(&renewed); err != nil {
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

	state := relayAttemptState{claim: attemptClaim{attempt: attempt.Attempt, claimedAt: renewed}}
	if deleted {
		state.refuseReason = deletedPostDeliveryError
	}
	return state, nil
}

func (m *messageRelay) resolve(ctx context.Context) ResolvedMention {
	route := messageTarget(m.message.Target)
	if m.unseen {
		return unseenTarget(route, m.read.Delivery)
	}
	if m.read.SessionID != "" {
		route = "session:" + m.read.SessionID
	}
	return m.s.resolveMentionTarget(ctx, route, m.read.Delivery)
}

func (m *messageRelay) prepare(ctx context.Context, claim attemptClaim) (resolvedDelivery, *relaySettle, error) {
	resolved := m.resolve(ctx)
	stands, err := m.s.newerMessageAttemptInAnotherModeStands(ctx, m.intent, m.read.Delivery)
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
	pending, held, err := m.s.prepareMessageIntentSend(ctx, m.intent, m.message, resolved, claim, m.urgency, m.connectedOnly)
	if err != nil {
		return resolvedDelivery{}, nil, err
	}
	if !held {
		return resolvedDelivery{}, &relaySettle{
			claim: claim, intentState: model.IntentFailed, attemptState: model.DeliveryStateFailed, updateAttempt: true,
		}, nil
	}
	if pending.holderUnseen {
		target := messageTarget(m.message.Target)
		pending.resolved = resolvedMention(target, pending.resolved.Delivery, m.s.vacantRoleTarget(ctx, routeRole(target)))
	}
	pending.unseen = m.unseen
	m.message, m.pending, m.title = pending.message, pending, pending.resolved.title
	m.isConnectedOnly = pending.connectedOnly || isSessionSwitch(m.message, pending.resolved.Delivery)
	var directSend *listenerwire.DirectSend
	if !m.isConnectedOnly && m.message.IssueKey == nil && m.message.BroadcastID == nil &&
		m.message.Author.Kind == "user" && m.message.Author.Act == nil &&
		strings.HasPrefix(messageTarget(m.message.Target), "session:") &&
		(pending.resolved.Delivery == "steer" || pending.resolved.Delivery == "aside") {
		directSend = &listenerwire.DirectSend{MessageID: m.message.ID, Attempt: pending.attempt}
	}
	return resolvedDelivery{
		target: pending.resolved, route: messageTarget(m.message.Target),
		post: listenerwire.DispatchPost{Kind: listenerwire.DispatchPostMessage, ID: m.message.ID},
		body: m.message.Body, idempotencyKey: m.intent.DedupeID, urgency: pending.urgency,
		wanted: contracts.ExpectsReplyOptional, frame: pending.frame, connectedOnly: m.isConnectedOnly,
		directSend: directSend,
	}, nil, nil
}

func (m *messageRelay) undoStopped(ctx context.Context) error {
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
	if m.unseen {
		m.s.logUnseenTarget(m.post(), messageTarget(m.message.Target), m.intent.Attempt)
	}
	answer := relayAnswer{handOn: true}
	if m.s.mayQueueForUnknownSession(m.message, m.pending, m.isConnectedOnly, outcome.failure) {
		renewed, held, err := m.s.renewMessageIntentClaim(ctx, m.message, m.pending, m.intent.ID)
		if err != nil {
			return relayAnswer{}, err
		}
		if held {
			m.pending = renewed
			outcome, answer.cutoff = m.s.queueForUnknownSession(
				ctx, m.message, m.pending, m.intent.DedupeID, contracts.ExpectsReplyOptional, outcome.failure)
		}
		answer.handOn = held
	}
	session := m.pending.resolved.attemptSessionID
	answer.outcome, answer.claim, answer.answered = outcome, m.pending.attemptClaim, listenerAnswered{sessionID: &session}
	return answer, nil
}

func (m *messageRelay) post() listenerwire.DispatchPost {
	return listenerwire.DispatchPost{Kind: listenerwire.DispatchPostMessage, ID: m.intent.PostID}
}

func (m *messageRelay) ownerEvent() model.Event {
	return messageDeliveryReceipt(m.message, m.actor, model.MessageDelivery{}, "")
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
	return m.settled(row), err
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
		createdAt: row.CreatedAt, receipt: messageDeliveryReceipt(m.message, m.actor, row, m.title), reached: true,
	}
}

func (m *messageRelay) endUnreadable(ctx context.Context, tx pgx.Tx, failure string) (state string, lastError *string, err error) {
	err = tx.QueryRow(ctx, `
		with ended as (
			update message_deliveries
			set state = 'failed', error = $2, claimed_at = null
			where message_id = $3 and attempt = $4 and state = 'pending' and `+intentClaimHeldHere("$1")+`
			returning state, error
		)
		select state, error from ended
		union all
		select state, error from message_deliveries
		where message_id = $3 and attempt = $4 and not exists (select 1 from ended)
	`,
		m.intent.ID, failure, m.intent.PostID, m.intent.Attempt).Scan(&state, &lastError)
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
	held, err := renewMessageIntentClaimTx(ctx, tx, message, intent.ID, &pending)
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

// The row names no session that the message's writer may not see, but for the one that its own target names. So the
// row that comes back also tells the relay that the writer does not see the holder of a role.
var messageIntentClaimSQL = intentClaimMirrorSQL("message_deliveries",
	`,
			    session_id = coalesce(nullif(session_id, ''), case when $5::text = 'session:' || $3::text or `+
		access.WriterSeesSQL("messages", "message_deliveries.message_id", "$5::text", "$3::text")+` then $3::text else '' end)`,
	`message_id = $1 and attempt = $2 and state = 'pending' and `+intentClaimHeldHere("$4"),
	"claimed_at, session_id", "$4")

func renewMessageIntentClaimTx(
	ctx context.Context, tx pgx.Tx, message model.Message, intentID string, pending *pendingMessageDelivery,
) (held bool, err error) {
	if err := lockMessageAttemptTx(ctx, tx, message.ID, pending.attempt); err != nil {
		return false, err
	}
	var claimedAt time.Time
	var sessionID string
	err = tx.QueryRow(ctx, messageIntentClaimSQL,
		message.ID, pending.attempt, pending.resolved.attemptSessionID, intentID, messageTarget(message.Target),
	).Scan(&claimedAt, &sessionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	pending.holderUnseen = sessionID == "" && pending.resolved.attemptSessionID != ""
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
	next := pending
	held, err := renewMessageIntentClaimTx(ctx, tx, message, intentID, &next)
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
	ctx context.Context, intent model.DeliveryIntent, mode string,
) (bool, error) {
	var stands bool
	if err := s.deps.Store.Pool.QueryRow(ctx, `
		select exists (
			select 1 from message_deliveries
			where message_id = $1::uuid and attempt > $2 and state <> 'failed' and delivery <> $3
		)
	`, intent.PostID, intent.Attempt, mode).Scan(&stands); err != nil {
		return false, fmt.Errorf("read whether a newer attempt of message %s stands in another mode: %w",
			intent.PostID, err)
	}
	return stands, nil
}
