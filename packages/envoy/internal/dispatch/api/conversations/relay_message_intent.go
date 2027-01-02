package conversations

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
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/listenerwire"
)

type MessageRelay struct {
	S                  *core.Server         `json:"-" dispatch:"private"`
	Intent             model.DeliveryIntent `json:"-" dispatch:"private"`
	Message            model.Message        `json:"-" dispatch:"private"`
	read               model.MessageDelivery
	urgency            *string
	Actor              model.Actor `json:"-" dispatch:"private"`
	title              string
	pending            PendingMessageDelivery
	controllerDelivery string

	target             ResolvedMention
	throughRoleService bool
}

func (m *MessageRelay) load(ctx context.Context) (bool, error) {
	message, err := conversationkit.Of(m.S).LoadMessage(ctx, m.S.Deps.Store.Pool, "", m.Intent.PostID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	m.Message, m.Actor = message, message.Author
	return true, nil
}

var messageAttemptLeftToLaterRelease = `
	select ` + model.LaterReleaseMessageAttemptSQL("d") + `
	from message_deliveries d
	where d.message_id = $1 and d.attempt = $2`

func (m *MessageRelay) inspectAndClaim(ctx context.Context) (relayAttemptState, error) {
	intent := m.Intent
	tx, err := m.S.Begin(ctx)
	if err != nil {
		return relayAttemptState{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var deleted, connectedOnly, anyPrivate, byLimited bool
	var heldUntil *time.Time
	var protected access.ProtectedProjects
	attempt, err := conversationkit.ScanMessageDelivery(tx.QueryRow(ctx, `
		with `+access.HiddenProjectsCTE+`, `+access.LimitedPeopleCTE+`
		select `+conversationkit.MessageDeliveryColumns+`,
		       d.urgency, `+model.ConnectedOnlySQL+`,
		       coalesce((select m.deleted_at is not null from messages m where m.id = d.message_id), true),
		       d.claimed_at + `+model.DeliveryClaimLapseInterval+`,
		       `+access.AnyPrivateProjectSQL+`, protected.keys, protected.undecided, protected.login, protected.own, protected.by_limited
		from message_deliveries d
		cross join lateral (
			select `+access.ProtectedProjectsSQL("m.project_key", "m.owner", "m.target_project_keys", "m.copied_project_keys")+`,
			       `+postLoginsSQL("m.author", "(select i.project_key from issues i where i.key = m.issue_key)")+`
			from messages m
			`+postWriterJoin("m.id", "('message.created', 'message.answered', 'message.edited')")+`
			`+access.ShownJoin(access.AnsweredSQL("m.in_reply_to::text", "null"))+`
			where m.id = d.message_id
		) protected (keys, undecided, login, own, by_limited)
		where d.message_id = $1 and d.attempt = $2
		for update of d
	`, intent.PostID, intent.Attempt), &m.urgency, &connectedOnly, &deleted, &heldUntil, &anyPrivate,
		&protected.Keys, &protected.Undecided, &protected.Login, &protected.Own, &byLimited)
	if errors.Is(err, pgx.ErrNoRows) {
		return relayAttemptState{missing: true}, nil
	}
	if err != nil {
		return relayAttemptState{}, err
	}
	m.read = attempt
	if attempt.RequestedBy != nil {
		m.Actor = *attempt.RequestedBy
	}
	if state, decided, err := laterReleaseThenDone(ctx, tx, messageAttemptLeftToLaterRelease,
		[]any{intent.PostID, intent.Attempt}, attempt.State, attempt.Error); err != nil || decided {
		return state, err
	}

	var renewed time.Time
	var firstTried *time.Time
	var lastError, holderAtSend *string
	var holderEpochAtSend *int64
	if err := tx.QueryRow(ctx, intentClaimMirrorSQL("message_deliveries", "",
		`message_id = $1 and attempt = $2 and state = 'pending'
			  and `+intentClaimHeldHere("$3"), "claimed_at", "$3"),
		intent.PostID, intent.Attempt, intent.ID,
	).Scan(&renewed, &firstTried, &lastError, &holderAtSend, &holderEpochAtSend); err != nil {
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
		claim: AttemptClaim{attempt: attempt.Attempt, claimedAt: renewed}, firstTried: firstTried, lastError: lastError,
		holderAtSend: holderAtSend, holderEpochAtSend: holderEpochAtSend,
		connectedOnly: connectedOnly || isSessionSwitch(m.Message, attempt.Delivery), anyPrivate: anyPrivate,
		protected: protected, byLimited: byLimited,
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

func (m *MessageRelay) resolve(ctx context.Context, protected access.ProtectedProjects) (ResolvedMention, error) {
	target := conversationkit.MessageTarget(m.Message.Target)
	route := target
	if m.read.SessionID != "" {
		route = "session:" + m.read.SessionID
	}
	s := &Server{Server: m.S}
	return s.judgedHolder(ctx, target, s.resolveMentionTarget(ctx, route, m.read.Delivery), protected)
}

func refusedClasslessSend(intent model.DeliveryIntent, pinnedSession string) bool {
	if pinnedSession == "" || intent.FirstTriedAt == nil || intent.AttemptCount != 1 {
		return false
	}
	const refused = listenerUnreachablePrefix + `listener returned 503: controller delivery classification "" refused from source "dispatch" session "" event "`
	reason, ok := strings.CutPrefix(intent.LastRetryFailure(), refused)
	if !ok {
		return false
	}
	event, target, ok := strings.Cut(reason, `" to `)
	return ok && event != "" && target == fmt.Sprintf("%q", contracts.LegacyAgentSubject(pinnedSession))
}

func (m *MessageRelay) prepare(ctx context.Context, state relayAttemptState) (resolvedDelivery, *RelaySettle, error) {
	classification, refusal := classifyIntentDelivery(m.Intent, m.Actor, state.claim)
	if refusal != nil {
		return resolvedDelivery{}, refusal, nil
	}
	m.controllerDelivery = classification
	checked := strings.HasPrefix(m.Intent.DedupeID, legionkit.TaskFixFindingIntentPrefix)
	m.throughRoleService = (&Server{Server: m.S}).throughRoleService(conversationkit.MessageTarget(m.Message.Target), checked)
	if m.throughRoleService && !state.mayHaveArrived(m.Intent) {
		m.read.SessionID = ""
	}
	resolved, err := m.resolve(ctx, state.protected)
	if err != nil {
		return resolvedDelivery{}, nil, err
	}
	m.target = resolved
	kept := m.target
	switch {
	case m.throughRoleService:
		kept = kept.naming(m.read.SessionID)
	case m.target.namesNobody:
		kept = kept.naming("")
	}
	stands, err := (&Server{Server: m.S}).newerMessageAttemptInAnotherModeStands(ctx, m.Intent, m.read.Delivery)
	if err != nil {
		return resolvedDelivery{}, nil, err
	}
	if stands {
		failure := sessionanswers.MessageReplacedError(state.firstTried == nil)
		return resolvedDelivery{}, &RelaySettle{
			claim: state.claim, intentState: model.IntentRefused, attemptState: model.DeliveryStateFailed,
			failure: &failure, updateAttempt: true,
		}, nil
	}
	m.title = kept.title
	pending, held, err := (&Server{Server: m.S}).prepareMessageIntentSend(ctx, m.Intent, m.Message, kept, state.claim, m.urgency)
	if err != nil {
		return resolvedDelivery{}, nil, err
	}
	if !held {
		return resolvedDelivery{}, &RelaySettle{
			claim: state.claim, intentState: model.IntentFailed, attemptState: model.DeliveryStateFailed, updateAttempt: true,
		}, nil
	}
	pending.anyPrivate, pending.protected = state.anyPrivate, state.protected
	m.Message, m.pending = pending.message, pending
	target := pending.resolved
	if m.throughRoleService || m.target.namesNobody {
		target = m.target
	}
	var directSend *listenerwire.DirectSend
	if classification == contracts.ControllerDeliveryDeliberate && !state.connectedOnly && m.Message.IssueKey == nil && m.Message.BroadcastID == nil &&
		m.Message.Author.Kind == "user" && m.Message.Author.Act == nil &&
		strings.HasPrefix(conversationkit.MessageTarget(m.Message.Target), "session:") &&
		(pending.resolved.Delivery == "steer" || pending.resolved.Delivery == "aside") {
		directSend = &listenerwire.DirectSend{MessageID: m.Message.ID, Attempt: pending.attempt}
	}
	return resolvedDelivery{
		project: pending.project, target: target, route: conversationkit.MessageTarget(m.Message.Target),
		post: listenerwire.DispatchPost{Kind: listenerwire.DispatchPostMessage, ID: m.Message.ID},
		body: m.Message.Body, idempotencyKey: m.Intent.DedupeID, urgency: pending.urgency,
		wanted: contracts.ExpectsReplyOptional, frame: pending.frame, connectedOnly: state.connectedOnly,
		directSend: directSend, checked: checked, throughRoleService: m.throughRoleService,
		anyPrivate: state.anyPrivate, controllerDelivery: classification, protected: state.protected, byLimited: state.byLimited,
	}, nil, nil
}

func classifyIntentDelivery(intent model.DeliveryIntent, actor model.Actor, claim AttemptClaim) (string, *RelaySettle) {
	if class := model.ClassifyIntentDelivery(intent, actor); class != "" {
		return class, nil
	}
	failure := fmt.Sprintf("Dispatch %s %s attempt %d cannot classify delivery reason %q from actor kind %q",
		intent.PostKind, intent.PostID, intent.Attempt, intent.Reason, actor.Kind)
	return "", &RelaySettle{
		claim: claim, intentState: model.IntentRefused, attemptState: model.DeliveryStateFailed,
		failure: &failure, updateAttempt: true,
	}
}

func (m *MessageRelay) guardedAutomaticDelivery() bool {
	return m.S.Deps.ControllerDeliveryGate &&
		(m.controllerDelivery == contracts.ControllerDeliverySearch || m.controllerDelivery == contracts.ControllerDeliveryRoutine)
}

var errStaleFixFinding = errors.New("the recorded session no longer holds the active CI fix for this finding")

func (m *MessageRelay) checkFixFinding(ctx context.Context, target ResolvedMention) error {
	key := m.Intent.DedupeID
	finding, isFinding := strings.CutPrefix(key, legionkit.TaskFixFindingIntentPrefix)
	if !isFinding {
		return nil
	}
	fields := strings.Split(finding, ":")
	session := m.Intent.Addressee
	if len(fields) != 4 || m.Message.IssueKey == nil || session == "" || target.redirect != nil ||
		(target.SessionID != nil && *target.SessionID != session) {
		return errStaleFixFinding
	}
	var assigned bool
	err := m.S.Deps.Store.Pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		workflow, err := workflowstore.ReadTaskWorkflow(m.S.Deps.WorkflowContext(ctx), tx, *m.Message.IssueKey)
		if err != nil || !workflow.Open {
			return err
		}
		for _, fix := range workflow.ActiveCIFixTargets(fields[0], fields[1]) {
			if fix.LatestLaunch().Session == session && legionkit.TaskFixFindingIntentKey(fields[0], fields[1], fix) == key {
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

func (m *MessageRelay) undoStopped(ctx context.Context, fence model.Fence) error {
	return (&Server{Server: m.S}).unpinStoppedMessageIntent(ctx, m.Intent, m.read.SessionID, m.pending, fence)
}

func (m *MessageRelay) preparedClaimAt() time.Time { return m.pending.claimedAt }

func (m *MessageRelay) createdAt() time.Time { return m.read.CreatedAt }

func (m *MessageRelay) nameHolder(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `
		update message_deliveries set session_id = $3
		where message_id = $1 and attempt = $2 and state = 'pending' and session_id = ''
		  and `+intentClaimHeldHere("$4"),
		m.Intent.PostID, m.pending.attempt, m.target.holder(), m.Intent.ID)
	return err
}

func (m *MessageRelay) answer(ctx context.Context, outcome SendOutcome, state relayAttemptState) (relayAnswer, error) {
	if m.throughRoleService && !m.target.namesNobody && m.pending.resolved.attemptSessionID == "" && m.target.ResolveError == "" {
		m.pending.resolved.attemptSessionID, m.pending.resolved.title = m.target.attemptSessionID, m.target.title
	}
	if refused := outcome.refused; refused != nil {
		m.pending.resolved.attemptSessionID, m.pending.resolved.title = refused.attemptSessionID, refused.title
	}
	if outcome.takenByRoleService() && outcome.queued {
		m.pending.resolved.attemptSessionID, m.pending.resolved.title = "", ""
	}
	if outcome.reached != "" && outcome.reached != m.pending.resolved.attemptSessionID {
		m.pending.resolved.attemptSessionID, m.pending.resolved.title = outcome.reached, (&Server{Server: m.S}).storedSessionTitle(ctx, outcome.reached)
	}
	m.title = m.pending.resolved.title
	answer := relayAnswer{handOn: true}
	if (&Server{Server: m.S}).mayQueueForUnknownSession(m.Message, m.pending, state.connectedOnly, outcome.failure) {
		renewed, held, err := (&Server{Server: m.S}).renewMessageIntentClaim(ctx, m.Message, m.pending, m.Intent.ID)
		if err != nil {
			return relayAnswer{}, err
		}
		if held {
			m.pending = renewed
			switch err := m.checkFixFinding(ctx, ResolvedMention{SessionID: &renewed.resolved.attemptSessionID}); {
			case errors.Is(err, errStaleFixFinding):
				outcome = SendOutcome{failure: err.Error()}
			case err != nil:
				return relayAnswer{}, err
			default:
				now, err := (&Server{Server: m.S}).relayNow(ctx)
				if err != nil {
					return relayAnswer{}, err
				}
				if now.Before(state.deadline(m.Intent, m.createdAt(), now)) {
					var beforePublish func(context.Context) error
					if m.Intent.Reason == model.IntentReasonSearchIntake {
						beforePublish = func(ctx context.Context) error {
							return (&Server{Server: m.S}).checkSearchIntakeRecipient(ctx, m.Intent.Target, renewed.resolved.attemptSessionID)
						}
					}
					outcome, answer.cutoff = (&Server{Server: m.S}).QueueForUnknownSession(
						ctx, m.Message, m.pending, m.Intent.DedupeID, contracts.ExpectsReplyOptional, outcome.failure,
						state.deadline(m.Intent, m.createdAt(), now), beforePublish, m.controllerDelivery)
					switch err := outcome.beforeSendErr; {
					case errors.Is(err, errSearchIntakeClaimsUnread), errors.Is(err, errAutomaticDeliveryQueueRetry):
						outcome = SendOutcome{failure: err.Error()}
						answer.retry = true
					case errors.Is(err, errSearchIntakeController):
						outcome = SendOutcome{failure: err.Error()}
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
	answer.outcome, answer.claim, answer.answered = outcome, m.pending.AttemptClaim, listenerAnswered{sessionID: &session}
	return answer, nil
}

func (m *MessageRelay) post() listenerwire.DispatchPost {
	return listenerwire.DispatchPost{Kind: listenerwire.DispatchPostMessage, ID: m.Intent.PostID}
}

func (m *MessageRelay) ownerEvent() model.Event {
	return messageDeliveryReceipt(m.Message, m.Actor, model.MessageDelivery{}, "")
}

func (m *MessageRelay) settleRow(ctx context.Context, tx pgx.Tx, in RelaySettle) (settledAttempt, error) {
	intent := m.Intent
	answered := in.answered != nil
	var sessionID *string
	if answered {
		sessionID = in.answered.sessionID
	}
	row, err := conversationkit.ScanMessageDelivery(tx.QueryRow(ctx, `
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

func (m *MessageRelay) readRow(ctx context.Context, tx pgx.Tx) (settledAttempt, bool, error) {
	if err := lockMessageAttemptTx(ctx, tx, m.Intent.PostID, m.Intent.Attempt); err != nil {
		return settledAttempt{}, false, err
	}
	var mine bool
	row, err := conversationkit.ScanMessageDelivery(tx.QueryRow(ctx, `
		select `+conversationkit.MessageDeliveryColumns+`, `+pendingIntentHoldsClaim("message_deliveries", "$3")+`
		from message_deliveries
		where message_id = $1 and attempt = $2
	`, m.Intent.PostID, m.Intent.Attempt, m.Intent.ID), &mine)
	return m.settled(row), mine, err
}

func (m *MessageRelay) settled(row model.MessageDelivery) settledAttempt {
	return settledAttempt{
		state: row.State, error: row.Error, replied: row.ReplyID != nil, sessionID: row.SessionID,
		createdAt: row.CreatedAt, receipt: messageDeliveryReceipt(m.Message, m.Actor, row, m.title), reached: true,
	}
}

func (m *MessageRelay) endUnreadable(ctx context.Context, tx pgx.Tx, failure string) (state string, lastError *string, err error) {
	if err := lockMessageAttemptTx(ctx, tx, m.Intent.PostID, m.Intent.Attempt); err != nil {
		return "", nil, err
	}
	var laterRelease bool
	if err := tx.QueryRow(ctx, messageAttemptLeftToLaterRelease, m.Intent.PostID, m.Intent.Attempt).Scan(&laterRelease); err != nil {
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
		m.Intent.ID, failure, m.Intent.PostID, m.Intent.Attempt).Scan(&state, &lastError)
	return state, lastError, err
}

func (s *Server) prepareMessageIntentSend(
	ctx context.Context,
	intent model.DeliveryIntent,
	message model.Message,
	resolved ResolvedMention,
	claim AttemptClaim,
	urgency *string,
) (PendingMessageDelivery, bool, error) {
	tx, err := s.Begin(ctx)
	if err != nil {
		return PendingMessageDelivery{}, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if message.IssueKey != nil {
		var deleted bool
		if err := tx.QueryRow(ctx, `
			select body, edited_at, deleted_at is not null from messages where id = $1
		`, message.ID).Scan(&message.Body, &message.EditedAt, &deleted); err != nil {
			return PendingMessageDelivery{}, false, err
		}
		if deleted {
			return PendingMessageDelivery{}, false, nil
		}
	}

	pending := PendingMessageDelivery{
		AttemptClaim: claim,
		resolved:     resolved,
		urgency:      urgency,
	}
	held, err := renewMessageIntentClaimTx(ctx, tx, message.ID, intent.ID, &pending)
	if err != nil {
		return PendingMessageDelivery{}, false, err
	}
	if !held {
		return PendingMessageDelivery{}, false, nil
	}
	if err := finishPendingMessageDelivery(ctx, tx, s.Server, message, &pending); err != nil {
		return PendingMessageDelivery{}, false, err
	}
	return pending, true, nil
}

var messageIntentClaimSQL = intentClaimMirrorSQL("message_deliveries",
	`,
			    session_id = case when $5 then $3 else coalesce(nullif(session_id, ''), $3) end`,
	`message_id = $1 and attempt = $2 and state = 'pending' and `+intentClaimHeldHere("$4"),
	"claimed_at, session_id", "$4")

func renewMessageIntentClaimTx(
	ctx context.Context, tx pgx.Tx, messageID, intentID string, pending *PendingMessageDelivery,
) (held bool, err error) {
	if err := lockMessageAttemptTx(ctx, tx, messageID, pending.attempt); err != nil {
		return false, err
	}
	var claimedAt time.Time
	var sessionID string
	err = tx.QueryRow(ctx, messageIntentClaimSQL,
		messageID, pending.attempt, pending.resolved.attemptSessionID, intentID, pending.resolved.namesExactly,
	).Scan(&claimedAt, &sessionID, nil, nil, nil, nil)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if sessionID != pending.resolved.attemptSessionID {
		pending.resolved.holderEpoch = 0
	}
	pending.claimedAt, pending.resolved.attemptSessionID = claimedAt, sessionID
	return true, nil
}

func (s *Server) renewMessageIntentClaim(
	ctx context.Context, message model.Message, pending PendingMessageDelivery, intentID string,
) (PendingMessageDelivery, bool, error) {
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

func (s *Server) unpinStoppedMessageIntent(
	ctx context.Context, intent model.DeliveryIntent, pinnedBefore string, pending PendingMessageDelivery, fence model.Fence,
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
			"intent", intent.ID, "message_id", intent.PostID, "attempt", pending.attempt, "error", err)
		return fmt.Errorf("take back the session a message's relay pinned before its turn stopped it: %w", err)
	}
	return nil
}

func (s *Server) newerMessageAttemptInAnotherModeStands(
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
