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
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/roleholder"
)

type createDeliveryInput struct {
	Delivery string       `json:"delivery" required:"true"`
	Actor    *model.Actor `json:"actor"`
}

func (s *server) createDelivery(w http.ResponseWriter, r *http.Request) {
	actor, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	var input createDeliveryInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !human {
		var err error
		if actor, err = s.BearerSessionActor(r, actor, input.Actor); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	s.retryMessageDelivery(w, r, actor, input.Delivery)
}

func (s *server) retryMessageDelivery(w http.ResponseWriter, r *http.Request, actor model.Actor, delivery string) {
	if !core.ValidDelivery(delivery) {
		core.WriteError(w, r, apicode.MessageInput, "delivery must be one of btw, aside, steer")
		return
	}
	message, err := s.LoadMessage(r.Context(), s.Deps.Store.Pool, "", r.PathValue("id"))
	if err != nil && !core.Unaddressed(err) {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err != nil || message.Target == nil {
		core.WriteError(w, r, apicode.MessageNotFound, "message not found")
		return
	}
	if message.DeletedAt != nil {
		s.WriteHandlerError(w, r, core.DeletedPostError(refs.ItemMessage))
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
		s.WriteHandlerError(w, r, err)
		return
	}
	s.AwaitRelayOutcome(r.Context(), committed.write, intentsOfRetry(committed), func(ctx context.Context) (bool, error) {
		settled, err := core.LoadMessageDeliveryAttempt(ctx, s.Deps.Store.Pool, message.ID, attempt.Attempt)
		if err != nil {
			return false, err
		}
		attempt = settled
		return settled.State != model.DeliveryStatePending, nil
	})
	core.WriteJSON(w, http.StatusCreated, attempt)
}

func (s *server) commitMessageRetryIntent(
	ctx context.Context, tx pgx.Tx, message model.Message, pending pendingMessageDelivery, superseded *model.MessageDelivery,
) (model.MessageDelivery, retriedIntent, error) {
	target := core.MessageTarget(message.Target)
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
	attempt, err := core.LoadMessageDeliveryAttempt(ctx, tx, message.ID, pending.attempt)
	if err != nil {
		return model.MessageDelivery{}, retriedIntent{}, err
	}
	dedupeID, eventID, eventSeq, err := messageRetryProvenance(ctx, tx, message, attempt.Delivery)
	if err != nil {
		return model.MessageDelivery{}, retriedIntent{}, err
	}
	committed, err := s.commitRetryIntent(ctx, tx, core.DeliveryIntentInsert{
		PostKind:      postKind,
		PostID:        message.ID,
		Target:        target,
		Attempt:       attempt.Attempt,
		EventOwner:    core.MessageEventOwnerKey(message, target),
		Addressee:     core.IntentAddressee(target),
		Reason:        reason,
		Delivery:      attempt.Delivery,
		ConnectedOnly: pending.connectedOnly,
		DedupeID:      dedupeID,
	}, eventID, eventSeq, pending.claimedAt)
	if err != nil {
		return model.MessageDelivery{}, retriedIntent{}, err
	}
	return attempt, committed, nil
}

func messageRetryProvenance(ctx context.Context, tx pgx.Tx, message model.Message, delivery string) (string, *int64, int64, error) {
	if message.Author.Kind == "system" && message.Author.ID == "dispatch-task-workflow" {
		var key string
		var event *int64
		var seq int64
		err := tx.QueryRow(ctx, `select dedupe_id, event_id, coalesce(event_seq, 0)
			from delivery_intents where post_kind = 'message' and post_id = $1 and attempt = 1 and dedupe_id like $2 || '%'`,
			message.ID, core.TaskFixFindingIntentPrefix).Scan(&key, &event, &seq)
		if !errors.Is(err, pgx.ErrNoRows) {
			return key, event, seq, err
		}
	}
	event, seq, err := loadMessageFirstEvent(ctx, tx, message.ID)
	return model.MessageIdempotencyKey(message.ID, delivery), event, seq, err
}

const acceptedAsUserTurn = "user_turn"

var MessageDeliveryAcceptances = []string{acceptedAsUserTurn}

const acceptFresh = `created_at >= now() - interval '` + contracts.DeliveryAcceptWindowInterval + `'`

const acceptByAuthor = `coalesce(
	lower(requested_by ->> 'id') = (select lower(author ->> 'id') from messages where id = $1),
	false)`

const acceptDirect = `coalesce((
	select m.issue_key is null and m.broadcast_id is null
	       and root.target = 'session:' || $3::text and root.broadcast_id is null
	from messages m, thread t join messages root on root.id = t.id
	where m.id = $1 and t.in_reply_to is null
), false)`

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
	var input acceptDeliveryInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	actor, ok := s.RequireActor(w, r, input.Actor)
	if !ok {
		return
	}
	storedAt, elapsedMs := input.logTiming()
	s.acceptDeliveryAs(w, r, actor, storedAt, elapsedMs, input.FirstHandling)
}

func messageIntentNamesSession(ctx context.Context, q core.Queryer, message model.Message, attempt int, session string) (bool, error) {
	target := core.MessageTarget(message.Target)
	if named, ok := strings.CutPrefix(target, "session:"); !ok || named != session {
		return false, nil
	}
	kind := model.IntentPostMessage
	if message.BroadcastID != nil {
		kind = model.IntentPostBroadcast
	}
	var named bool
	err := q.QueryRow(ctx, `
		select exists (
			select 1 from delivery_intents
			where post_kind in ($1, 'comment') and post_id = $2 and target = $3
			  and attempt = $4 and addressee = $5
		)
	`, kind, message.ID, target, attempt, session).Scan(&named)
	return named, err
}

func pendingIntentNamesSession(ctx context.Context, q core.Queryer, message model.Message, attempt model.MessageDelivery, number int, session string) (bool, error) {
	if attempt.SessionID != "" || attempt.State != model.DeliveryStatePending {
		return false, nil
	}
	return messageIntentNamesSession(ctx, q, message, number, session)
}

// DirectSendReceiptWait is how long the accept of a direct Send older than a minute waits for the
// listener's records of it. It is exported because a test whose server runs on a held clock moves
// that clock past the wait to make an accept find no record.
const DirectSendReceiptWait = 750 * time.Millisecond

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
	if err != nil || number < 1 || !core.FitsIntegerColumn(number) {
		core.WriteError(w, r, apicode.MessageNotFound, "message delivery not found")
		return
	}
	ctx := r.Context()
	message, err := s.LoadMessage(ctx, s.Deps.Store.Pool, "", r.PathValue("id"))
	if errors.Is(err, pgx.ErrNoRows) {
		s.RefuseMissingMessage(w, r, s.Deps.Store.Pool, core.ErrMessageMissing)
		return
	}
	if err != nil {
		if core.Unaddressed(err) {
			s.WriteHandlerError(w, r, core.ErrMessageMissing)
			return
		}
		s.WriteHandlerError(w, r, err)
		return
	}
	s.acceptDeliveryLocked(w, r, actor, message, number, storedAt, elapsedMs, acceptReceipt{token: token})
}

