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
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/listenerwire"
)

type messageRelay struct {
	s                  *server
	intent             model.DeliveryIntent
	message            model.Message
	read               model.MessageDelivery
	urgency            *string
	actor              model.Actor
	title              string
	pending            pendingMessageDelivery
	controllerDelivery string
}

func (m *messageRelay) load(ctx context.Context) (bool, error) {
	message, err := m.s.LoadMessage(ctx, m.s.Deps.Store.Pool, "", m.intent.PostID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	m.message, m.actor = message, message.Author
	return true, nil
}

var messageAttemptLeftToLaterRelease = `
	select ` + model.LaterReleaseMessageAttemptSQL("d") + `
	from message_deliveries d
	where d.message_id = $1 and d.attempt = $2`

func (m *messageRelay) inspectAndClaim(ctx context.Context) (relayAttemptState, error) {
	intent := m.intent
	tx, err := m.s.Begin(ctx)
	if err != nil {
		return relayAttemptState{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var deleted, connectedOnly bool
	var heldUntil *time.Time
	attempt, err := core.ScanMessageDelivery(tx.QueryRow(ctx, `
		select `+core.MessageDeliveryColumns+`,
		       d.urgency, `+model.ConnectedOnlySQL+`,
		       coalesce((select m.deleted_at is not null from messages m where m.id = d.message_id), true),
		       d.claimed_at + `+model.DeliveryClaimLapseInterval+`
		from message_deliveries d
		where d.message_id = $1 and d.attempt = $2
		for update
	`, intent.PostID, intent.Attempt), &m.urgency, &connectedOnly, &deleted, &heldUntil)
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
	if state, decided, err := laterReleaseThenDone(ctx, tx, messageAttemptLeftToLaterRelease,
		[]any{intent.PostID, intent.Attempt}, attempt.State, attempt.Error); err != nil || decided {
		return state, err
	}

	var renewed time.Time
	var firstTried *time.Time
	if err := tx.QueryRow(ctx, intentClaimMirrorSQL("message_deliveries", "",
		`message_id = $1 and attempt = $2 and state = 'pending'
			  and `+intentClaimHeldHere("$3"), "claimed_at", "$3"),
		intent.PostID, intent.Attempt, intent.ID).Scan(&renewed, &firstTried); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			if heldUntil == nil {
				return relayAttemptState{}, errors.New("held message attempt has no claim time")
			}
			return relayAttemptState{heldByOther: true, heldUntil: *heldUntil}, nil
		}
		return relayAttemptState{}, err
	}
	if !deleted {
		if err := checkDeliberateIntentOrder(ctx, tx, intent); err != nil {
			return relayAttemptState{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return relayAttemptState{}, err
	}

	state := relayAttemptState{
		claim: attemptClaim{attempt: attempt.Attempt, claimedAt: renewed}, firstTried: firstTried,
		connectedOnly: connectedOnly || isSessionSwitch(m.message, attempt.Delivery),
	}
	if deleted {
		state.refuseReason = deletedPostDeliveryError
	}
	return state, nil
}

var unorderedDeliberateIntentSQL = `select exists (
	select 1 from delivery_intents d where d.id = $1 and ` +
	model.EarlierPendingIntentSQL("d", `not (earlier.id::text = any(coalesce($2::text[], '{}')))`) + `
)`

func checkDeliberateIntentOrder(ctx context.Context, tx pgx.Tx, intent model.DeliveryIntent) error {
	if !intent.ControllerDeliveryRead || intent.ControllerDelivery != contracts.ControllerDeliveryDeliberate || intent.GivesUp() {
		return nil
	}
	var pending bool
	if err := tx.QueryRow(ctx, unorderedDeliberateIntentSQL, intent.ID, intent.OrderTurn.EarlierIntentIDs()).Scan(&pending); err != nil {
		return err
	}
	if pending {
		return model.ErrEarlierDeliberateIntent
	}
	return nil
}

func (m *messageRelay) resolve(ctx context.Context) ResolvedMention {
	route := core.MessageTarget(m.message.Target)
	if m.read.SessionID != "" {
		route = "session:" + m.read.SessionID
	}
	return m.s.resolveMentionTarget(ctx, route, m.read.Delivery)
}

func refusedClasslessSend(intent model.DeliveryIntent, pinnedSession string) bool {
	if pinnedSession == "" || intent.FirstTriedAt == nil || intent.AttemptCount != 1 {
		return false
	}
	const refused = listenerUnreachablePrefix + `listener returned 503: controller delivery classification "" refused from source "dispatch" session "" event "`
	reason, ok := strings.CutPrefix(core.Deref(intent.LastError), refused)
	if !ok {
		return false
	}
	event, target, ok := strings.Cut(reason, `" to `)
	return ok && event != "" && target == fmt.Sprintf("%q", contracts.LegacyAgentSubject(pinnedSession))
}

func (m *messageRelay) prepare(ctx context.Context, state relayAttemptState) (resolvedDelivery, *relaySettle, error) {
	classification, refusal := classifyIntentDelivery(m.intent, m.actor, state.claim)
	if refusal != nil {
		return resolvedDelivery{}, refusal, nil
	}
	m.controllerDelivery = classification
	resolved := m.resolve(ctx)
	stands, err := m.s.newerMessageAttemptInAnotherModeStands(ctx, m.intent, m.read.Delivery)
	if err != nil {
		return resolvedDelivery{}, nil, err
	}
	if stands {
		failure := replacedInAnotherModeText(state.firstTried == nil)
		return resolvedDelivery{}, &relaySettle{
			claim: state.claim, intentState: model.IntentRefused, attemptState: model.DeliveryStateFailed,
			failure: &failure, updateAttempt: true,
		}, nil
	}
	m.title = resolved.title
	pending, held, err := m.s.prepareMessageIntentSend(ctx, m.intent, m.message, resolved, state.claim, m.urgency)
	if err != nil {
		return resolvedDelivery{}, nil, err
	}
	if !held {
		return resolvedDelivery{}, &relaySettle{
			claim: state.claim, intentState: model.IntentFailed, attemptState: model.DeliveryStateFailed, updateAttempt: true,
		}, nil
	}
	m.message, m.pending = pending.message, pending
	var directSend *listenerwire.DirectSend
	if classification == contracts.ControllerDeliveryDeliberate && !state.connectedOnly && m.message.IssueKey == nil && m.message.BroadcastID == nil &&
		m.message.Author.Kind == "user" && m.message.Author.Act == nil &&
		strings.HasPrefix(core.MessageTarget(m.message.Target), "session:") &&
		(pending.resolved.Delivery == "steer" || pending.resolved.Delivery == "aside") {
		directSend = &listenerwire.DirectSend{MessageID: m.message.ID, Attempt: pending.attempt}
	}
	project := ""
	if m.message.IssueKey != nil {
		project, _ = contracts.IssueProject(*m.message.IssueKey)
	}
	return resolvedDelivery{
		target: pending.resolved, route: core.MessageTarget(m.message.Target),
		post: listenerwire.DispatchPost{Kind: listenerwire.DispatchPostMessage, ID: m.message.ID},
		body: m.message.Body, idempotencyKey: m.intent.DedupeID, urgency: pending.urgency,
		wanted: contracts.ExpectsReplyOptional, frame: pending.frame, connectedOnly: state.connectedOnly,
		controllerDelivery: classification,
		directSend:         directSend, project: project, checked: strings.HasPrefix(m.intent.DedupeID, core.TaskFixFindingIntentPrefix),
	}, nil, nil
}

func classifyIntentDelivery(intent model.DeliveryIntent, actor model.Actor, claim attemptClaim) (string, *relaySettle) {
	if class := model.ClassifyIntentDelivery(intent, actor); class != "" {
		return class, nil
	}
	failure := fmt.Sprintf("Dispatch %s %s attempt %d cannot classify delivery reason %q from actor kind %q",
		intent.PostKind, intent.PostID, intent.Attempt, intent.Reason, actor.Kind)
	return "", &relaySettle{
		claim: claim, intentState: model.IntentRefused, attemptState: model.DeliveryStateFailed,
		failure: &failure, updateAttempt: true,
	}
}

func (m *messageRelay) guardedAutomaticDelivery() bool {
	return m.s.Deps.ControllerDeliveryGate &&
		(m.controllerDelivery == contracts.ControllerDeliverySearch || m.controllerDelivery == contracts.ControllerDeliveryRoutine)
}

var errStaleFixFinding = errors.New("the recorded session no longer holds the active CI fix for this finding")

func (m *messageRelay) checkFixFinding(ctx context.Context, target ResolvedMention) error {
	key := m.intent.DedupeID
	finding, isFinding := strings.CutPrefix(key, core.TaskFixFindingIntentPrefix)
	if !isFinding {
		return nil
	}
	fields := strings.Split(finding, ":")
	session := m.intent.Addressee
	if len(fields) != 4 || m.message.IssueKey == nil || session == "" || target.redirect != nil ||
		(target.SessionID != nil && *target.SessionID != session) {
		return errStaleFixFinding
	}
	var assigned bool
	err := pgx.BeginTxFunc(ctx, m.s.Deps.Store.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		workflow, err := workflowstore.ReadTaskWorkflow(ctx, tx, *m.message.IssueKey)
		if err != nil || !workflow.Open {
			return err
		}
		for _, fix := range workflow.ActiveCIFixTargets(fields[0], fields[1]) {
			if fix.LatestLaunch().Session == session && taskFixFindingIntentKey(fields[0], fields[1], fix) == key {
				assigned = true
				break
			}
		}
		return nil
	})
	if err == nil && !assigned {
		return errStaleFixFinding
	}
	return err
}

func (m *messageRelay) undoStopped(ctx context.Context, fence model.Fence) error {
	return m.s.unpinStoppedMessageIntent(ctx, m.intent, m.read.SessionID, m.pending, fence)
}

func (m *messageRelay) preparedClaimAt() time.Time { return m.pending.claimedAt }

func (m *messageRelay) createdAt() time.Time { return m.read.CreatedAt }

func (m *messageRelay) answer(ctx context.Context, outcome sendOutcome, state relayAttemptState) (relayAnswer, error) {
	if refused := outcome.refused; refused != nil {
		m.pending.resolved.attemptSessionID, m.pending.resolved.title = refused.attemptSessionID, refused.title
	}
	if outcome.takenByRoleService() && outcome.queued {
		m.pending.resolved.attemptSessionID, m.pending.resolved.title = "", ""
	}
	if outcome.reached != "" && outcome.reached != m.pending.resolved.attemptSessionID {
		m.pending.resolved.attemptSessionID, m.pending.resolved.title = outcome.reached, m.s.storedSessionTitle(ctx, outcome.reached)
	}
	m.title = m.pending.resolved.title
	answer := relayAnswer{handOn: true}
	if m.s.mayQueueForUnknownSession(m.message, m.pending, state.connectedOnly, outcome.failure) {
		renewed, held, err := m.s.renewMessageIntentClaim(ctx, m.message, m.pending, m.intent.ID)
		if err != nil {
			return relayAnswer{}, err
		}
		if held {
			m.pending = renewed
			switch err := m.checkFixFinding(ctx, ResolvedMention{SessionID: &renewed.resolved.attemptSessionID}); {
			case errors.Is(err, errStaleFixFinding):
				outcome = sendOutcome{failure: err.Error()}
			case err != nil:
				return relayAnswer{}, err
			default:
				now, err := m.s.relayNow(ctx)
				if err != nil {
					return relayAnswer{}, err
				}
				if now.Before(state.deadline(m.intent, m.createdAt(), now)) {
					var beforePublish func(context.Context) error
					if m.intent.Reason == model.IntentReasonSearchIntake {
						beforePublish = func(ctx context.Context) error {
							return m.s.checkSearchIntakeRecipient(ctx, m.intent.Target, renewed.resolved.attemptSessionID)
						}
					}
					outcome, answer.cutoff = m.s.queueForUnknownSession(
						ctx, m.message, m.pending, m.intent.DedupeID, contracts.ExpectsReplyOptional, outcome.failure, beforePublish, m.controllerDelivery)
					switch err := outcome.beforeSendErr; {
					case errors.Is(err, errSearchIntakeClaimsUnread), errors.Is(err, errAutomaticDeliveryQueueRetry):
						outcome = sendOutcome{failure: err.Error()}
						answer.retry = true
					case errors.Is(err, errSearchIntakeController):
						outcome = sendOutcome{failure: err.Error()}
					case err != nil:
						return relayAnswer{}, err
					case m.guardedAutomaticDelivery() && outcome.failure == storeUnconfirmedText:
						answer.retry = true
					default:
						answer.secondarySend = true
					}
				}
			}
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
	row, err := core.ScanMessageDelivery(tx.QueryRow(ctx, `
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
	row, err := core.ScanMessageDelivery(tx.QueryRow(ctx, `
		select `+core.MessageDeliveryColumns+`, claimed_at is not distinct from $3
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
	if err := lockMessageAttemptTx(ctx, tx, m.intent.PostID, m.intent.Attempt); err != nil {
		return "", nil, err
	}
	var laterRelease bool
	if err := tx.QueryRow(ctx, messageAttemptLeftToLaterRelease, m.intent.PostID, m.intent.Attempt).Scan(&laterRelease); err != nil {
		return "", nil, err
	}
	if laterRelease {
		return "", nil, errLeftToLaterRelease
	}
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
) (pendingMessageDelivery, bool, error) {
	tx, err := s.Begin(ctx)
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
		attemptClaim: claim,
		resolved:     resolved,
		urgency:      urgency,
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
	tx, err := s.Begin(ctx)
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

func lockMessageAttemptTx(ctx context.Context, tx pgx.Tx, messageID string, attempt int) error {
	return store.ExecLockWait(ctx, tx, `select 1 from message_deliveries where message_id = $1 and attempt = $2 for update`, messageID, attempt)
}

func (s *server) unpinStoppedMessageIntent(
	ctx context.Context, intent model.DeliveryIntent, pinnedBefore string, pending pendingMessageDelivery, fence model.Fence,
) error {
	pinned := pending.resolved.attemptSessionID
	if pinnedBefore != "" || pinned == "" {
		return nil
	}
	err := func() error {
		tx, err := s.Begin(ctx)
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
		if err := fence.Lock(ctx, tx); err != nil {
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
	if err := s.Deps.Store.Pool.QueryRow(ctx, `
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
