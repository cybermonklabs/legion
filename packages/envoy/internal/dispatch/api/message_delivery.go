package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/roleholder"
)

type createDeliveryInput struct {
	Delivery string       `json:"delivery" required:"true"`
	Actor    *model.Actor `json:"actor"`
}

func (s *server) createDelivery(w http.ResponseWriter, r *http.Request) {
	actor, human, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	var input createDeliveryInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !human {
		if actor, err = bearerSessionActor(r, actor, input.Actor); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	s.retryMessageDelivery(w, r, actor, input.Delivery)
}

func (s *server) retryMessageDelivery(w http.ResponseWriter, r *http.Request, actor model.Actor, delivery string) {
	if !validDelivery(delivery) {
		writeError(w, r, apicode.MessageInput, "delivery must be one of btw, aside, steer")
		return
	}
	message, err := s.loadMessage(r.Context(), s.deps.Store.Pool, "", r.PathValue("id"))
	if err != nil || message.Target == nil {
		writeError(w, r, apicode.MessageNotFound, "message not found")
		return
	}
	if message.DeletedAt != nil {
		s.writeHandlerError(w, r, deletedPostError(refs.ItemMessage))
		return
	}
	var attempt model.MessageDelivery
	var committed retriedIntent
	if err := s.recordPendingMessageDelivery(r.Context(), message, actor, delivery,
		func(ctx context.Context, tx pgx.Tx, pending pendingMessageDelivery, superseded *model.MessageDelivery) error {
			var err error
			attempt, committed, err = s.commitMessageRetryIntent(ctx, tx, message, pending, superseded)
			return err
		},
	); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.awaitRelayOutcome(r.Context(), committed.write, intentsOfRetry(committed), func(ctx context.Context) (bool, error) {
		settled, err := loadMessageDeliveryAttempt(ctx, s.deps.Store.Pool, message.ID, attempt.Attempt)
		if err != nil {
			return false, err
		}
		attempt = settled
		return settled.State != model.DeliveryStatePending, nil
	})
	WriteJSON(w, http.StatusCreated, attempt)
}

func (s *server) commitMessageRetryIntent(
	ctx context.Context, tx pgx.Tx, message model.Message, pending pendingMessageDelivery, superseded *model.MessageDelivery,
) (model.MessageDelivery, retriedIntent, error) {
	target := messageTarget(message.Target)
	postKind, reason := model.IntentPostMessage, model.IntentReasonDirect
	if message.BroadcastID != nil {
		postKind, reason = model.IntentPostBroadcast, model.IntentReasonBroadcast
	}
	if superseded != nil {
		if _, err := tx.Exec(ctx, `
			update delivery_intents
			set state = $5, last_error = $6, settled_at = now(), next_attempt_at = null
			where post_kind = $1 and post_id = $2 and target = $3 and attempt = $4 and state = 'pending'
		`, postKind, message.ID, target, superseded.Attempt, superseded.State, superseded.Error); err != nil {
			return model.MessageDelivery{}, retriedIntent{}, err
		}
	}
	attempt, err := loadMessageDeliveryAttempt(ctx, tx, message.ID, pending.attempt)
	if err != nil {
		return model.MessageDelivery{}, retriedIntent{}, err
	}
	eventID, eventSeq, err := loadMessageFirstEvent(ctx, tx, message.ID)
	if err != nil {
		return model.MessageDelivery{}, retriedIntent{}, err
	}
	committed, err := s.commitRetryIntent(ctx, tx, deliveryIntentInsert{
		postKind:      postKind,
		postID:        message.ID,
		target:        target,
		attempt:       attempt.Attempt,
		eventOwner:    messageEventOwnerKey(message, target),
		addressee:     intentAddressee(target),
		reason:        reason,
		delivery:      attempt.Delivery,
		connectedOnly: pending.connectedOnly,
		dedupeID:      model.MessageIdempotencyKey(message.ID, attempt.Delivery),
	}, eventID, eventSeq, pending.claimedAt)
	if err != nil {
		return model.MessageDelivery{}, retriedIntent{}, err
	}
	return attempt, committed, nil
}

const acceptedAsUserTurn = "user_turn"

var MessageDeliveryAcceptances = []string{acceptedAsUserTurn}

var acceptFresh = fmt.Sprintf("created_at >= statement_timestamp() - interval '%d milliseconds'", contracts.DeliveryAcceptWindow.Milliseconds())

const acceptUnanswered = `withdrawn_at is null and reply_id is null and reply_reason is null`

const (
	acceptHandledBeforeReceipts = "before_receipts"
	acceptHeldBehindBridge      = "behind_bridge_hold"
)

func acceptLateReason(handled string) bool {
	return handled == acceptHandledBeforeReceipts || handled == acceptHeldBehindBridge
}

const acceptByAuthor = `coalesce(
	lower(requested_by ->> 'id') = (select lower(author ->> 'id') from messages where id = $1),
	false)`

const acceptDirect = `coalesce((
	select m.issue_key is null and m.broadcast_id is null
	       and root.target = 'session:' || $3::text and root.broadcast_id is null
	from messages m, thread t join messages root on root.id = t.id
	where m.id = $1 and t.in_reply_to is null
), false)`

type acceptedDelivery struct {
	model.MessageDelivery
	Body     string `json:"body"`
	Answered bool   `json:"answered,omitempty"`
}

type deliveryAcceptMode uint8

const (
	acceptLegacy deliveryAcceptMode = iota
	acceptWithWriteReceipt
	acceptWithHandoff
	recoverAcceptedDelivery
)

type acceptDeliveryQuery struct {
	WriteReceipt string `query:"write_receipt" enum:"required"`
	Handoff      string `query:"handoff" enum:"required"`
	Handled      string `query:"handled" enum:"before_receipts,behind_bridge_hold"`
}

type acceptDeliveryInput struct {
	Actor                   *model.Actor    `json:"actor"`
	EnvoyStoredAt           json.RawMessage `json:"envoy_stored_at,omitempty"`
	PluginReceiptToAcceptMS json.RawMessage `json:"plugin_receipt_to_accept_ms,omitempty"`
	FirstHandling           string          `json:"first_handling,omitempty"`
}

const maxPluginReceiptToAcceptMS = 60_000

var envoyStoreTimeRFC3339 = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,9})?(Z|[+-]([01][0-9]|2[0-3]):[0-5][0-9])$`)

func (input *acceptDeliveryInput) logTiming() (time.Time, float64) {
	if len(input.EnvoyStoredAt) == 0 || len(input.PluginReceiptToAcceptMS) == 0 {
		return time.Time{}, 0
	}
	var stamp string
	if json.Unmarshal(input.EnvoyStoredAt, &stamp) != nil || !envoyStoreTimeRFC3339.MatchString(stamp) {
		return time.Time{}, 0
	}
	storedAt, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil {
		return time.Time{}, 0
	}
	storedAt = storedAt.UTC()
	if year := storedAt.Year(); year < 0 || year > 9999 {
		return time.Time{}, 0
	}
	elapsedMs, err := strconv.ParseFloat(string(input.PluginReceiptToAcceptMS), 64)
	if err != nil || !(elapsedMs >= 0 && elapsedMs <= maxPluginReceiptToAcceptMS) {
		return time.Time{}, 0
	}
	return storedAt, elapsedMs
}

const deliveryKeyedAuthText = "Without an Authorization header, the handler answers 403 ACCEPT_FORBIDDEN before it decodes the JSON body. " +
	"With a valid Idempotency-Key and no valid sign-in, the keyed layer answers such a request 401 NO_IDENTITY before the handler runs. " +
	"With a valid Idempotency-Key and a sign-in cookie, the keyed layer can fingerprint the body before the handler's 403. " +
	"Dispatch may read and discard a refused request's body."

func (s *server) acceptDelivery(w http.ResponseWriter, r *http.Request) {
	if strings.TrimSpace(r.Header.Get("Authorization")) == "" {
		writeError(w, r, apicode.AcceptForbidden, "accept requires an agent bearer token")
		return
	}
	mode := acceptLegacy
	switch r.URL.Query().Get("write_receipt") {
	case "":
	case "required":
		mode = acceptWithWriteReceipt
	default:
		writeError(w, r, apicode.MessageInput, "write_receipt must be required or absent")
		return
	}
	switch r.URL.Query().Get("handoff") {
	case "":
	case "required":
		if mode != acceptWithWriteReceipt {
			writeError(w, r, apicode.MessageInput, "handoff=required needs write_receipt=required")
			return
		}
		mode = acceptWithHandoff
	default:
		writeError(w, r, apicode.MessageInput, "handoff must be required or absent")
		return
	}
	late := false
	switch handled := r.URL.Query().Get("handled"); {
	case handled == "":
	case acceptLateReason(handled):
		if mode == acceptLegacy {
			writeError(w, r, apicode.MessageInput, "handled="+handled+" needs write_receipt=required")
			return
		}
		late = true
	default:
		writeError(w, r, apicode.MessageInput, "handled must be before_receipts, behind_bridge_hold or absent")
		return
	}
	var input acceptDeliveryInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	actor, ok := s.requireActor(w, r, input.Actor)
	if !ok {
		return
	}
	storedAt, elapsedMs := input.logTiming()
	s.acceptDeliveryAs(w, r, actor, mode, late, storedAt, elapsedMs, input.FirstHandling)
}

func (s *server) recoverDelivery(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) ||
		!requireBearerCaller(w, r, apicode.AcceptForbidden, "recovery requires an agent bearer token") {
		return
	}
	input := v2Body[actorInput](r)
	actor, ok := s.requireActor(w, r, input.Actor)
	if !ok {
		return
	}
	s.acceptDeliveryAs(w, r, actor, recoverAcceptedDelivery, false, time.Time{}, 0, "")
}

func messageIntentNamesSession(ctx context.Context, tx pgx.Tx, message model.Message, attempt int, session string) (bool, error) {
	target := messageTarget(message.Target)
	if named, ok := strings.CutPrefix(target, "session:"); !ok || named != session {
		return false, nil
	}
	kind := model.IntentPostMessage
	if message.BroadcastID != nil {
		kind = model.IntentPostBroadcast
	}
	var named bool
	err := tx.QueryRow(ctx, `
		select exists (
			select 1 from delivery_intents
			where post_kind = $1 and post_id = $2 and target = $3
			  and attempt = $4 and addressee = $5
		)
	`, kind, message.ID, target, attempt, session).Scan(&named)
	return named, err
}

type directSendReceiptReader interface {
	DirectSendReceivedAt(context.Context, string, string, int, string, string) (time.Time, string, error)
}

type acceptReceipt struct {
	token      string
	receivedAt time.Time
	eventID    string
}

func (s *server) acceptDeliveryAs(w http.ResponseWriter, r *http.Request, actor model.Actor, mode deliveryAcceptMode, late bool, storedAt time.Time, elapsedMs float64, token string) {
	number, err := strconv.Atoi(r.PathValue("attempt"))
	if err != nil || number < 1 || !fitsIntegerColumn(number) {
		writeError(w, r, apicode.MessageNotFound, "message delivery not found")
		return
	}
	ctx := r.Context()
	message, err := s.loadMessage(ctx, s.deps.Store.Pool, "", r.PathValue("id"))
	if err != nil {
		if mode == recoverAcceptedDelivery && !errors.Is(err, pgx.ErrNoRows) {
			s.writeHandlerError(w, r, err)
			return
		}
		writeError(w, r, apicode.MessageNotFound, "message not found")
		return
	}
	s.acceptDeliveryLocked(w, r, actor, message, number, mode, late, storedAt, elapsedMs, acceptReceipt{token: token})
}

func (s *server) acceptDeliveryLocked(w http.ResponseWriter, r *http.Request, actor model.Actor, message model.Message, number int, mode deliveryAcceptMode, late bool, storedAt time.Time, elapsedMs float64, receipt acceptReceipt) {
	ctx := r.Context()
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	if err := lockDeliveredMessage(ctx, tx, message.ID); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var sessionID, delivery, state string
	var direct, byPerson, byAgent, latest, byAuthor, fresh, unanswered bool
	var connectedOnly bool
	var envelopeID *string
	var taken *int
	var requester *string
	err = tx.QueryRow(ctx, messageThreadCTE+`
		select session_id, delivery, state,
		       `+acceptDirect+`,
		       (select author ->> 'kind' = 'user' from messages where id = $1),
		       (select author ? 'act' from messages where id = $1),
		       attempt = (select max(attempt) from message_deliveries where message_id = $1),
		       (select attempt from message_deliveries where message_id = $1 and accepted_at is not null),
		       requested_by ->> 'kind',
		       `+acceptByAuthor+`,
		       `+acceptFresh+`,
		       `+acceptUnanswered+`, `+model.ConnectedOnlySQL+`, envelope_id
		from message_deliveries
		where message_id = $1 and attempt = $2
		for update
	`, message.ID, number, actor.ID).Scan(
		&sessionID, &delivery, &state, &direct, &byPerson, &byAgent, &latest, &taken, &requester, &byAuthor, &fresh, &unanswered,
		&connectedOnly, &envelopeID,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, r, apicode.MessageNotFound, "message delivery not found")
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	ownsAttempt := attemptIsFor(sessionID, actor.ID)
	if sessionID == "" && state == model.DeliveryStatePending {
		ownsAttempt, err = messageIntentNamesSession(ctx, tx, message, number, actor.ID)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	switch {
	case !ownsAttempt:
		writeError(w, r, apicode.AcceptForbidden, "session may accept only its own delivery")
		return
	case !direct:
		writeError(w, r, apicode.AcceptNotDirect,
			"only a direct message to this session, on no issue and from no broadcast, is taken as its turn")
		return
	case !byPerson:
		writeError(w, r, apicode.AcceptNotWrittenByPerson,
			"only a message a person wrote is taken as the session's turn")
		return
	case byAgent:
		writeError(w, r, apicode.AcceptWrittenByAgent,
			"this message was written by an agent acting for the person, so it is shown as a card rather than taken as the session's turn")
		return
	case delivery != "aside" && delivery != "steer":
		writeError(w, r, apicode.AcceptNotAsideOrSteer,
			fmt.Sprintf("attempt %d is a %s, and only a Send or an Aside is taken as the session's turn", number, delivery))
		return
	case taken != nil && *taken == number && mode != acceptLegacy:
		accepted, err := scanMessageDelivery(tx.QueryRow(ctx, `
			select `+messageDeliveryColumns+`
			from message_deliveries where message_id = $1 and attempt = $2
		`, message.ID, number))
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, acceptedDelivery{
			MessageDelivery: accepted, Body: message.Body, Answered: acceptAnswered(accepted),
		})
		return
	case taken != nil:
		writeError(w, r, apicode.AcceptAlreadyAccepted,
			fmt.Sprintf("attempt %d of this message was already accepted", *taken))
		return
	case mode == recoverAcceptedDelivery:
		writeError(w, r, apicode.RecoverNoAcceptance, "this session has no acceptance of this attempt to recover")
		return
	case !latest:
		writeError(w, r, apicode.AcceptSuperseded,
			fmt.Sprintf("attempt %d is not this message's latest attempt", number))
		return
	case requester == nil || *requester != "user":
		writeError(w, r, apicode.AcceptNotRequestedByPerson,
			fmt.Sprintf("no person requested attempt %d", number))
		return
	case !byAuthor:
		writeError(w, r, apicode.AcceptNotRequestedByAuthor,
			fmt.Sprintf("attempt %d was requested by someone other than the person who wrote the message", number))
		return
	case state != model.DeliveryStatePending && !model.DeliveryTaken(state):
		writeError(w, r, apicode.AcceptFailed,
			fmt.Sprintf("attempt %d failed, and only a pending, sent or queued attempt is taken as the session's turn", number))
		return
	}
	if !fresh && !(late && unanswered) {
		stale := func() {
			writeError(w, r, apicode.AcceptStale, fmt.Sprintf("attempt %d was requested more than a minute ago", number))
		}
		if connectedOnly || isSessionSwitch(message, delivery) {
			stale()
			return
		}
		if receipt.receivedAt.IsZero() {
			claim, keyed := ctx.Value(requestKeyClaimKey{}).(requestKeyClaim)
			reader, ok := s.deps.AgentPublisher.(directSendReceiptReader)
			if !ok || !keyed || receipt.token == "" {
				stale()
				return
			}
			if err := tx.Rollback(ctx); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			proofCtx, cancel := context.WithTimeout(ctx, 750*time.Millisecond)
			at, eventID, err := reader.DirectSendReceivedAt(proofCtx, actor.ID, message.ID, number, claim.key, receipt.token)
			cancel()
			if err != nil || at.IsZero() || eventID == "" {
				stale()
				return
			}
			s.acceptDeliveryLocked(w, r, actor, message, number, mode, late, storedAt, elapsedMs, acceptReceipt{receivedAt: at, eventID: eventID})
			return
		}
		if envelopeID != nil && *envelopeID != receipt.eventID {
			stale()
			return
		}
	}
	var receivedAt *time.Time
	if !fresh && !(late && unanswered) {
		receivedAt = &receipt.receivedAt
	}
	accepted, err := scanMessageDelivery(tx.QueryRow(ctx, `
		update message_deliveries set accepted_at = now(), accepted_as = $3,
			write_receipt = case when $4 then 'pending' end,
			write_receipt_due_at = case when $4 and not `+messageDeliverySettledSQL+`
				then now() + $5::bigint * interval '1 microsecond' end,
			handoff = case when $6 then 'pending' end, session_id = $7
		where message_id = $1 and attempt = $2
		  and ($8::timestamptz is null or $8::timestamptz between clock_timestamp() - interval '1 minute' and clock_timestamp())
		returning `+messageDeliveryColumns,
		message.ID, number, acceptedAsUserTurn, mode == acceptWithWriteReceipt || mode == acceptWithHandoff,
		s.writeReceiptHorizon().Microseconds(), mode == acceptWithHandoff, actor.ID, receivedAt,
	))
	if receivedAt != nil && errors.Is(err, pgx.ErrNoRows) {
		writeError(w, r, apicode.AcceptStale, fmt.Sprintf("attempt %d was requested more than a minute ago", number))
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	event := messageEvent(message, "message.accepted", actor, model.MessageAcceptedEventPayload{
		MessageID: message.ID, Attempt: number, SessionID: actor.ID,
		AcceptedAs: acceptedAsUserTurn, Target: messageTarget(message.Target),
	})
	appended, err := s.appendEvent(ctx, tx, event)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	accesslog.NoteDeliveryAccept(ctx, message.ID, storedAt, elapsedMs)
	if s.deliveryAcceptLatency != nil && accepted.AcceptedAt != nil {
		if elapsed := accepted.AcceptedAt.Sub(accepted.CreatedAt); elapsed >= 0 {
			s.deliveryAcceptLatency.Observe(elapsed.Seconds())
		}
	}
	s.publish(ctx, appended)
	WriteJSON(w, http.StatusOK, acceptedDelivery{
		MessageDelivery: accepted, Body: message.Body, Answered: acceptAnswered(accepted),
	})
}

func acceptAnswered(attempt model.MessageDelivery) bool {
	return messageDeliverySettled(attempt) || attempt.ReplyReason != nil
}

func lockDeliveredMessage(ctx context.Context, tx pgx.Tx, id string) error {
	return store.ExecLockWait(ctx, tx, `select 1 from messages where id = $1 for no key update`, id)
}

func lockWithdrawnMessages(ctx context.Context, tx pgx.Tx, ids []string) error {
	return store.ExecLockWait(ctx, tx, `select id from messages where id = any($1::uuid[]) order by id for no key update`, ids)
}

type pendingMessageDelivery struct {
	attemptClaim
	resolved      ResolvedMention
	urgency       *string
	connectedOnly bool
	frame         []byte
	message       model.Message
}

func (s *server) recordPendingMessageDelivery(
	ctx context.Context,
	message model.Message,
	actor model.Actor,
	delivery string,
	retry func(ctx context.Context, tx pgx.Tx, pending pendingMessageDelivery, superseded *model.MessageDelivery) error,
) error {
	tx, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if message.IssueKey != nil {
		if _, err := s.lockIssue(ctx, tx, *message.IssueKey); err != nil {
			return err
		}
	}
	var target string
	var deleted bool
	if message.IssueKey != nil {
		if err := tx.QueryRow(ctx, `
			select target, body, edited_at, deleted_at is not null from messages where id = $1 for no key update
		`, message.ID).Scan(&target, &message.Body, &message.EditedAt, &deleted); err != nil {
			return err
		}
	} else if err := tx.QueryRow(ctx, `select target from messages where id = $1 for no key update`, message.ID).Scan(&target); err != nil {
		return err
	}
	if deleted {
		return deletedPostError(refs.ItemMessage)
	}
	resolved := ResolvedMention{Target: target, Delivery: delivery}
	var pending pendingMessageDelivery
	var stranded model.MessageDelivery
	var strandedUrgency *string
	var lapsed bool
	err = tx.QueryRow(ctx, `
		select attempt, delivery, session_id, urgency, `+model.ConnectedOnlySQL+`, `+model.DeliveryClaimFreeSQL+`
		from message_deliveries
		where message_id = $1 and state = 'pending'
		order by attempt
		limit 1
		for update
	`, message.ID).Scan(
		&stranded.Attempt, &stranded.Delivery, &stranded.SessionID, &strandedUrgency, &pending.connectedOnly, &lapsed,
	)
	var superseded *model.Event
	switch {
	case err != nil && !errors.Is(err, pgx.ErrNoRows):
		return err
	case err == nil && lapsed:
		if stranded.SessionID != "" {
			resolved.Target, resolved.attemptSessionID = "session:"+stranded.SessionID, stranded.SessionID
		}
		pending.resolved = resolved
		if stranded.SessionID != "" && stranded.Delivery != resolved.Delivery {
			stranded.MessageID, stranded.State = message.ID, "failed"
			failure := supersededByModeChangeText
			stranded.Error = &failure
			if err := tx.QueryRow(ctx, `
				update message_deliveries set state = 'failed', error = $3, claimed_at = now(),
					held_reason = null, held_at = null
				where message_id = $1 and attempt = $2 and state = 'pending'
				returning attempt
			`, message.ID, stranded.Attempt, failure).Scan(&stranded.Attempt); err != nil {
				return err
			}
			receipt, err := s.appendEvent(ctx, tx, messageDeliveryReceipt(message, actor, stranded, resolved.title))
			if err != nil {
				return err
			}
			superseded = &receipt
			if err := s.insertMessageDeliveryAttempt(ctx, tx, message, actor, resolved, &pending); err != nil {
				return err
			}
			break
		}
		pending.attempt, pending.urgency = stranded.Attempt, strandedUrgency
		if err := tx.QueryRow(ctx, `
			update message_deliveries
			set delivery = $3, session_id = coalesce(nullif(session_id, ''), $4), claimed_at = now()
			where message_id = $1 and attempt = $2
			returning claimed_at, session_id
		`, message.ID, pending.attempt, resolved.Delivery, resolved.attemptSessionID,
		).Scan(&pending.claimedAt, &pending.resolved.attemptSessionID); err != nil {
			return err
		}
	default:
		pending.resolved = resolved
		if err := s.insertMessageDeliveryAttempt(ctx, tx, message, actor, resolved, &pending); err != nil {
			return err
		}
	}
	var failed *model.MessageDelivery
	if superseded != nil {
		failed = &stranded
	}
	if err := retry(ctx, tx, pending, failed); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if superseded != nil {
		s.publish(ctx, *superseded)
	}
	return nil
}

func finishPendingMessageDelivery(
	ctx context.Context,
	tx pgx.Tx,
	s *server,
	message model.Message,
	pending *pendingMessageDelivery,
) error {
	if err := hydrateMessageReplyBlocks(ctx, tx, everyReader, &message); err != nil {
		return err
	}
	thread, err := loadMessageReplyThread(ctx, tx, message)
	if err != nil {
		return err
	}
	frame, err := json.Marshal(struct {
		Event    model.Event `json:"event"`
		Delivery any         `json:"delivery"`
	}{
		Event: messageEvent(
			message, "message.created", message.Author, thread.payload(message, model.ReferenceChanges{}),
		),
		Delivery: map[string]any{"attempt": pending.attempt, "mode": pending.resolved.Delivery},
	})
	if err != nil {
		return fmt.Errorf("encode target delivery frame: %w", err)
	}
	pending.frame, pending.message = frame, message
	return tx.Commit(ctx)
}

const supersededByModeChangeText = "superseded by a retry in another mode; it may already have been delivered"

func (s *server) insertMessageDeliveryAttempt(
	ctx context.Context, tx pgx.Tx, message model.Message, requestedBy model.Actor, resolved ResolvedMention,
	pending *pendingMessageDelivery,
) error {
	requester, err := json.Marshal(requestedBy)
	if err != nil {
		return err
	}
	return tx.QueryRow(ctx, `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at,
		                                requested_by, connected_only)
		values (
			$1,
			(select coalesce(max(attempt), 0) + 1 from message_deliveries where message_id = $1),
			$2, $3, 'pending', now(), $4,
			(select connected_only from message_deliveries where message_id = $1 order by attempt limit 1)
		)
		returning attempt, claimed_at, `+model.ConnectedOnlySQL+`
	`, message.ID, resolved.Delivery, resolved.attemptSessionID, requester,
	).Scan(&pending.attempt, &pending.claimedAt, &pending.connectedOnly)
}

func messageDeliveryReceipt(
	message model.Message, actor model.Actor, attempt model.MessageDelivery, title string,
) model.Event {
	return messageEvent(message, "message.delivery", actor,
		model.MessageDeliveryEventPayload{
			MessageID: attempt.MessageID, Attempt: attempt.Attempt, Delivery: attempt.Delivery,
			SessionID: attempt.SessionID, Target: messageTarget(message.Target), Title: title,
			State: attempt.State, Duplicate: attempt.Duplicate, Error: receiptError(attempt.Error),
			WriteReceipt: attempt.WriteReceipt, WrittenAt: attempt.WrittenAt, WriteReceiptExpiredAt: attempt.WriteReceiptExpiredAt,
			Taken: attempt.Taken, Handoff: attempt.Handoff, HandedOverAt: attempt.HandedOverAt,
			HeldReason: attempt.HeldReason, HeldAt: attempt.HeldAt, ReplyReason: attempt.ReplyReason,
		})
}

func (s *server) storedSessionTitle(ctx context.Context, sessionID string) string {
	titles, err := delivery.ResolveSessionTitles(ctx, s.deps.Store.Pool, []string{sessionID})
	if err != nil {
		slog.Warn("dispatch: read the title of the session a role publish reached; its attempt names none",
			"session", sessionID, "error", err)
		return ""
	}
	return titles[sessionID]
}

const roleHolderWait = roleholder.KeptRoleWindow

type messageReplyInput struct {
	Actor          *model.Actor                       `json:"actor"`
	Attempt        int                                `json:"attempt" required:"true"`
	Body           *string                            `json:"body"`
	Error          *string                            `json:"error"`
	CommandOutcome *model.SessionAnswerCommandOutcome `json:"command_outcome,omitempty" enum:"ran,refused,not_sent" description:"Terminal outcome reported by the original session of an accepted direct command Send or Aside. Omit while the command is still running."`
	InReplyToBlock *string                            `json:"in_reply_to_block"`
	Quote          *string                            `json:"quote"`
	Occurrence     *int                               `json:"occurrence"`
	Reason         *string                            `json:"reason,omitempty" enum:"transcript_unread" description:"Why an error reply says what it does. transcript_unread: whether the session has the message cannot be told, so the attempt keeps its state, its expiry and its held report, and a later receipt, reply or host refusal still decides it. Only with error, and never with command_outcome. The answer carries it as reply_reason."`
}

const replyReasonTranscriptUnread = "transcript_unread"

func validReplyReason(reason *string) bool {
	return reason != nil && *reason == replyReasonTranscriptUnread
}

func replacesMovedReply(attempt model.MessageDelivery, answer model.Message, actor model.Actor, input messageReplyInput) bool {
	return validReplyReason(input.Reason) && input.Error != nil &&
		attempt.SessionID == actor.ID && attempt.AcceptedAt != nil && attempt.WithdrawnAt == nil &&
		answer.Author.Kind == "session" && answer.Author.ID == actor.ID && answer.DeletedAt == nil &&
		answer.Body == contracts.MovedAcceptedSendReply
}

type messageReplyPlan struct {
	replyRowPlan
	block *namedBlock
	body  string
	node  graphstore.Uncaused
}

func (s *server) planMessageReply(
	ctx context.Context, tx pgx.Tx, who model.Actor, message model.Message, body string, inReplyToBlock, quote *string, occurrence *int,
) (messageReplyPlan, error) {
	plan := messageReplyPlan{body: body}
	if inReplyToBlock != nil {
		repair, block, err := s.planReplyBlock(ctx, tx, who, refs.ItemMessage, message.ID, *inReplyToBlock, "in_reply_to_block", apicode.InvalidMessage, quote, occurrence)
		if err != nil {
			plan.refusal, err = deferredRefusal(err)
			return plan, err
		}
		plan.parentIndex, plan.block = repair, block
		plan.replyBlock = block.replyBlock(message.IssueKey, "", "")
	}
	if err := tx.QueryRow(ctx, `select gen_random_uuid()::text, now()`).Scan(&plan.id, &plan.createdAt); err != nil {
		return plan, err
	}
	var err error
	if plan.node, err = planMessageNode(ctx, tx, plan.id, message.IssueKey, &message.ID, who, message.Target, plan.createdAt); err != nil {
		return plan, err
	}
	plan.changes, plan.write, err = s.planPendingItem(
		ctx, tx, who, refs.ItemMessage, plan.id, plan.body, refs.PendingSource{IssueKey: message.IssueKey},
		plan.createdAt, message.IssueKey != nil, nil,
	)
	return plan, err
}

func (s *server) replyMessage(w http.ResponseWriter, r *http.Request) {
	if strings.TrimSpace(r.Header.Get("Authorization")) == "" {
		writeError(w, r, apicode.ReplyForbidden, "reply requires an agent bearer token")
		return
	}
	var input messageReplyInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	followUp, followUpErr := followUpRequested(r)
	s.answerMessageDelivery(w, r, input, followUp, followUpErr)
}

func (s *server) answerMessageDelivery(w http.ResponseWriter, r *http.Request, input messageReplyInput, followUp bool, followUpErr error) {
	actor, ok := s.requireActor(w, r, input.Actor)
	if !ok {
		return
	}
	if actor.Kind != "session" || input.Attempt < 1 || (input.Body == nil) == (input.Error == nil) {
		writeError(w, r, apicode.ReplyForbidden, "reply requires one body or error for a delivery attempt")
		return
	}
	if input.Body != nil {
		body := pmdoc.LineFeeds(*input.Body)
		input.Body = &body
		if strings.TrimSpace(*input.Body) == "" {
			writeError(w, r, apicode.MessageInput, "message body is required")
			return
		}
		if err := blockBoundError(itemblocks.Check("body", *input.Body)); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	input.Error = lineFeedsOf(input.Error)
	if input.InReplyToBlock != nil && input.Body == nil {
		writeError(w, r, apicode.InvalidMessage, "in_reply_to_block names the block a reply's body answers; an error report has none")
		return
	}
	if err := replyQuoteRefusal(apicode.InvalidMessage, "in_reply_to_block", input.InReplyToBlock, input.Quote, input.Occurrence); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if input.CommandOutcome != nil && !input.CommandOutcome.Terminal() {
		writeError(w, r, apicode.InvalidMessage, "command_outcome must be one of ran, refused, not_sent")
		return
	}
	if input.Reason != nil && (!validReplyReason(input.Reason) || input.Error == nil || input.CommandOutcome != nil) {
		writeError(w, r, apicode.InvalidMessage, "reason must be transcript_unread, on an error reply with no command_outcome")
		return
	}

	if followUpErr != nil {
		s.writeHandlerError(w, r, followUpErr)
		return
	}
	if s.answerDefinitionFrame(w, r, actor, input) {
		return
	}
	var roleReply roleHolderReply
	var err error
	if fitsIntegerColumn(input.Attempt) {
		roleReply, err = s.roleHolderReplyOf(r, actor, r.PathValue("id"), `
		select coalesce(m.target, ''), d.session_id
		from messages m left join message_deliveries d on d.message_id = m.id and d.attempt = $2
		where m.id = $1
	`, input.Attempt)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}

	kept, err := s.keptMessageReplier(r.Context(), r.PathValue("id"), input.Attempt)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	message, err := s.loadMessage(r.Context(), tx, "", r.PathValue("id"))
	if err != nil {
		writeError(w, r, apicode.MessageNotFound, "message not found")
		return
	}
	if message.IssueKey != nil {
		if _, err := s.lockIssue(r.Context(), tx, *message.IssueKey); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if message, err = s.loadMessage(r.Context(), tx, "", message.ID); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	if message.DeletedAt != nil {
		s.writeHandlerError(w, r, deletedPostError(refs.ItemMessage))
		return
	}
	var plan messageReplyPlan
	if input.Body != nil {
		if plan, err = s.planMessageReply(r.Context(), tx, actor, message, *input.Body, input.InReplyToBlock, input.Quote, input.Occurrence); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	answering := input.Attempt
	if input.Attempt == 1 && followUp && input.Body != nil && input.CommandOutcome == nil {
		var withdrawn bool
		var named string
		var later *int
		err = tx.QueryRow(r.Context(), `
			select d.withdrawn_at is not null, d.session_id, (
				select l.attempt from message_deliveries l
				where l.message_id = d.message_id and l.session_id = $2 and l.attempt > d.attempt
				order by (l.accepted_at is not null and l.withdrawn_at is null) desc, (l.withdrawn_at is null) desc,
					l.attempt desc
				limit 1
			)
			from message_deliveries d where d.message_id = $1 and d.attempt = 1
		`, message.ID, actor.ID).Scan(&withdrawn, &named, &later)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
		case err != nil:
			s.writeHandlerError(w, r, err)
			return
		case later != nil && (withdrawn || (named != actor.ID && !roleReply.allows(messageTarget(message.Target)))):
			answering = *later
		}
	}
	if input.InReplyToBlock != nil {
		if err := lockReplyParentMessage(r.Context(), tx, message.ID); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	if !fitsIntegerColumn(input.Attempt) {
		writeError(w, r, apicode.MessageNotFound, "message delivery not found")
		return
	}
	attempt, err := scanMessageDelivery(tx.QueryRow(r.Context(), `
		select `+messageDeliveryColumns+`
		from message_deliveries where message_id = $1 and attempt = $2 for update
	`, message.ID, answering))
	if err != nil {
		writeError(w, r, apicode.MessageNotFound, "message delivery not found")
		return
	}
	if kept.takes(messageTarget(message.Target), attempt.SessionID, attempt.State, actor.ID) {
		pinned, err := scanMessageDelivery(tx.QueryRow(r.Context(), `
			update message_deliveries set session_id = $3
			where message_id = $1 and attempt = $2 and coalesce(session_id, '') = '' and state = 'queued'
			returning `+messageDeliveryColumns,
			message.ID, attempt.Attempt, actor.ID,
		))
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			s.writeHandlerError(w, r, err)
			return
		}
		if err == nil {
			attempt = pinned
		}
	}
	intentNamesActor := false
	if attempt.SessionID == "" && attempt.State == model.DeliveryStatePending {
		intentNamesActor, err = messageIntentNamesSession(r.Context(), tx, message, input.Attempt, actor.ID)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	if !attemptIsFor(attempt.SessionID, actor.ID) && !intentNamesActor && !roleReply.allows(messageTarget(message.Target)) {
		writeError(w, r, apicode.ReplyForbidden, replyForbiddenSession)
		return
	}
	if intentNamesActor {
		if _, err := tx.Exec(r.Context(), `
			update message_deliveries set session_id = $3 where message_id = $1 and attempt = $2
		`, message.ID, input.Attempt, actor.ID); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		attempt.SessionID = actor.ID
	}
	if input.CommandOutcome != nil && (!model.IsCommandLine(message.Body) || attempt.AcceptedAt == nil || attempt.SessionID != actor.ID) {
		writeError(w, r, apicode.ReplyForbidden, "command_outcome requires the original session of an accepted direct command Send or Aside")
		return
	}
	var response any
	status := http.StatusOK
	var events []model.Event
	switch {
	case attempt.ReplyID != nil:
		if followUp && input.InReplyToBlock != nil {
			writeError(w, r, apicode.InvalidMessage,
				"a follow-up is filed under the session's first reply, so it names no block of message "+message.ID)
			return
		}
		answer, err := s.loadMessage(r.Context(), tx, messageIssueKey(message), *attempt.ReplyID)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if input.CommandOutcome != nil && followUp && input.Body != nil &&
			(answer.Author.Kind != "session" || answer.Author.ID != actor.ID) {
			writeError(w, r, apicode.ReplyForbidden, "a command outcome follow-up requires a first reply by the original session")
			return
		}
		if replacesMovedReply(attempt, answer, actor, input) {
			updated, err := scanMessageDelivery(tx.QueryRow(r.Context(), `
				update message_deliveries set reply_id = null, reply_reason = $3
				where message_id = $1 and attempt = $2
				returning `+messageDeliveryColumns,
				message.ID, attempt.Attempt, *input.Reason,
			))
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			receipt, err := s.appendEvent(r.Context(), tx, messageDeliveryReceipt(message, actor, updated, ""))
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			response, events = updated, append(events, receipt)
			break
		}
		read, posted, err := s.replyAfterAnswer(r.Context(), tx, answer, actor, input.Body != nil && followUp, plan, wantsDisplayTrees(r))
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if posted == nil {
			if err := hydrateMessageReplyBlocks(r.Context(), tx, actor, &read.Message); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			shapeBuilt(wantsDisplayTrees(r), read.shape)
		}
		response = read
		if posted != nil {
			events = append(events, *posted)
			status = http.StatusCreated
		}
	case attempt.WithdrawnAt != nil, input.Error != nil && messageDeliverySettled(attempt):
		response = attempt
	case input.Reason != nil:
		response = attempt
		if deref(attempt.ReplyReason) == *input.Reason {
			break
		}
		updated, err := scanMessageDelivery(tx.QueryRow(r.Context(), `
			update message_deliveries set reply_reason = $3
			where message_id = $1 and attempt = $2
			returning `+messageDeliveryColumns,
			message.ID, attempt.Attempt, *input.Reason,
		))
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		response = updated
		if updated.State != model.DeliveryStatePending {
			receipt, err := s.appendEvent(r.Context(), tx, messageDeliveryReceipt(message, actor, updated, ""))
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			events = append(events, receipt)
		}
	case input.Error != nil:
		updated, err := scanMessageDelivery(tx.QueryRow(r.Context(), `
			update message_deliveries set state = 'failed', error = $3, write_receipt_due_at = null,
				write_receipt_expired_at = null, held_reason = null, held_at = null, reply_reason = null
			where message_id = $1 and attempt = $2
			returning `+messageDeliveryColumns,
			message.ID, attempt.Attempt, *input.Error,
		))
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		receipt, err := s.appendEvent(r.Context(), tx, messageDeliveryReceipt(message, actor, updated, ""))
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		response, events = updated, append(events, receipt)
	default:
		if plan.refusal != nil {
			s.writeHandlerError(w, r, plan.refusal)
			return
		}
		if err := plan.parentIndex.Write(r.Context(), tx); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		reply, answered, err := s.insertSessionReply(r.Context(), tx, message, actor, plan)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if err := store.RunWrite(r.Context(), tx, func(b *store.WriteBatch) error {
			b.Queue("", `
				update message_deliveries set reply_id = $3, state = 'sent', error = null, write_receipt_due_at = null,
					write_receipt_expired_at = null, held_reason = null, held_at = null, reply_reason = null
				where message_id = $1 and attempt = $2
			`, message.ID, attempt.Attempt, reply.ID)
			return queueAnsweredDelivery(b, answeredDelivery{
				session: attempt.SessionID, was: attempt.State,
			}, actor, answered.CreatedAt, answered.ID)
		}); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		response, events, status = replyRead{shapedMessage: newShapedMessage(reply, wantsDisplayTrees(r))}, append(events, answered), http.StatusCreated
	}
	if input.CommandOutcome != nil && len(events) != 0 {
		if _, err := tx.Exec(r.Context(), `
			update message_deliveries set command_outcome = $3, command_outcome_at = now()
			where message_id = $1 and attempt = $2 and command_outcome is null
		`, message.ID, attempt.Attempt, *input.CommandOutcome); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(r.Context(), events...)
	WriteJSON(w, status, response)
}

func (s *server) keptMessageReplier(ctx context.Context, messageID string, attempt int) (keptRoleReplier, error) {
	if _, err := uuid.Parse(messageID); err != nil || !fitsIntegerColumn(attempt) {
		return keptRoleReplier{}, nil
	}
	var target *string
	var sessionID, state string
	err := s.deps.Store.Pool.QueryRow(ctx, `
		select m.target, coalesce(d.session_id, ''), d.state
		from messages m join message_deliveries d on d.message_id = m.id
		where m.id = $1 and d.attempt = $2
	`, messageID, attempt).Scan(&target, &sessionID, &state)
	if errors.Is(err, pgx.ErrNoRows) {
		return keptRoleReplier{}, nil
	}
	if err != nil {
		return keptRoleReplier{}, err
	}
	if !keptRoleAttempt(messageTarget(target), sessionID, state) {
		return keptRoleReplier{}, nil
	}
	return s.keptRoleHolder(ctx, messageTarget(target))
}

func (s *server) replyAfterAnswer(
	ctx context.Context, tx pgx.Tx, answer model.Message, actor model.Actor, post bool,
	plan messageReplyPlan, trees bool,
) (replyRead, *model.Event, error) {
	if !post {
		return replyRead{shapedMessage: newShapedMessage(answer, trees), Duplicate: true}, nil, nil
	}
	if answer.DeletedAt != nil {
		return replyRead{}, nil, deletedPostError(refs.ItemMessage)
	}
	posted, err := scanMessage(tx.QueryRow(ctx, `
		select `+messageColumns+`
		from messages
		where (id = $1 or in_reply_to = $1) and body = $2
		  and author->>'kind' = 'session' and author->>'id' = $3
		order by created_at desc limit 1
	`, answer.ID, plan.body, actor.ID))
	if err == nil {
		return replyRead{shapedMessage: newShapedMessage(posted, trees), Duplicate: true}, nil, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return replyRead{}, nil, err
	}
	followUpReply, event, err := s.insertSessionReply(ctx, tx, answer, actor, plan)
	if err != nil {
		return replyRead{}, nil, err
	}
	return replyRead{shapedMessage: newShapedMessage(followUpReply, trees)}, &event, nil
}

type replyRead struct {
	shapedMessage
	Duplicate bool `json:"duplicate,omitempty"`
}

func followUpRequested(r *http.Request) (bool, error) {
	values, present := r.URL.Query()["follow_up"]
	if !present {
		return false, nil
	}
	if len(values) == 1 {
		switch values[0] {
		case "true":
			return true, nil
		case "false":
			return false, nil
		}
	}
	return false, errorf(apicode.MessageInput, "follow_up must be true or false")
}

func (s *server) insertSessionReply(
	ctx context.Context, tx pgx.Tx, parent model.Message, actor model.Actor, plan messageReplyPlan,
) (model.Message, model.Event, error) {
	author, err := json.Marshal(actor)
	if err != nil {
		return model.Message{}, model.Event{}, err
	}
	quote, occurrence := replyQuote(plan.replyBlock)
	var reply model.Message
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		graphstore.QueueNodes(b, plan.node)
		b.Queue("", `
			insert into messages (id, issue_key, author, body, target, in_reply_to, replies_to_block, replies_to_quote, replies_to_occurrence, created_at)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
			returning `+messageColumns+`
		`, plan.id, parent.IssueKey, author, plan.body, parent.Target, parent.ID, plan.block.nodeID(), quote, occurrence, plan.createdAt).QueryRow(func(row pgx.Row) error {
			var err error
			reply, err = scanMessage(row)
			return err
		})
		return nil
	}); err != nil {
		return model.Message{}, model.Event{}, err
	}
	reply.ReplyBlock = plan.replyBlock
	replyParent := messageReplyParentOf(parent)
	if plan.block != nil {
		replyParent.ReplyBody = messageReplyPreview(plan.block.excerpt)
	}
	if err := store.RunWrite(ctx, tx, plan.write); err != nil {
		return model.Message{}, model.Event{}, err
	}
	thread, err := replyParent.thread(ctx, tx)
	if err != nil {
		return model.Message{}, model.Event{}, err
	}
	payload := thread.payload(reply, plan.changes)
	payload.ThreadLogins, err = messageThreadLogins(ctx, tx, reply)
	if err != nil {
		return model.Message{}, model.Event{}, err
	}
	event, err := s.appendCausingEvent(ctx, tx, messageEvent(reply, "message.answered", actor, payload), plan.node)
	if err != nil {
		return model.Message{}, model.Event{}, err
	}
	if reply.IssueKey != nil {
		if err := refs.Stamp(ctx, tx, "message", reply.ID, event.ID); err != nil {
			return model.Message{}, model.Event{}, err
		}
	}
	return reply, event, nil
}

const messageDeliveryColumns = `message_id::text, attempt, delivery, session_id, envelope_id, duplicate, state, error, reply_id::text, created_at, requested_by, accepted_at, accepted_as, write_receipt, written_at, write_receipt_expired_at, withdrawn_at, held_reason, held_at, reply_reason, taken, handoff, handed_over_at`

func scanMessageDelivery(row pgx.Row, extra ...any) (model.MessageDelivery, error) {
	var delivery model.MessageDelivery
	var requestedBy, taken []byte
	fields := []any{
		&delivery.MessageID, &delivery.Attempt, &delivery.Delivery, &delivery.SessionID, &delivery.EnvelopeID,
		&delivery.Duplicate, &delivery.State, &delivery.Error, &delivery.ReplyID, &delivery.CreatedAt,
		&requestedBy, &delivery.AcceptedAt, &delivery.AcceptedAs, &delivery.WriteReceipt, &delivery.WrittenAt,
		&delivery.WriteReceiptExpiredAt, &delivery.WithdrawnAt, &delivery.HeldReason, &delivery.HeldAt, &delivery.ReplyReason,
		&taken, &delivery.Handoff, &delivery.HandedOverAt,
	}
	if err := row.Scan(append(fields, extra...)...); err != nil {
		return model.MessageDelivery{}, err
	}
	if requestedBy != nil {
		delivery.RequestedBy = &model.Actor{}
		if err := json.Unmarshal(requestedBy, delivery.RequestedBy); err != nil {
			return model.MessageDelivery{}, fmt.Errorf("decode delivery requester: %w", err)
		}
	}
	if taken != nil {
		delivery.Taken = &model.DeliveryTake{}
		if err := json.Unmarshal(taken, delivery.Taken); err != nil {
			return model.MessageDelivery{}, fmt.Errorf("decode delivery take: %w", err)
		}
	}
	return delivery, nil
}

func loadMessageDeliveryAttempt(ctx context.Context, q queryer, messageID string, attempt int) (model.MessageDelivery, error) {
	return scanMessageDelivery(q.QueryRow(ctx, `
		select `+messageDeliveryColumns+` from message_deliveries where message_id = $1 and attempt = $2
	`, messageID, attempt))
}

func (s *server) loadMessageDeliveries(ctx context.Context, q queryer, messageIDs []string) (map[string][]model.MessageDelivery, error) {
	deliveries := make(map[string][]model.MessageDelivery, len(messageIDs))
	for _, id := range messageIDs {
		deliveries[id] = []model.MessageDelivery{}
	}
	if len(messageIDs) == 0 {
		return deliveries, nil
	}
	rows, err := q.Query(ctx, `
		select `+messageDeliveryColumns+`
		from message_deliveries where message_id = any($1::uuid[]) order by message_id, attempt
	`, messageIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		delivery, err := scanMessageDelivery(rows)
		if err != nil {
			return nil, err
		}
		deliveries[delivery.MessageID] = append(deliveries[delivery.MessageID], delivery)
	}
	return deliveries, rows.Err()
}

func (s *server) hydrateWrittenMessage(ctx context.Context, q queryer, message *model.Message) error {
	deliveries, err := s.loadMessageDeliveries(ctx, q, []string{message.ID})
	if err != nil {
		return err
	}
	message.Deliveries = deliveries[message.ID]
	return nil
}