func (s *server) acceptDeliveryLocked(w http.ResponseWriter, r *http.Request, actor model.Actor, message model.Message, number int, storedAt time.Time, elapsedMs float64, receipt acceptReceipt) {
	ctx := r.Context()
	tx, err := s.Begin(ctx)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	if err := lockDeliveredMessage(ctx, tx, message.ID); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var sessionID, delivery, state string
	var direct, byPerson, byAgent, latest, byAuthor, fresh bool
	var connectedOnly bool
	var envelopeID *string
	var taken *int
	var requester *string
	err = tx.QueryRow(ctx, core.MessageThreadCTE+`
		select session_id, delivery, state,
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
		&sessionID, &delivery, &state, &direct, &byPerson, &byAgent, &latest, &taken, &requester, &byAuthor, &fresh,
		&connectedOnly, &envelopeID,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		core.WriteError(w, r, apicode.MessageNotFound, "message delivery not found")
		return
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	ownsAttempt := attemptIsFor(sessionID, actor.ID)
	if sessionID == "" && state == model.DeliveryStatePending {
		ownsAttempt, err = messageIntentNamesSession(ctx, tx, message, number, actor.ID)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	switch {
	case !ownsAttempt:
		core.WriteError(w, r, apicode.AcceptForbidden, "session may accept only its own delivery")
		return
	case !direct:
		core.WriteError(w, r, apicode.AcceptNotDirect,
			"only a direct message to this session, on no issue and from no broadcast, is taken as its turn")
		return
	case !byPerson:
		core.WriteError(w, r, apicode.AcceptNotWrittenByPerson,
			"only a message a person wrote is taken as the session's turn")
		return
	case byAgent:
		core.WriteError(w, r, apicode.AcceptWrittenByAgent,
			"this message was written by an agent acting for the person, so it is shown as a card rather than taken as the session's turn")
		return
	case delivery != "aside" && delivery != "steer":
		core.WriteError(w, r, apicode.AcceptNotAsideOrSteer,
			fmt.Sprintf("attempt %d is a %s, and only a Send or an Aside is taken as the session's turn", number, delivery))
		return
	case taken != nil:
		core.WriteError(w, r, apicode.AcceptAlreadyAccepted,
			fmt.Sprintf("attempt %d of this message was already accepted", *taken))
		return
	case !latest:
		core.WriteError(w, r, apicode.AcceptSuperseded,
			fmt.Sprintf("attempt %d is not this message's latest attempt", number))
		return
	case requester == nil || *requester != "user":
		core.WriteError(w, r, apicode.AcceptNotRequestedByPerson,
			fmt.Sprintf("no person requested attempt %d", number))
		return
	case !byAuthor:
		core.WriteError(w, r, apicode.AcceptNotRequestedByAuthor,
			fmt.Sprintf("attempt %d was requested by someone other than the person who wrote the message", number))
		return
	case state != model.DeliveryStatePending && !model.DeliveryTaken(state):
		core.WriteError(w, r, apicode.AcceptFailed,
			fmt.Sprintf("attempt %d failed, and only a pending, sent or queued attempt is taken as the session's turn", number))
		return
	}
	if !fresh {
		stale := func() {
			core.WriteError(w, r, apicode.AcceptStale, fmt.Sprintf("attempt %d was requested more than a minute ago", number))
		}
		if connectedOnly || isSessionSwitch(message, delivery) {
			stale()
			return
		}
		if receipt.receivedAt.IsZero() {
			claim, keyed := ctx.Value(core.RequestKeyClaimKey{}).(core.RequestKeyClaim)
			reader, ok := s.Deps.AgentPublisher.(directSendReceiptReader)
			if !ok || !keyed || receipt.token == "" {
				stale()
				return
			}
			if err := tx.Rollback(ctx); err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			proofCtx, cancel := s.Clock().WithTimeout(ctx, DirectSendReceiptWait)
			at, eventID, err := reader.DirectSendReceivedAt(proofCtx, actor.ID, message.ID, number, claim.Logical, receipt.token)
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
	accepted, err := core.ScanMessageDelivery(tx.QueryRow(ctx, `
		update message_deliveries set accepted_at = now(), accepted_as = $3, session_id = $4
		where message_id = $1 and attempt = $2
		  and ($5::timestamptz is null or $5::timestamptz between clock_timestamp() - interval '1 minute' and clock_timestamp())
		returning `+core.MessageDeliveryColumns,
		message.ID, number, acceptedAsUserTurn, actor.ID, receivedAt,
	))
	if !fresh && errors.Is(err, pgx.ErrNoRows) {
		core.WriteError(w, r, apicode.AcceptStale, fmt.Sprintf("attempt %d was requested more than a minute ago", number))
		return
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	event := core.MessageEvent(message, "message.accepted", actor, model.MessageAcceptedEventPayload{
		MessageID: message.ID, Attempt: number, SessionID: actor.ID,
		AcceptedAs: acceptedAsUserTurn, Target: core.MessageTarget(message.Target),
	})
	appended, err := s.AppendEvent(ctx, tx, event)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	accesslog.NoteDeliveryAccept(ctx, message.ID, storedAt, elapsedMs)
	if s.DeliveryAcceptLatency != nil && accepted.AcceptedAt != nil {
		if elapsed := accepted.AcceptedAt.Sub(accepted.CreatedAt); elapsed >= 0 {
			s.DeliveryAcceptLatency.Observe(elapsed.Seconds())
		}
	}
	s.Publish(ctx, appended)
	core.WriteJSON(w, http.StatusOK, core.AcceptedDelivery{MessageDelivery: accepted, Body: message.Body})
}

var errHandoffUnproven = errors.New("the attempt needs proof of its first handoff")

func staleAttempt(number int) error {
	return core.Errorf(apicode.AcceptStale, "attempt %d was requested more than a minute ago", number)
}

func (s *server) proveHandoff(ctx context.Context, tx pgx.Tx, actor model.Actor, messageID string, number int, token string) (acceptReceipt, error) {
	claim, keyed := ctx.Value(core.RequestKeyClaimKey{}).(core.RequestKeyClaim)
	reader, ok := s.Deps.AgentPublisher.(directSendReceiptReader)
	if !ok || !keyed || token == "" {
		return acceptReceipt{}, staleAttempt(number)
	}
	if err := tx.Rollback(ctx); err != nil {
		return acceptReceipt{}, err
	}
	proofCtx, cancel := s.Clock().WithTimeout(ctx, DirectSendReceiptWait)
	defer cancel()
	at, eventID, err := reader.DirectSendReceivedAt(proofCtx, actor.ID, messageID, number, claim.key, token)
	if err != nil || at.IsZero() || eventID == "" {
		return acceptReceipt{}, staleAttempt(number)
	}
	return acceptReceipt{receivedAt: at, eventID: eventID}, nil
}

func (s *server) takeDelivery(
	ctx context.Context, tx pgx.Tx, actor model.Actor, message model.Message, number int, receipt acceptReceipt,
) (accepted model.MessageDelivery, appended model.Event, err error) {
	if err := lockDeliveredMessage(ctx, tx, message.ID); err != nil {
		return accepted, appended, err
	}
	var sessionID, delivery, state string
	var direct, byPerson, byAgent, latest, byAuthor, fresh bool
	var connectedOnly bool
	var envelopeID *string
	var taken *int
	var requester *string
	err = tx.QueryRow(ctx, core.MessageThreadCTE+`
		select session_id, delivery, state,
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
		&sessionID, &delivery, &state, &direct, &byPerson, &byAgent, &latest, &taken, &requester, &byAuthor, &fresh,
		&connectedOnly, &envelopeID,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return accepted, appended, core.Errorf(apicode.MessageNotFound, "message delivery not found")
	}
	if err != nil {
		return accepted, appended, err
	}
	ownsAttempt := attemptIsFor(sessionID, actor.ID)
	if sessionID == "" && state == model.DeliveryStatePending {
		ownsAttempt, err = messageIntentNamesSession(ctx, tx, message, number, actor.ID)
		if err != nil {
			return accepted, appended, err
		}
	}
	switch {
	case !ownsAttempt:
		return accepted, appended, core.Errorf(apicode.AcceptForbidden, "session may accept only its own delivery")
	case !direct:
		return accepted, appended, core.Errorf(apicode.AcceptNotDirect,
			"only a direct message to this session, on no issue and from no broadcast, is taken as its turn")
	case !byPerson:
		return accepted, appended, core.Errorf(apicode.AcceptNotWrittenByPerson,
			"only a message a person wrote is taken as the session's turn")
	case byAgent:
		return accepted, appended, core.Errorf(apicode.AcceptWrittenByAgent,
			"this message was written by an agent acting for the person, so it is shown as a card rather than taken as the session's turn")
	case delivery != "aside" && delivery != "steer":
		return accepted, appended, core.Errorf(apicode.AcceptNotAsideOrSteer,
			"attempt %d is a %s, and only a Send or an Aside is taken as the session's turn", number, delivery)
	case taken != nil:
		return accepted, appended, core.Errorf(apicode.AcceptAlreadyAccepted,
			"attempt %d of this message was already accepted", *taken)
	case !latest:
		return accepted, appended, core.Errorf(apicode.AcceptSuperseded,
			"attempt %d is not this message's latest attempt", number)
	case requester == nil || *requester != "user":
		return accepted, appended, core.Errorf(apicode.AcceptNotRequestedByPerson,
			"no person requested attempt %d", number)
	case !byAuthor:
		return accepted, appended, core.Errorf(apicode.AcceptNotRequestedByAuthor,
			"attempt %d was requested by someone other than the person who wrote the message", number)
	case state != model.DeliveryStatePending && !model.DeliveryTaken(state):
		return accepted, appended, core.Errorf(apicode.AcceptFailed,
			"attempt %d failed, and only a pending, sent or queued attempt is taken as the session's turn", number)
	}
	if !fresh {
		if connectedOnly || isSessionSwitch(message, delivery) {
			return accepted, appended, staleAttempt(number)
		}
		if receipt.receivedAt.IsZero() {
			return accepted, appended, errHandoffUnproven
		}
		if envelopeID != nil && *envelopeID != receipt.eventID {
			return accepted, appended, staleAttempt(number)
		}
	}
	var receivedAt *time.Time
	if !fresh {
		receivedAt = &receipt.receivedAt
	}
	accepted, err = core.ScanMessageDelivery(tx.QueryRow(ctx, `
		update message_deliveries set accepted_at = now(), accepted_as = $3, session_id = $4
		where message_id = $1 and attempt = $2
		  and ($5::timestamptz is null or $5::timestamptz between clock_timestamp() - interval '1 minute' and clock_timestamp())
		returning `+core.MessageDeliveryColumns,
		message.ID, number, acceptedAsUserTurn, actor.ID, receivedAt,
	))
	if !fresh && errors.Is(err, pgx.ErrNoRows) {
		return accepted, appended, staleAttempt(number)
	}
	if err != nil {
		return accepted, appended, err
	}
	appended, err = s.AppendEvent(ctx, tx, core.MessageEvent(message, "message.accepted", actor, model.MessageAcceptedEventPayload{
		MessageID: message.ID, Attempt: number, SessionID: actor.ID,
		AcceptedAs: acceptedAsUserTurn, Target: core.MessageTarget(message.Target),
	}))
	return accepted, appended, err
}

