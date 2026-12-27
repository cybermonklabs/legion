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

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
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
		settled, err := s.loadReturnedAttempt(ctx, s.deps.Store.Pool, message.ID, attempt.Attempt)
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
		if _, err := tx.Exec(ctx, failNamedIntentsSQL+`message_deliveries d
			where i.state = 'pending' and d.message_id = $2 and d.attempt = $3
			  and `+model.IntentNamesMessageAttemptSQL(pending.schema.witness, "i", "d"),
			superseded.Error, message.ID, superseded.Attempt); err != nil {
			return model.MessageDelivery{}, retriedIntent{}, err
		}
	}
	attempt, err := loadMessageDeliveryAttempt(ctx, tx, message.ID, pending.attempt)
	if err != nil {
		return model.MessageDelivery{}, retriedIntent{}, err
	}
	eventID, eventSeq, err := firstTargetEvent(ctx, tx, pending.schema, message.ID, target)
	if err == nil && eventID == nil {
		eventID, eventSeq, err = loadMessageFirstEvent(ctx, tx, message.ID)
	}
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

const acceptFresh = `created_at >= now() - interval '1 minute'`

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
	Body string `json:"body"`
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

func (s *server) acceptDelivery(w http.ResponseWriter, r *http.Request) {
	if strings.TrimSpace(r.Header.Get("Authorization")) == "" {
		writeError(w, r, apicode.AcceptForbidden, "accept requires an agent bearer token")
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
	s.acceptDeliveryAs(w, r, actor, storedAt, elapsedMs, input.FirstHandling)
}

func messageIntentNamesSession(
	ctx context.Context, tx pgx.Tx, schema sendSchema, messageID string, attempt int, target, session string,
) (bool, error) {
	if target != "session:"+session {
		return false, nil
	}
	var named bool
	err := tx.QueryRow(ctx, `
		select exists (
			select 1 from message_deliveries d join delivery_intents i on `+model.IntentNamesMessageAttemptSQL(schema.witness, "i", "d")+`
			where d.message_id = $1 and d.attempt = $2 and i.addressee = $3
		)
	`, messageID, attempt, session).Scan(&named)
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

func (s *server) acceptDeliveryAs(w http.ResponseWriter, r *http.Request, actor model.Actor, storedAt time.Time, elapsedMs float64, token string) {
	number, err := strconv.Atoi(r.PathValue("attempt"))
	if err != nil || number < 1 || !fitsIntegerColumn(number) {
		writeError(w, r, apicode.MessageNotFound, "message delivery not found")
		return
	}
	ctx := r.Context()
	message, err := s.loadMessage(ctx, s.deps.Store.Pool, "", r.PathValue("id"))
	if err != nil {
		writeError(w, r, apicode.MessageNotFound, "message not found")
		return
	}
	s.acceptDeliveryLocked(w, r, actor, message, number, storedAt, elapsedMs, acceptReceipt{token: token})
}

func (s *server) acceptDeliveryLocked(w http.ResponseWriter, r *http.Request, actor model.Actor, message model.Message, number int, storedAt time.Time, elapsedMs float64, receipt acceptReceipt) {
	ctx := r.Context()
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	_, schema, err := s.enterAttemptWrite(ctx, tx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := lockDeliveredMessage(ctx, tx, message.ID); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := schema.lockAttemptRows(ctx, tx, `d.comment_id = $1 and d.post_attempt = $2`, message.ID, number); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var sessionID, delivery, state, target string
	var direct, byPerson, byAgent, latest, byAuthor, fresh bool
	var connectedOnly bool
	var envelopeID *string
	var taken *int
	var requester *string
	err = tx.QueryRow(ctx, messageThreadCTE+`
		select session_id, delivery, state, coalesce(`+model.MessageAttemptTargetSQL(schema.witness, "message_deliveries")+`, ''),
		       `+acceptDirect+`,
		       (select author ->> 'kind' = 'user' from messages where id = $1),
		       (select author ? 'act' from messages where id = $1),
		       attempt = (select max(attempt) from message_deliveries where message_id = $1),
		       (select attempt from message_deliveries where message_id = $1 and accepted_at is not null),
		       requested_by ->> 'kind',
		       `+acceptByAuthor+`,
		       `+acceptFresh+`, `+model.ConnectedOnlySQL+`, envelope_id
		from message_deliveries
		where message_id = $1 and attempt = $2
		for update
	`, message.ID, number, actor.ID).Scan(
		&sessionID, &delivery, &state, &target, &direct, &byPerson, &byAgent, &latest, &taken, &requester, &byAuthor, &fresh,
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
		ownsAttempt, err = messageIntentNamesSession(ctx, tx, schema, message.ID, number, target, actor.ID)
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
	case taken != nil:
		writeError(w, r, apicode.AcceptAlreadyAccepted,
			fmt.Sprintf("attempt %d of this message was already accepted", *taken))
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
	if !fresh {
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
			s.acceptDeliveryLocked(w, r, actor, message, number, storedAt, elapsedMs, acceptReceipt{receivedAt: at, eventID: eventID})
			return
		}
		if envelopeID != nil && *envelopeID != receipt.eventID {
			stale()
			return
		}
	}
	var receivedAt *time.Time
	if !fresh {
		receivedAt = &receipt.receivedAt
	}
	accepted, err := scanMessageDelivery(tx.QueryRow(ctx, `
		update message_deliveries set accepted_at = now(), accepted_as = $3, session_id = $4
		where message_id = $1 and attempt = $2
		  and ($5::timestamptz is null or $5::timestamptz between clock_timestamp() - interval '1 minute' and clock_timestamp())
		returning `+messageDeliveryColumns,
		message.ID, number, acceptedAsUserTurn, actor.ID, receivedAt,
	))
	if !fresh && errors.Is(err, pgx.ErrNoRows) {
		writeError(w, r, apicode.AcceptStale, fmt.Sprintf("attempt %d was requested more than a minute ago", number))
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := s.addAttemptFacts(ctx, tx, &accepted); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	event := messageEvent(message, "message.accepted", actor, model.MessageAcceptedEventPayload{
		MessageID: message.ID, Attempt: number, SessionID: actor.ID,
		AcceptedAs: acceptedAsUserTurn, Target: target,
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
	WriteJSON(w, http.StatusOK, acceptedDelivery{MessageDelivery: accepted, Body: message.Body})
}

func lockDeliveredMessage(ctx context.Context, tx pgx.Tx, id string) error {
	return store.ExecLockWait(ctx, tx, `select 1 from messages where id = $1 for no key update`, id)
}

func lockWithdrawnMessages(ctx context.Context, tx pgx.Tx, ids []string) error {
	return store.ExecLockWait(ctx, tx, `select id from messages where id = any($1::uuid[]) order by id for no key update`, ids)
}

type pendingMessageDelivery struct {
	attemptClaim
	schema        sendSchema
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
	active, schema, err := s.enterAttemptWrite(ctx, tx, message.ID)
	if err != nil {
		return err
	}
	target := messageTarget(message.Target)
	var deleted bool
	if message.IssueKey != nil {
		if err := tx.QueryRow(ctx, `
			select body, edited_at, deleted_at is not null from messages where id = $1 for no key update
		`, message.ID).Scan(&message.Body, &message.EditedAt, &deleted); err != nil {
			return err
		}
	} else if err := lockDeliveredMessage(ctx, tx, message.ID); err != nil {
		return err
	}
	if deleted {
		return deletedPostError(refs.ItemMessage)
	}
	if active {
		if err := carryUncopiedMessage(ctx, tx, message.ID); err != nil {
			return err
		}
	}
	form, err := schema.form(ctx, tx, message.ID)
	if err != nil {
		return err
	}
	if err := schema.lockAttemptRows(ctx, tx, `d.comment_id = $1 and d.target = $2 and d.state = 'pending'`, message.ID, target); err != nil {
		return err
	}
	resolved := ResolvedMention{Target: target, Delivery: delivery}
	pending := pendingMessageDelivery{schema: schema}
	var stranded model.MessageDelivery
	var strandedUrgency *string
	var lapsed, taken bool
	err = tx.QueryRow(ctx, `
		select attempt, delivery, session_id, urgency, `+model.ConnectedOnlySQL+`, `+model.DeliveryClaimFreeSQL+`
		from message_deliveries d
		where d.message_id = $1 and d.state = 'pending' and `+model.MessageAttemptTargetSQL(schema.witness, "d")+` = $2
		order by d.attempt
		limit 1
		for update of d
	`, message.ID, target).Scan(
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
				update message_deliveries set state = 'failed', error = $3, claimed_at = now()
				where message_id = $1 and attempt = $2 and state = 'pending'
				returning attempt
			`, message.ID, stranded.Attempt, failure).Scan(&stranded.Attempt); err != nil {
				return err
			}
			receipt, err := s.appendEvent(ctx, tx, messageDeliveryReceipt(message, actor, stranded, target, resolved.title))
			if err != nil {
				return err
			}
			superseded = &receipt
			if err := s.insertMessageDeliveryAttempt(ctx, tx, message, target, active, actor, resolved, &pending); err != nil {
				return err
			}
			break
		}
		taken = true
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
		if err := s.insertMessageDeliveryAttempt(ctx, tx, message, target, active, actor, resolved, &pending); err != nil {
			return err
		}
	}
	if err := markMessageRetry(ctx, tx, message.ID, pending, form, taken, taken && stranded.Delivery != resolved.Delivery); err != nil {
		return err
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

func markMessageRetry(
	ctx context.Context, tx pgx.Tx, messageID string, pending pendingMessageDelivery, form string, taken, takenOver bool,
) error {
	address, found, err := messageAttemptComment(ctx, tx, pending.schema, messageID, pending.attempt)
	if err != nil || !found {
		return err
	}
	if err := markPersonRetry(ctx, tx, messageID, address, takenOver, nil); err != nil {
		return err
	}
	if !taken || form == "" {
		return nil
	}
	mode := pending.resolved.Delivery
	return retargetIntents(ctx, tx, pending.schema, messageID, address, mode, model.MessageIdempotencyKey(messageID, mode))
}

func carryUncopiedMessage(ctx context.Context, tx pgx.Tx, messageID string) error {
	var mirroring string
	if err := tx.QueryRow(ctx, `select public.mirror_enter()`).Scan(&mirroring); err != nil {
		return fmt.Errorf("enter the mirror to carry message %s: %w", messageID, err)
	}
	if _, err := tx.Exec(ctx, `select public.mirror_carry_message($1)`, messageID); err != nil {
		return fmt.Errorf("carry message %s to its comment: %w", messageID, err)
	}
	if _, err := tx.Exec(ctx, `select public.mirror_leave($1)`, mirroring); err != nil {
		return fmt.Errorf("leave the mirror after carrying message %s: %w", messageID, err)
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
	ctx context.Context, tx pgx.Tx, message model.Message, target string, active bool, requestedBy model.Actor,
	resolved ResolvedMention, pending *pendingMessageDelivery,
) error {
	requester, err := json.Marshal(requestedBy)
	if err != nil {
		return err
	}
	if active {
		return tx.QueryRow(ctx, `
			insert into message_deliveries (message_id, attempt, comment_target, comment_attempt, delivery, session_id,
			                                state, claimed_at, requested_by, connected_only)
			select $1, p.post_attempt, $2, p.comment_attempt, $3, $4, 'pending', now(), $5,
			       (select connected_only from message_deliveries where message_id = $1 order by attempt limit 1)
			from public.reserve_post_attempt($1, $2) p
			returning attempt, claimed_at, `+model.ConnectedOnlySQL+`
		`, message.ID, target, resolved.Delivery, resolved.attemptSessionID, requester,
		).Scan(&pending.attempt, &pending.claimedAt, &pending.connectedOnly)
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
	message model.Message, actor model.Actor, attempt model.MessageDelivery, target, title string,
) model.Event {
	return messageEvent(message, "message.delivery", actor,
		model.MessageDeliveryEventPayload{
			MessageID: attempt.MessageID, Attempt: attempt.Attempt, Delivery: attempt.Delivery,
			SessionID: attempt.SessionID, Target: target, Title: title,
			State: attempt.State, Duplicate: attempt.Duplicate, Error: receiptError(attempt.Error),
		})
}

func messageAttemptTargets(ctx context.Context, q queryer, schema sendSchema, messageID string) (map[int]string, error) {
	rows, err := q.Query(ctx, `
		select d.attempt, coalesce(`+model.MessageAttemptTargetSQL(schema.witness, "d")+`, '')
		from message_deliveries d where d.message_id = $1
	`, messageID)
	if err != nil {
		return nil, fmt.Errorf("read the targets of message %s's attempts: %w", messageID, err)
	}
	targets := map[int]string{}
	var attempt int
	var target string
	if _, err := pgx.ForEachRow(rows, []any{&attempt, &target}, func() error {
		targets[attempt] = target
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the targets of message %s's attempts: %w", messageID, err)
	}
	return targets, nil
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

	if followUpErr != nil {
		s.writeHandlerError(w, r, followUpErr)
		return
	}
	if s.answerDefinitionFrame(w, r, actor, input) {
		return
	}
	stored, err := s.readSendSchema(r.Context(), s.deps.Store.Pool)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var roleReply roleHolderReply
	if fitsIntegerColumn(input.Attempt) {
		attemptTarget := model.MessageAttemptTargetSQL(stored.witness, "d")
		roleReply, err = s.roleHolderReplyOf(r, actor, r.PathValue("id"), `
		select coalesce(case when d.message_id is null then m.target else `+attemptTarget+` end, ''),
		       `+stored.answeringSession("d.session_id", "d.message_id", attemptTarget)+`
		from messages m left join message_deliveries d on d.message_id = m.id and d.attempt = $2
		where m.id = $1
	`, input.Attempt)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}

	kept, err := s.keptMessageReplier(r.Context(), stored, r.PathValue("id"), input.Attempt)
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
	_, schema, err := s.enterAttemptWrite(r.Context(), tx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var plan messageReplyPlan
	if input.Body != nil {
		if plan, err = s.planMessageReply(r.Context(), tx, actor, message, *input.Body, input.InReplyToBlock, input.Quote, input.Occurrence); err != nil {
			s.writeHandlerError(w, r, err)
			return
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
	if err := schema.lockAttemptRows(r.Context(), tx, `d.comment_id = $1 and d.post_attempt = $2`, message.ID, input.Attempt); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	attempt, err := scanMessageDelivery(tx.QueryRow(r.Context(), `
		select `+messageDeliveryColumns+`
		from message_deliveries where message_id = $1 and attempt = $2 for update
	`, message.ID, input.Attempt))
	if err != nil {
		writeError(w, r, apicode.MessageNotFound, "message delivery not found")
		return
	}
	targets, err := messageAttemptTargets(r.Context(), tx, schema, message.ID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	target := targets[input.Attempt]
	address, paired, err := messageAttemptComment(r.Context(), tx, schema, message.ID, input.Attempt)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	form, err := schema.form(r.Context(), tx, message.ID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if kept.takes(target, attempt.SessionID, attempt.State, actor.ID) {
		pinned, err := scanMessageDelivery(tx.QueryRow(r.Context(), `
			update message_deliveries set session_id = $3
			where message_id = $1 and attempt = $2 and coalesce(session_id, '') = '' and state = 'queued'
			returning `+messageDeliveryColumns,
			message.ID, input.Attempt, actor.ID,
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
		intentNamesActor, err = messageIntentNamesSession(r.Context(), tx, schema, message.ID, input.Attempt, target, actor.ID)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	answering := answeringSessionOf(form, target, attempt.SessionID)
	if !attemptIsFor(answering, actor.ID) && !intentNamesActor && !roleReply.allows(target) {
		writeError(w, r, apicode.ReplyForbidden, replyForbiddenSession)
		return
	}
	if intentNamesActor || (attempt.SessionID == "" && answering != "") {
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
	case input.Error != nil && attempt.State == "failed":
		if paired {
			if err := recordErrorSession(r.Context(), tx, message.ID, address, &actor.ID); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			if err := s.addAttemptFacts(r.Context(), tx, &attempt); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
		}
		response = attempt
	case input.Error != nil:
		updated, err := scanMessageDelivery(tx.QueryRow(r.Context(), `
			update message_deliveries set state = 'failed', error = $3 where message_id = $1 and attempt = $2
			returning `+messageDeliveryColumns,
			message.ID, input.Attempt, *input.Error,
		))
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if paired {
			if err := recordErrorSession(r.Context(), tx, message.ID, address, &actor.ID); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			if err := s.addAttemptFacts(r.Context(), tx, &updated); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
		}
		receipt, err := s.appendEvent(r.Context(), tx, messageDeliveryReceipt(message, actor, updated, target, ""))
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
				update message_deliveries set reply_id = $3, state = 'sent', error = null
				where message_id = $1 and attempt = $2
			`, message.ID, input.Attempt, reply.ID)
			return queueAnsweredDelivery(b, answeredDelivery{
				session: attempt.SessionID, was: attempt.State,
			}, actor, answered.CreatedAt, answered.ID)
		}); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if paired {
			if err := recordErrorSession(r.Context(), tx, message.ID, address, nil); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
		}
		response, events, status = replyRead{shapedMessage: newShapedMessage(reply, wantsDisplayTrees(r))}, append(events, answered), http.StatusCreated
	}
	if input.CommandOutcome != nil && len(events) != 0 {
		if _, err := tx.Exec(r.Context(), `
			update message_deliveries set command_outcome = $3, command_outcome_at = now()
			where message_id = $1 and attempt = $2 and command_outcome is null
		`, message.ID, input.Attempt, *input.CommandOutcome); err != nil {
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

func (s *server) keptMessageReplier(ctx context.Context, schema sendSchema, messageID string, attempt int) (keptRoleReplier, error) {
	if _, err := uuid.Parse(messageID); err != nil || !fitsIntegerColumn(attempt) {
		return keptRoleReplier{}, nil
	}
	var target *string
	var sessionID, state string
	err := s.deps.Store.Pool.QueryRow(ctx, `
		select `+model.MessageAttemptTargetSQL(schema.witness, "d")+`, coalesce(d.session_id, ''), d.state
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

const messageDeliveryColumns = `message_id::text, attempt, delivery, session_id, envelope_id, duplicate, state, error, reply_id::text, created_at, requested_by, accepted_at, accepted_as, withdrawn_at`

func scanMessageDelivery(row pgx.Row, extra ...any) (model.MessageDelivery, error) {
	var delivery model.MessageDelivery
	var requestedBy []byte
	fields := []any{
		&delivery.MessageID, &delivery.Attempt, &delivery.Delivery, &delivery.SessionID, &delivery.EnvelopeID,
		&delivery.Duplicate, &delivery.State, &delivery.Error, &delivery.ReplyID, &delivery.CreatedAt,
		&requestedBy, &delivery.AcceptedAt, &delivery.AcceptedAs, &delivery.WithdrawnAt,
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
	return delivery, nil
}

func loadMessageDeliveryAttempt(ctx context.Context, q queryer, messageID string, attempt int) (model.MessageDelivery, error) {
	return scanMessageDelivery(q.QueryRow(ctx, `
		select `+messageDeliveryColumns+` from message_deliveries where message_id = $1 and attempt = $2
	`, messageID, attempt))
}

func (s *server) loadReturnedAttempt(ctx context.Context, q queryer, messageID string, attempt int) (model.MessageDelivery, error) {
	loaded, err := loadMessageDeliveryAttempt(ctx, q, messageID, attempt)
	if err != nil {
		return model.MessageDelivery{}, err
	}
	err = s.addAttemptFacts(ctx, q, &loaded)
	return loaded, err
}

func (s *server) addAttemptFacts(ctx context.Context, q queryer, attempts ...*model.MessageDelivery) error {
	if _, atCut := asof.CutFrom(ctx); atCut || len(attempts) == 0 {
		return nil
	}
	paired, err := s.deps.Store.HasColumn(ctx, q, "comment_deliveries", "post_attempt")
	if err != nil || !paired {
		return err
	}
	type address struct {
		post    string
		attempt int
	}
	named := make(map[address]*model.MessageDelivery, len(attempts))
	posts := make([]string, len(attempts))
	for index, attempt := range attempts {
		named[address{attempt.MessageID, attempt.Attempt}], posts[index] = attempt, attempt.MessageID
	}
	rows, err := q.Query(ctx, `
		select comment_id::text, post_attempt, error_session_id, coalesce(shown_as_comment, false)
		from comment_deliveries
		where comment_id = any($1::uuid[]) and post_attempt is not null and (error_session_id is not null or shown_as_comment)
	`, posts)
	if err != nil {
		return err
	}
	var at address
	var errorSession *string
	var shown bool
	_, err = pgx.ForEachRow(rows, []any{&at.post, &at.attempt, &errorSession, &shown}, func() error {
		if attempt := named[at]; attempt != nil {
			attempt.ErrorSessionID, attempt.ShownAsComment = errorSession, shown
		}
		return nil
	})
	return err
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
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var loaded []*model.MessageDelivery
	for _, attempts := range deliveries {
		for index := range attempts {
			loaded = append(loaded, &attempts[index])
		}
	}
	return deliveries, s.addAttemptFacts(ctx, q, loaded...)
}

func (s *server) hydrateWrittenMessage(ctx context.Context, q queryer, message *model.Message) error {
	deliveries, err := s.loadMessageDeliveries(ctx, q, []string{message.ID})
	if err != nil {
		return err
	}
	message.Deliveries = deliveries[message.ID]
	return nil
}
