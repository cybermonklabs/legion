package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/listenerwire"
)

// messageRelay is a direct message's or a broadcast copy's attempt (message_deliveries) as
// relayIntent drives it (relayedAttempt). Each step records here what the steps after it read.
type messageRelay struct {
	s      *server
	intent model.DeliveryIntent
	// message is the attempt's message, as its prepare read it under its lock once it has run.
	message model.Message
	// read is the attempt as the claim read it, with its urgency and its own connected_only ask;
	// actor is whom its receipt and graph write name: the sender the row records as having asked
	// for it (message_deliveries.requested_by), else the message's author.
	read          model.MessageDelivery
	urgency       *string
	connectedOnly bool
	actor         model.Actor
	// title is what the receipt names the attempt's session: the resolution's, once the relay
	// has resolved the route, and the listener's own answer's in its place once it answered.
	title string
	// pending is the attempt as prepare left it, and isConnectedOnly whether its send asks for a
	// session that is running now.
	pending         pendingMessageDelivery
	isConnectedOnly bool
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

// inspectAndClaim checks the attempt row and re-takes the relay's claim in one short
// transaction, as commentRelay.inspectAndClaim does for a mention (Decision 1): a settled attempt
// is done, a claim another sender holds live leaves the attempt to that sender
// (intentClaimHeldHere), a deleted message is refused, and otherwise both rows carry the claim
// this try renewed.
func (m *messageRelay) inspectAndClaim(ctx context.Context) (relayAttemptState, error) {
	intent := m.intent
	tx, err := m.s.begin(ctx)
	if err != nil {
		return relayAttemptState{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var deleted bool
	var heldUntil *time.Time
	attempt, err := scanMessageDelivery(tx.QueryRow(ctx, `
		select `+messageDeliveryColumns+`,
		       d.urgency, `+model.ConnectedOnlySQL+`,
		       coalesce((select m.deleted_at is not null from messages m where m.id = d.message_id), true),
		       d.claimed_at + `+model.DeliveryClaimLapseInterval+`
		from message_deliveries d
		where d.message_id = $1 and d.attempt = $2
		for update
	`, intent.PostID, intent.Attempt), &m.urgency, &m.connectedOnly, &deleted, &heldUntil)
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
	if attempt.State != model.DeliveryStatePending {
		return relayAttemptState{
			done: true, doneState: attemptStateToIntentState(attempt.State), doneError: attempt.Error,
		}, nil
	}

	// The attempt row is locked by the read above, so the claim this statement reads on the
	// intent and the one it writes on both rows are one act.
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

// resolve reads the same route for a send and for a receipt of a recorded failure.
func (m *messageRelay) resolve(ctx context.Context) ResolvedMention {
	route := messageTarget(m.message.Target)
	if m.read.SessionID != "" {
		route = "session:" + m.read.SessionID
	}
	return m.s.resolveMentionTarget(ctx, route, m.read.Delivery)
}

// prepare resolves the route with no transaction held - the session the attempt pins, else the
// message's target - and then pins the session it found on an attempt that pins none, renews the
// claim and builds the frame, in one short transaction (prepareMessageIntentSend).
//
// A newer attempt of this message in another mode stands in this one's place: a human's mode
// change from the agent card opened it while this attempt waited. The supersede that change makes
// takes a claim-free attempt alone (recordPendingMessageDelivery, model.DeliveryClaimFreeSQL), so
// an attempt this relay holds is left to it, and this attempt's frame would go under its own
// mode's key and hand the recipient a second copy of the message. It is settled instead: failed
// with supersededByModeChangeText, carrying the receipt its row owes, and nothing sent
// (dispatch://INFRA-7343). A newer attempt of this very mode is no such case: it carries this
// attempt's key, so this send follows it and is answered as the duplicate it is. A mention's
// attempt is held to the same rule by its own claim (commentRelay.inspectAndClaim).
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
	if m.message.IssueKey == nil {
		if m.pending.frame, err = m.s.carriedPostFrame(ctx, m.message, m.pending); err != nil {
			return resolvedDelivery{}, nil, err
		}
	}
	m.isConnectedOnly = pending.connectedOnly || isSessionSwitch(m.message, pending.resolved.Delivery)
	return resolvedDelivery{
		target: pending.resolved, route: messageTarget(m.message.Target),
		post: listenerwire.DispatchPost{Kind: listenerwire.DispatchPostMessage, ID: m.message.ID},
		body: m.message.Body, idempotencyKey: m.intent.DedupeID, urgency: pending.urgency,
		wanted: contracts.ExpectsReplyOptional, frame: m.pending.frame, connectedOnly: m.isConnectedOnly,
	}, nil, nil
}

// carriedPostFrame is the frame of pending, an attempt of message, a carried post that no issue
// owns - a direct message, a reply in one, a broadcast's copy, or a message to a role - as every
// frame of a post of no issue and no document is sent: a comment.created built from the post's
// comment row and its attempts (carriedCreatedEvent), with the delivery line of a comment's attempt
// whose target is the attempt's own, session:<id> or role:<name>. The send keeps the message's key.
func (s *server) carriedPostFrame(ctx context.Context, message model.Message, pending pendingMessageDelivery) (json.RawMessage, error) {
	comment, err := s.loadComment(ctx, s.deps.Store.Pool, message.ID)
	if err != nil {
		return nil, fmt.Errorf("read the comment of carried post %s: %w", message.ID, err)
	}
	created, err := s.carriedCreatedEvent(ctx, s.deps.Store.Pool, comment)
	if err != nil {
		return nil, err
	}
	frame, err := json.Marshal(struct {
		Event    model.Event `json:"event"`
		Delivery any         `json:"delivery"`
	}{
		Event: created,
		Delivery: map[string]any{
			"attempt": pending.attempt, "mode": pending.resolved.Delivery, "comment_id": comment.ID, "target": messageTarget(message.Target),
		},
	})
	if err != nil {
		return nil, fmt.Errorf("encode the carried post's frame: %w", err)
	}
	return frame, nil
}

func (m *messageRelay) undoStopped(ctx context.Context) error {
	return m.s.unpinStoppedMessageIntent(ctx, m.intent, m.read.SessionID, m.pending)
}

func (m *messageRelay) createdAt() time.Time { return m.read.CreatedAt }

// answer records the session and title the listener's own answer names where it names one: a
// send to a redirected session the listener refused, or only stored with no daemon taking it,
// records the session that answer gave - none for a role, the requested id for a session - and a
// role publish records the session it reached, the role's stopped agent or a live holder, whose
// reply answers it, under the title Dispatch's own read gives it.
//
// A message to a session the listener has no record of, past the listener's take-over window, is
// queued by Dispatch itself through Deps.AgentPublisher, after re-checking the claim (Decision 1,
// queueForUnknownSession), and the attempt settles on that queue's outcome. A claim lost before
// that queue leaves the turn to the outbox (relayAnswer.handOn), and an exit that cut the queue
// short writes no outcome (relayAnswer.cutoff).
func (m *messageRelay) answer(ctx context.Context, outcome sendOutcome) (relayAnswer, error) {
	if refused := outcome.refused; refused != nil {
		m.pending.resolved.attemptSessionID, m.pending.resolved.title = refused.attemptSessionID, refused.title
	}
	if outcome.reached != "" {
		m.pending.resolved.attemptSessionID, m.pending.resolved.title = outcome.reached, m.s.storedSessionTitle(ctx, outcome.reached)
	}
	m.title = m.pending.resolved.title
	answer := relayAnswer{handOn: true}
	if m.s.mayQueueForUnknownSession(m.message, m.pending, m.isConnectedOnly, outcome.failure) {
		renewed, held, err := m.s.renewMessageIntentClaim(ctx, m.message, m.pending, m.intent.ID)
		if err != nil {
			return relayAnswer{}, err
		}
		if held {
			m.pending = renewed
			outcome, answer.cutoff = m.s.queueForUnknownSession(ctx, queuedSend{
				sessionID: m.pending.resolved.attemptSessionID, delivery: m.pending.resolved.Delivery, body: m.message.Body,
				urgency: m.pending.urgency, frame: m.pending.frame,
			}, m.intent.DedupeID, contracts.ExpectsReplyOptional, outcome.failure)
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

func (m *messageRelay) ownerEvents() []model.Event {
	return []model.Event{messageDeliveryReceipt(m.message, m.actor, model.MessageDelivery{}, "")}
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

// settled is row as a settle reads it, with the receipt read off it.
func (m *messageRelay) settled(row model.MessageDelivery) settledAttempt {
	return settledAttempt{
		state: row.State, error: row.Error, replied: row.ReplyID != nil, sessionID: row.SessionID,
		createdAt: row.CreatedAt, receipt: messageDeliveryReceipt(m.message, m.actor, row, m.title), reached: true,
	}
}

// prepareMessageIntentSend pins session_id on message_deliveries (if unpinned), renews claimed_at
// on both message_deliveries and delivery_intents, reloads the message body for an issue message,
// and builds the delivery frame with finishPendingMessageDelivery.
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

// messageIntentClaimSQL is the statement each of the relay's two later writes of a message
// attempt's claim runs - the prepare's, and the re-check before a queue for a session the listener
// has no record of (intentClaimMirrorSQL, Decision 1): it renews claimed_at on message_deliveries,
// pins a row still unpinned to $3, mirrors that same claim onto the delivery intent $4 names and
// stamps its first try, and answers the row's claim and session. $1 is the message and $2 the
// attempt. The re-check comes after the relay's wait for its turn (model.SendTurn) and its send,
// which together can last longer than the age at which the outbox renews a pending intent's claim
// (renewPendingIntentClaims in internal/dispatch/outbox), so it takes the attempt while it carries
// the intent's own claim, renewed or not, or a claim no sender holds (intentClaimHeldHere), as the
// relay's first claim does. Another sender's live claim, or a settled attempt, matches no row.
var messageIntentClaimSQL = intentClaimMirrorSQL("message_deliveries",
	`,
			    session_id = coalesce(nullif(session_id, ''), $3)`,
	`message_id = $1 and attempt = $2 and state = 'pending' and `+intentClaimHeldHere("$4"),
	"claimed_at, session_id", "$4")

// renewMessageIntentClaimTx runs messageIntentClaimSQL on tx for pending's attempt of messageID,
// under the attempt row's lock (lockMessageAttemptTx), writing the renewed claim and the session
// the row names onto pending. held is true while the attempt carries the intent's own claim,
// renewed by the outbox or not, or a claim no sender holds; it is false, with pending untouched,
// when another sender holds the attempt's claim live or the attempt was answered or settled by its
// post's delete meanwhile, and the settle that follows reads which.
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
	).Scan(&claimedAt, &sessionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	pending.claimedAt, pending.resolved.attemptSessionID = claimedAt, sessionID
	return true, nil
}

// renewMessageIntentClaim is renewMessageIntentClaimTx in a transaction of its own, for the
// relay's re-check of its claim before it queues a message for a session the listener has no
// record of (queueForUnknownSession). It answers pending unchanged, and held = false, where the
// claim is no longer this relay's.
func (s *server) renewMessageIntentClaim(
	ctx context.Context, message model.Message, pending pendingMessageDelivery, intentID string,
) (pendingMessageDelivery, bool, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return pending, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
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

// lockMessageAttemptTx locks the message attempt's row for the rest of tx, as
// messageRelay.inspectAndClaim's read does, before a write that compares the attempt's claim with
// the intent's (intentClaimHeldHere): lockCommentAttemptTx says why.
func lockMessageAttemptTx(ctx context.Context, tx pgx.Tx, messageID string, attempt int) error {
	_, err := tx.Exec(ctx, `
		select 1 from message_deliveries where message_id = $1 and attempt = $2 for update
	`, messageID, attempt)
	return err
}

// unpinStoppedMessageIntent takes back the session the relay's prepare pinned on a message's
// attempt (pending.resolved.attemptSessionID) once the relay's turn stopped it
// (model.ErrSendTurnStopped), where the attempt named no session when the relay's claim read it
// (pinnedBefore is ""). The relay sends nothing, and its next try, behind the intent before it on
// its chain, routes the message as if this one had never started: to a role's holder at that try,
// not the holder this one found (messageRelay.prepare). An attempt pinned before this relay keeps
// its pin. The claim and the intent's first-try stamp stay: the relay held the attempt, and the
// listener take-over window counts from that first try.
//
// It writes only while the attempt is pending, still names the session the prepare pinned and
// carries the intent's own claim - the one the prepare left, or the outbox's renewal of it while
// the relay waited for its turn (intentClaimHeldHere) - read under the row's lock
// (lockMessageAttemptTx); an attempt another sender took or settled meanwhile is left as it is. A
// failure is logged and returned as the relay's error, the turn having stopped the intents behind
// it already.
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

// newerMessageAttemptInAnotherModeStands reports whether an attempt of the message later than
// the intent's, in a mode other than this attempt's, stands in its place: the one a human's mode
// change from the agent card opens. A failed later attempt leaves this one standing, as a
// mention's later failed attempt leaves its own standing (model.MentionAttemptStandsSQL), and a
// later attempt of this very mode leaves it standing too: that one carries this attempt's own
// key, so the older send goes after it and is answered as the duplicate it is (the outcome
// table's row for an older message intent beside a newer one of the same key). It is one read of
// message_deliveries on the pool, taking no lock and opening no transaction, made with no
// listener call in flight.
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