func lockDeliveredMessage(ctx context.Context, tx pgx.Tx, id string) error {
	return store.ExecLockWait(ctx, tx, `select 1 from messages where id = $1 for no key update`, id)
}

func lockWithdrawnMessages(ctx context.Context, tx pgx.Tx, ids []string) error {
	return store.ExecLockWait(ctx, tx, `select id from messages where id = any($1::uuid[]) order by created_at, id for no key update`, ids)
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
	tx, err := s.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if message.IssueKey != nil {
		if _, err := s.LockIssue(ctx, tx, *message.IssueKey); err != nil {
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
		return core.DeletedPostError(refs.ItemMessage)
	}
	resolved := ResolvedMention{Target: target, Delivery: delivery}
	var pending pendingMessageDelivery
	var stranded model.MessageDelivery
	var strandedUrgency *string
	var lapsed, untried bool
	err = tx.QueryRow(ctx, `
		select attempt, delivery, session_id, urgency, `+model.ConnectedOnlySQL+`, `+model.DeliveryClaimFreeSQL+`,
		       exists (
		         select 1 from delivery_intents i
		         where i.post_kind in ('`+model.IntentPostMessage+`', '`+model.IntentPostBroadcast+`')
		           and i.post_id = message_deliveries.message_id and i.target = $2
		           and i.attempt = message_deliveries.attempt and i.first_tried_at is null
		       ) and not `+model.LaterReleaseMessageAttemptSQL("message_deliveries")+`
		from message_deliveries
		where message_id = $1 and state = 'pending'
		order by attempt
		limit 1
		for update
	`, message.ID, target).Scan(
		&stranded.Attempt, &stranded.Delivery, &stranded.SessionID, &strandedUrgency, &pending.connectedOnly, &lapsed, &untried,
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
		if stranded.Delivery != resolved.Delivery {
			stranded.MessageID, stranded.State = message.ID, "failed"
			failure := replacedInAnotherModeText(untried)
			stranded.Error = &failure
			if err := tx.QueryRow(ctx, `
				update message_deliveries set state = 'failed', error = $3, claimed_at = now()
				where message_id = $1 and attempt = $2 and state = 'pending'
				returning attempt
			`, message.ID, stranded.Attempt, failure).Scan(&stranded.Attempt); err != nil {
				return err
			}
			receipt, err := s.AppendEvent(ctx, tx, messageDeliveryReceipt(message, actor, stranded, resolved.title))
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
			set session_id = coalesce(nullif(session_id, ''), $3), claimed_at = now()
			where message_id = $1 and attempt = $2
			returning claimed_at, session_id
		`, message.ID, pending.attempt, resolved.attemptSessionID,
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
		s.Publish(ctx, *superseded)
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
	if err := core.HydrateMessageReplyBlocks(ctx, tx, core.EveryReader, &message); err != nil {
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
		Event: core.MessageEvent(
			message, "message.created", message.Author, thread.Payload(message, model.ReferenceChanges{}),
		),
		Delivery: map[string]any{"attempt": pending.attempt, "mode": pending.resolved.Delivery},
	})
	if err != nil {
		return fmt.Errorf("encode target delivery frame: %w", err)
	}
	pending.frame, pending.message = frame, message
	return tx.Commit(ctx)
}

const (
	untriedReplacedText      = "not sent: replaced by a retry in another mode"
	possiblySentReplacedText = "superseded by a retry in another mode; it may already have been delivered"
)

func replacedInAnotherModeText(untried bool) string {
	if untried {
		return untriedReplacedText
	}
	return possiblySentReplacedText
}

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
	return core.MessageEvent(message, "message.delivery", actor,
		model.MessageDeliveryEventPayload{
			MessageID: attempt.MessageID, Attempt: attempt.Attempt, Delivery: attempt.Delivery,
			SessionID: attempt.SessionID, Target: core.MessageTarget(message.Target), Title: title,
			State: attempt.State, Duplicate: attempt.Duplicate, Error: receiptError(attempt.Error),
		})
}

func (s *server) storedSessionTitle(ctx context.Context, sessionID string) string {
	titles, err := delivery.ResolveSessionTitles(ctx, s.Deps.Store.Pool, []string{sessionID})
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
	block *core.NamedBlock
	body  string
}

func (s *server) planMessageReply(
	ctx context.Context, tx pgx.Tx, who model.Actor, message model.Message, body string, inReplyToBlock, quote *string, occurrence *int,
) (messageReplyPlan, error) {
	plan := messageReplyPlan{body: body}
	if inReplyToBlock != nil {
		repair, block, err := s.PlanReplyBlock(ctx, tx, who, refs.ItemMessage, message.ID, *inReplyToBlock, "in_reply_to_block", apicode.InvalidMessage, quote, occurrence)
		if err != nil {
			plan.refusal, err = deferredRefusal(err)
			return plan, err
		}
		plan.parentIndex, plan.block = repair, block
		plan.replyBlock = block.ReplyBlock(message.IssueKey, "", "")
	}
	if err := tx.QueryRow(ctx, `select gen_random_uuid()::text, now()`).Scan(&plan.id, &plan.createdAt); err != nil {
		return plan, err
	}
	var err error
	plan.changes, plan.write, err = s.PlanPendingItem(
		ctx, tx, who, refs.ItemMessage, plan.id, plan.body, refs.PendingSource{IssueKey: message.IssueKey},
		plan.createdAt, message.IssueKey != nil, nil,
	)
	return plan, err
}

func (s *server) replyMessage(w http.ResponseWriter, r *http.Request) {
	var input messageReplyInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	followUp, followUpErr := followUpRequested(r)
	s.answerMessageDelivery(w, r, input, followUp, followUpErr)
}

func (s *server) answerMessageDelivery(w http.ResponseWriter, r *http.Request, input messageReplyInput, followUp bool, followUpErr error) {
	actor, ok := s.RequireActor(w, r, input.Actor)
	if !ok {
		return
	}
	if err := deliveryReplyRefusal(actor, input.Attempt, input.Body != nil, input.Error != nil); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if input.Body != nil {
		body, err := core.MessageBody(*input.Body, apicode.MessageInput)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		input.Body = &body
	}
	input.Error = core.LineFeedsOf(input.Error)
	if err := replyInputRefusal(input, input.Body != nil); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}

	if followUpErr != nil {
		s.WriteHandlerError(w, r, followUpErr)
		return
	}
	if s.answerDefinitionFrame(w, r, actor, input) {
		return
	}
	var roleReply roleHolderReply
	var err error
	if core.FitsIntegerColumn(input.Attempt) {
		roleReply, err = s.roleHolderReplyOf(r, actor, r.PathValue("id"), `
		select coalesce(m.target, ''), d.session_id
		from messages m left join message_deliveries d on d.message_id = m.id and d.attempt = $2
		where m.id = $1
	`, input.Attempt)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}

	kept, err := s.keptMessageReplier(r.Context(), r.PathValue("id"), input.Attempt)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	tx, err := s.Begin(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	message, err := s.deliveredMessage(r.Context(), tx, r.PathValue("id"))
	if errors.Is(err, core.ErrMessageMissing) {
		s.RefuseMissingMessage(w, r, tx, core.ErrMessageMissing)
		return
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if message.IssueKey != nil {
		if _, err := s.LockIssue(r.Context(), tx, *message.IssueKey); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if message, err = s.LoadMessage(r.Context(), tx, "", message.ID); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	if err := core.WithdrawnMessageRefusal(message.DeletedAt != nil); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var plan messageReplyPlan
	if input.Body != nil {
		if plan, err = s.planMessageReply(r.Context(), tx, actor, message, *input.Body, input.InReplyToBlock, input.Quote, input.Occurrence); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	if input.InReplyToBlock != nil {
		if err := lockReplyParentMessage(r.Context(), tx, message.ID); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	attempt, err := deliveryAttemptOf(r.Context(), tx, deliveryAttemptSelect+" for update", message.ID, input.Attempt)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if kept.takes(core.MessageTarget(message.Target), attempt.SessionID, attempt.State, actor.ID) {
		pinned, err := core.ScanMessageDelivery(tx.QueryRow(r.Context(), `
			update message_deliveries set session_id = $3
			where message_id = $1 and attempt = $2 and coalesce(session_id, '') = '' and state = 'queued'
			returning `+core.MessageDeliveryColumns,
			message.ID, input.Attempt, actor.ID,
		))
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			s.WriteHandlerError(w, r, err)
			return
		}
		if err == nil {
			attempt = pinned
		}
	}
	intentNamesActor, err := pendingIntentNamesSession(r.Context(), tx, message, attempt, input.Attempt, actor.ID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := replierRefusal(attempt, actor, roleReply, core.MessageTarget(message.Target), intentNamesActor); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if intentNamesActor {
		if _, err := tx.Exec(r.Context(), `
			update message_deliveries set session_id = $3 where message_id = $1 and attempt = $2
		`, message.ID, input.Attempt, actor.ID); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		attempt.SessionID = actor.ID
	}
	if err := commandOutcomeRefusal(input.CommandOutcome != nil, message, attempt, actor); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var response any
	status := http.StatusOK
	var events []model.Event
	switch {
	case attempt.ReplyID != nil:
		if err := followUpBlockRefusal(followUp, input.InReplyToBlock, message.ID); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		answer, err := s.LoadMessage(r.Context(), tx, messageIssueKey(message), *attempt.ReplyID)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if err := commandOutcomeFollowUpRefusal(input.CommandOutcome != nil && followUp && input.Body != nil, answer, actor); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		read, posted, err := s.replyAfterAnswer(r.Context(), tx, answer, actor, input.Body != nil && followUp, plan, texttrees.Wanted(r))
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if posted == nil {
			if err := core.HydrateMessageReplyBlocks(r.Context(), tx, actor, &read.Message); err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			texttrees.ShapeBuilt(texttrees.Wanted(r), read.Shape)
		}
		response = read
		if posted != nil {
			events = append(events, *posted)
			status = http.StatusCreated
		}
	case input.Error != nil && attempt.State == "failed":
		timed, err := core.TimedMessageAttempt(r.Context(), tx, attempt)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		response = timed
	case input.Error != nil:
		errorAuthor, err := json.Marshal(actor)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		updated, err := core.ScanMessageDelivery(tx.QueryRow(r.Context(), `
			update message_deliveries set state = 'failed', error = $3, error_author = $4 where message_id = $1 and attempt = $2
			returning `+core.MessageDeliveryColumns,
			message.ID, input.Attempt, *input.Error, errorAuthor,
		))
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		receipt, err := s.AppendEvent(r.Context(), tx, messageDeliveryReceipt(message, actor, updated, ""))
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		response, events = updated, append(events, receipt)
	default:
		if plan.refusal != nil {
			s.WriteHandlerError(w, r, plan.refusal)
			return
		}
		if err := plan.parentIndex.Write(r.Context(), tx); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		reply, answered, err := s.insertSessionReply(r.Context(), tx, message, actor, plan)
		if err != nil {
			s.WriteHandlerError(w, r, err)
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
			s.WriteHandlerError(w, r, err)
			return
		}
		response, events, status = core.ReplyRead{ShapedMessage: core.NewShapedMessage(reply, texttrees.Wanted(r))}, append(events, answered), http.StatusCreated
	}
	if input.CommandOutcome != nil && len(events) != 0 {
		if _, err := tx.Exec(r.Context(), `
			update message_deliveries set command_outcome = $3, command_outcome_at = now()
			where message_id = $1 and attempt = $2 and command_outcome is null
		`, message.ID, input.Attempt, *input.CommandOutcome); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.Publish(r.Context(), events...)
	core.WriteJSON(w, status, response)
}

func (s *server) lockAnsweredMessage(ctx context.Context, tx pgx.Tx, id string) (model.Message, error) {
	message, err := s.LoadMessage(ctx, tx, "", id)
	if core.Unaddressed(err) {
		return model.Message{}, core.Errorf(apicode.MessageNotFound, "message not found")
	}
	if err != nil || message.IssueKey == nil {
		return message, err
	}
	if _, err := s.LockIssue(ctx, tx, *message.IssueKey); err != nil {
		return model.Message{}, err
	}
	return s.LoadMessage(ctx, tx, "", message.ID)
}

type attemptReply struct {
	actor     model.Actor
	message   model.Message
	input     messageReplyInput
	followUp  bool
	plan      messageReplyPlan
	roleReply roleHolderReply
	kept      keptRoleReplier
	trees     bool
}

type attemptAnswer struct {
	status int
	body   any
	stored *core.ReplyRead
	events []model.Event
}

func (s *server) answerAttempt(ctx context.Context, tx pgx.Tx, reply attemptReply) (attemptAnswer, error) {
	actor, message, input, plan := reply.actor, reply.message, reply.input, reply.plan
	attempt, err := core.ScanMessageDelivery(tx.QueryRow(ctx, `
		select `+core.MessageDeliveryColumns+`
		from message_deliveries where message_id = $1 and attempt = $2 for update
	`, message.ID, input.Attempt))
	if errors.Is(err, pgx.ErrNoRows) {
		return attemptAnswer{}, core.Errorf(apicode.MessageNotFound, "message delivery not found")
	}
	if err != nil {
		return attemptAnswer{}, err
	}
	if reply.kept.takes(core.MessageTarget(message.Target), attempt.SessionID, attempt.State, actor.ID) {
		pinned, err := core.ScanMessageDelivery(tx.QueryRow(ctx, `
			update message_deliveries set session_id = $3
			where message_id = $1 and attempt = $2 and coalesce(session_id, '') = '' and state = 'queued'
			returning `+core.MessageDeliveryColumns,
			message.ID, input.Attempt, actor.ID,
		))
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return attemptAnswer{}, err
		}
		if err == nil {
			attempt = pinned
		}
	}
	intentNamesActor := false
	if attempt.SessionID == "" && attempt.State == model.DeliveryStatePending {
		if intentNamesActor, err = messageIntentNamesSession(ctx, tx, message, input.Attempt, actor.ID); err != nil {
			return attemptAnswer{}, err
		}
	}
	if !attemptIsFor(attempt.SessionID, actor.ID) && !intentNamesActor && !reply.roleReply.allows(core.MessageTarget(message.Target)) {
		return attemptAnswer{}, core.Errorf(apicode.ReplyForbidden, replyForbiddenSession)
	}
	if intentNamesActor {
		if _, err := tx.Exec(ctx, `
			update message_deliveries set session_id = $3 where message_id = $1 and attempt = $2
		`, message.ID, input.Attempt, actor.ID); err != nil {
			return attemptAnswer{}, err
		}
		attempt.SessionID = actor.ID
	}
	if input.CommandOutcome != nil && (!model.IsCommandLine(message.Body) || attempt.AcceptedAt == nil || attempt.SessionID != actor.ID) {
		return attemptAnswer{}, core.Errorf(apicode.ReplyForbidden, "command_outcome requires the original session of an accepted direct command Send or Aside")
	}
	answer := attemptAnswer{status: http.StatusOK}
	switch {
	case attempt.ReplyID != nil:
		if reply.followUp && input.InReplyToBlock != nil {
			return attemptAnswer{}, core.Errorf(apicode.InvalidMessage,
				"a follow-up is filed under the session's first reply, so it names no block of message %s", message.ID)
		}
		first, err := s.LoadMessage(ctx, tx, messageIssueKey(message), *attempt.ReplyID)
		if err != nil {
			return attemptAnswer{}, err
		}
		if input.CommandOutcome != nil && reply.followUp && input.Body != nil &&
			(first.Author.Kind != "session" || first.Author.ID != actor.ID) {
			return attemptAnswer{}, core.Errorf(apicode.ReplyForbidden, "a command outcome follow-up requires a first reply by the original session")
		}
		read, posted, err := s.replyAfterAnswer(ctx, tx, first, actor, input.Body != nil && reply.followUp, plan, reply.trees)
		if err != nil {
			return attemptAnswer{}, err
		}
		if posted == nil {
			answer.stored = &read
		} else {
			answer.body, answer.status = read, http.StatusCreated
			answer.events = append(answer.events, *posted)
		}
	case input.Error != nil && attempt.State == "failed":
		answer.body = attempt
	case input.Error != nil:
		errorAuthor, err := json.Marshal(actor)
		if err != nil {
			return attemptAnswer{}, err
		}
		updated, err := core.ScanMessageDelivery(tx.QueryRow(ctx, `
			update message_deliveries set state = 'failed', error = $3, error_author = $4 where message_id = $1 and attempt = $2
			returning `+core.MessageDeliveryColumns,
			message.ID, input.Attempt, *input.Error, errorAuthor,
		))
		if err != nil {
			return attemptAnswer{}, err
		}
		receipt, err := s.AppendEvent(ctx, tx, messageDeliveryReceipt(message, actor, updated, ""))
		if err != nil {
			return attemptAnswer{}, err
		}
		answer.body, answer.events = updated, append(answer.events, receipt)
	default:
		if plan.refusal != nil {
			return attemptAnswer{}, plan.refusal
		}
		if err := plan.parentIndex.Write(ctx, tx); err != nil {
			return attemptAnswer{}, err
		}
		posted, event, err := s.insertSessionReply(ctx, tx, message, actor, plan)
		if err != nil {
			return attemptAnswer{}, err
		}
		if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			b.Queue("", `
				update message_deliveries set reply_id = $3, state = 'sent', error = null
				where message_id = $1 and attempt = $2
			`, message.ID, input.Attempt, posted.ID)
			return queueAnsweredDelivery(b, answeredDelivery{
				session: attempt.SessionID, was: attempt.State,
			}, actor, event.CreatedAt, event.ID)
		}); err != nil {
			return attemptAnswer{}, err
		}
		answer.body, answer.events, answer.status = core.ReplyRead{shapedMessage: core.NewShapedMessage(posted, reply.trees)}, append(answer.events, event), http.StatusCreated
	}
	if input.CommandOutcome != nil && len(answer.events) != 0 {
		if _, err := tx.Exec(ctx, `
			update message_deliveries set command_outcome = $3, command_outcome_at = now()
			where message_id = $1 and attempt = $2 and command_outcome is null
		`, message.ID, input.Attempt, *input.CommandOutcome); err != nil {
			return attemptAnswer{}, err
		}
	}
	return answer, nil
}

func replyInputRefusal(input messageReplyInput, body bool) error {
	if input.InReplyToBlock != nil && !body {
		return core.Errorf(apicode.InvalidMessage, "in_reply_to_block names the block a reply's body answers; an error report has none")
	}
	if err := core.ReplyQuoteRefusal(apicode.InvalidMessage, "in_reply_to_block", input.InReplyToBlock, input.Quote, input.Occurrence); err != nil {
		return err
	}
	if input.CommandOutcome != nil && !input.CommandOutcome.Terminal() {
		return core.Errorf(apicode.InvalidMessage, "command_outcome must be one of ran, refused, not_sent")
	}
	return nil
}

func deliveryReplyRefusal(actor model.Actor, attempt int, body, failure bool) error {
	if actor.Kind != "session" || body == failure {
		return core.Errorf(apicode.ReplyForbidden, "reply requires one body or error for a delivery attempt")
	}
	if attempt < 1 {
		return core.InputErrorf("attempt", apicode.ReplyForbidden, "reply requires one body or error for a delivery attempt")
	}
	return nil
}

func (s *server) deliveredMessage(ctx context.Context, q core.Queryer, id string) (model.Message, error) {
	message, err := s.LoadMessage(ctx, q, "", id)
	if core.Unaddressed(err) {
		return model.Message{}, core.ErrMessageMissing
	}
	if err != nil {
		return model.Message{}, err
	}
	return message, nil
}

const deliveryAttemptSelect = `select ` + core.MessageDeliveryColumns + ` from message_deliveries where message_id = $1 and attempt = $2`

func deliveryAttemptOf(ctx context.Context, q core.Queryer, statement, messageID string, attempt int) (model.MessageDelivery, error) {
	missing := core.Errorf(apicode.MessageNotFound, "message delivery not found")
	if !core.FitsIntegerColumn(attempt) {
		return model.MessageDelivery{}, missing
	}
	read, err := core.ScanMessageDelivery(q.QueryRow(ctx, statement, messageID, attempt))
	if core.Unaddressed(err) {
		return model.MessageDelivery{}, missing
	}
	if err != nil {
		return model.MessageDelivery{}, err
	}
	return read, nil
}

func replierRefusal(attempt model.MessageDelivery, actor model.Actor, roleReply roleHolderReply, route string, intentNamesActor bool) error {
	if !attemptIsFor(attempt.SessionID, actor.ID) && !intentNamesActor && !roleReply.allows(route) {
		return core.Errorf(apicode.ReplyForbidden, replyForbiddenSession)
	}
	return nil
}

func commandOutcomeRefusal(outcome bool, message model.Message, attempt model.MessageDelivery, actor model.Actor) error {
	if outcome && (!model.IsCommandLine(message.Body) || attempt.AcceptedAt == nil || attempt.SessionID != actor.ID) {
		return core.Errorf(apicode.ReplyForbidden, "command_outcome requires the original session of an accepted direct command Send or Aside")
	}
	return nil
}

func followUpBlockRefusal(followUp bool, block *string, messageID string) error {
	if followUp && block != nil {
		return core.Errorf(apicode.InvalidMessage, "a follow-up is filed under the session's first reply, so it names no block of message %s", messageID)
	}
	return nil
}

func commandOutcomeFollowUpRefusal(outcome bool, answer model.Message, actor model.Actor) error {
	if outcome && (answer.Author.Kind != "session" || answer.Author.ID != actor.ID) {
		return core.Errorf(apicode.ReplyForbidden, "a command outcome follow-up requires a first reply by the original session")
	}
	return nil
}

func (s *server) keptMessageReplier(ctx context.Context, messageID string, attempt int) (keptRoleReplier, error) {
	if _, err := uuid.Parse(messageID); err != nil || !core.FitsIntegerColumn(attempt) {
		return keptRoleReplier{}, nil
	}
	var target *string
	var sessionID, state string
	err := s.Deps.Store.Pool.QueryRow(ctx, `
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
	if !keptRoleAttempt(core.MessageTarget(target), sessionID, state) {
		return keptRoleReplier{}, nil
	}
	return s.keptRoleHolder(ctx, core.MessageTarget(target))
}

func (s *server) replyAfterAnswer(
	ctx context.Context, tx pgx.Tx, answer model.Message, actor model.Actor, post bool,
	plan messageReplyPlan, trees bool,
) (core.ReplyRead, *model.Event, error) {
	if !post {
		return core.ReplyRead{ShapedMessage: core.NewShapedMessage(answer, trees), Duplicate: true}, nil, nil
	}
	if err := core.WithdrawnMessageRefusal(answer.DeletedAt != nil); err != nil {
		return core.ReplyRead{}, nil, err
	}
	posted, err := core.ScanMessage(tx.QueryRow(ctx, `
		select `+core.MessageColumns+`
		from messages
		where (id = $1 or in_reply_to = $1) and body = $2
		  and author->>'kind' = 'session' and author->>'id' = $3
		order by created_at desc limit 1
	`, answer.ID, plan.body, actor.ID))
	if err == nil {
		return core.ReplyRead{ShapedMessage: core.NewShapedMessage(posted, trees), Duplicate: true}, nil, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return core.ReplyRead{}, nil, err
	}
	followUpReply, event, err := s.insertSessionReply(ctx, tx, answer, actor, plan)
	if err != nil {
		return core.ReplyRead{}, nil, err
	}
	return core.ReplyRead{ShapedMessage: core.NewShapedMessage(followUpReply, trees)}, &event, nil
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
	return false, core.Errorf(apicode.MessageInput, "follow_up must be true or false")
}

func (s *server) insertSessionReply(
	ctx context.Context, tx pgx.Tx, parent model.Message, actor model.Actor, plan messageReplyPlan,
) (model.Message, model.Event, error) {
	author, err := json.Marshal(actor)
	if err != nil {
		return model.Message{}, model.Event{}, err
	}
	quote, occurrence := core.ReplyQuote(plan.replyBlock)
	var reply model.Message
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		b.Queue("", `
			insert into messages (id, issue_key, author, body, target, in_reply_to, replies_to_block, replies_to_quote, replies_to_occurrence, created_at)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
			returning `+core.MessageColumns+`
		`, plan.id, parent.IssueKey, author, plan.body, parent.Target, parent.ID, plan.block.NodeID(), quote, occurrence, plan.createdAt).QueryRow(func(row pgx.Row) error {
			var err error
			reply, err = core.ScanMessage(row)
			return err
		})
		return nil
	}); err != nil {
		return model.Message{}, model.Event{}, err
	}
	messageNode, err := core.PlanMessageNode(ctx, tx, reply.ID, reply.IssueKey, reply.InReplyTo, actor, reply.Target, reply.CreatedAt)
	if err != nil {
		return model.Message{}, model.Event{}, err
	}
	reply.ReplyBlock = plan.replyBlock
	replyParent := messageReplyParentOf(parent)
	if plan.block != nil {
		replyParent.ReplyBody = core.MessageReplyPreview(plan.block.Excerpt)
	}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		graphstore.QueueNodes(b, messageNode)
		return plan.write(b)
	}); err != nil {
		return model.Message{}, model.Event{}, err
	}
	thread, err := replyParent.Thread(ctx, tx)
	if err != nil {
		return model.Message{}, model.Event{}, err
	}
	payload := thread.Payload(reply, plan.changes)
	payload.ThreadLogins, err = core.MessageThreadLogins(ctx, tx, reply)
	if err != nil {
		return model.Message{}, model.Event{}, err
	}
	event, err := s.AppendCausingEvent(ctx, tx, core.MessageEvent(reply, "message.answered", actor, payload), messageNode)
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
