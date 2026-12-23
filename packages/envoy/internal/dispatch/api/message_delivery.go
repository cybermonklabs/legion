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
	"github.com/sjawhar/envoy/listenerwire"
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
	attempt, err := s.deliverMessage(context.WithoutCancel(r.Context()), message, delivery, actor, nil)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusCreated, attempt)
}

const acceptedAsUserTurn = "user_turn"

// MessageDeliveryAcceptances are the marks a session can leave on an accepted delivery.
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
	s.acceptDeliveryAs(w, r, actor, storedAt, elapsedMs)
}

func (s *server) acceptDeliveryAs(w http.ResponseWriter, r *http.Request, actor model.Actor, storedAt time.Time, elapsedMs float64) {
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
	event := messageEvent(message, "message.accepted", actor, model.MessageAcceptedEventPayload{
		MessageID: message.ID, Attempt: number, SessionID: actor.ID,
		AcceptedAs: acceptedAsUserTurn, Target: messageTarget(message.Target),
	})
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `select 1 from messages where id = $1 for no key update`, message.ID); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var sessionID, delivery, state string
	var direct, byPerson, byAgent, latest, byAuthor, fresh bool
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
		       `+acceptFresh+`
		from message_deliveries
		where message_id = $1 and attempt = $2
	`, message.ID, number, actor.ID).Scan(
		&sessionID, &delivery, &state, &direct, &byPerson, &byAgent, &latest, &taken, &requester, &byAuthor, &fresh,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, r, apicode.MessageNotFound, "message delivery not found")
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	switch {
	case sessionID != actor.ID:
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
	case !fresh:
		writeError(w, r, apicode.AcceptStale,
			fmt.Sprintf("attempt %d was requested more than a minute ago", number))
		return
	}
	accepted, err := scanMessageDelivery(tx.QueryRow(ctx, `
		update message_deliveries set accepted_at = now(), accepted_as = $3
		where message_id = $1 and attempt = $2
		returning `+messageDeliveryColumns,
		message.ID, number, acceptedAsUserTurn,
	))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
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

type pendingMessageDelivery struct {
	attemptClaim
	resolved      ResolvedMention
	urgency       *string
	connectedOnly bool
	frame         []byte
	message       model.Message
}

func (s *server) messageDeliveryRoute(ctx context.Context, message model.Message, resumeAttempt int) (string, error) {
	var pinned string
	var lapsed bool
	var err error
	if resumeAttempt > 0 {
		lapsed = true
		err = s.deps.Store.Pool.QueryRow(ctx, `
			select session_id from message_deliveries
			where message_id = $1 and attempt = $2 and state = 'pending'
		`, message.ID, resumeAttempt).Scan(&pinned)
	} else {
		err = s.deps.Store.Pool.QueryRow(ctx, `
			select session_id, `+model.DeliveryClaimFreeSQL+`
			from message_deliveries
			where message_id = $1 and state = 'pending'
			order by attempt
			limit 1
		`, message.ID).Scan(&pinned, &lapsed)
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	if err != nil || !lapsed || pinned == "" {
		return messageTarget(message.Target), nil
	}
	return "session:" + pinned, nil
}

func (s *server) recordPendingMessageDelivery(
	ctx context.Context,
	message model.Message,
	actor model.Actor,
	resolved ResolvedMention,
	replyThread *messageReplyThread,
	resumeAttempt int,
) (pendingMessageDelivery, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return pendingMessageDelivery{}, err
	}
	defer tx.Rollback(ctx)
	if message.IssueKey != nil {
		if _, err := s.lockIssue(ctx, tx, *message.IssueKey); err != nil {
			return pendingMessageDelivery{}, err
		}
	}
	var target string
	var deleted bool
	if message.IssueKey != nil {
		if err := tx.QueryRow(ctx, `
			select target, body, edited_at, deleted_at is not null from messages where id = $1 for no key update
		`, message.ID).Scan(&target, &message.Body, &message.EditedAt, &deleted); err != nil {
			return pendingMessageDelivery{}, err
		}
	} else if err := tx.QueryRow(ctx, `select target from messages where id = $1 for no key update`, message.ID).Scan(&target); err != nil {
		return pendingMessageDelivery{}, err
	}
	if resumeAttempt == 0 && deleted {
		return pendingMessageDelivery{}, deletedPostError(refs.ItemMessage)
	}
	pending := pendingMessageDelivery{resolved: resolved}
	if resumeAttempt > 0 {
		var bound model.MessageDelivery
		var free bool
		err = tx.QueryRow(ctx, `
			select attempt, delivery, session_id, urgency, `+model.ConnectedOnlySQL+`, `+model.DeliveryClaimFreeSQL+`
			from message_deliveries
			where message_id = $1 and attempt = $2 and state = 'pending'
			for update
		`, message.ID, resumeAttempt).Scan(
			&bound.Attempt, &bound.Delivery, &bound.SessionID, &pending.urgency, &pending.connectedOnly, &free,
		)
		if errors.Is(err, pgx.ErrNoRows) {
			if deleted {
				return pendingMessageDelivery{}, errAttemptNotPending
			}
			return s.openFirstMessageDeliveryAttempt(
				ctx, tx, message, target, actor, resolved, replyThread, resumeAttempt,
			)
		}
		if err != nil {
			return pendingMessageDelivery{}, err
		}
		if !free || bound.Delivery != resolved.Delivery ||
			(bound.SessionID != "" && "session:"+bound.SessionID != resolved.Target) {
			return pendingMessageDelivery{}, errAttemptNotPending
		}
		if bound.SessionID == "" && target != resolved.Target {
			return pendingMessageDelivery{}, errStaleResolution
		}
		pending.attempt = bound.Attempt
		if err := tx.QueryRow(ctx, `
			update message_deliveries
			set session_id = coalesce(nullif(session_id, ''), $3), claimed_at = now()
			where message_id = $1 and attempt = $2 and state = 'pending'
			returning claimed_at, session_id
		`, message.ID, pending.attempt, resolved.attemptSessionID,
		).Scan(&pending.claimedAt, &pending.resolved.attemptSessionID); err != nil {
			return pendingMessageDelivery{}, err
		}
		if err := finishPendingMessageDelivery(ctx, tx, s, message, replyThread, &pending); err != nil {
			return pendingMessageDelivery{}, err
		}
		return pending, nil
	}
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
		return pendingMessageDelivery{}, err
	case err == nil && lapsed:
		recipient := target
		if stranded.SessionID != "" {
			recipient = "session:" + stranded.SessionID
		}
		if recipient != resolved.Target {
			return pendingMessageDelivery{}, errStaleResolution
		}
		if stranded.SessionID != "" && stranded.Delivery != resolved.Delivery {
			stranded.MessageID, stranded.State = message.ID, "failed"
			failure := supersededByModeChangeText
			stranded.Error = &failure
			if err := tx.QueryRow(ctx, `
				update message_deliveries set state = 'failed', error = $3, claimed_at = now()
				where message_id = $1 and attempt = $2 and state = 'pending'
				returning attempt
			`, message.ID, stranded.Attempt, failure).Scan(&stranded.Attempt); err != nil {
				return pendingMessageDelivery{}, err
			}
			receipt, err := s.appendEvent(ctx, tx, messageDeliveryReceipt(message, actor, stranded, resolved.title))
			if err != nil {
				return pendingMessageDelivery{}, err
			}
			superseded = &receipt
			if err := s.insertMessageDeliveryAttempt(ctx, tx, message, actor, resolved, &pending); err != nil {
				return pendingMessageDelivery{}, err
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
			return pendingMessageDelivery{}, err
		}
	default:
		if target != resolved.Target {
			return pendingMessageDelivery{}, errStaleResolution
		}
		if err := s.insertMessageDeliveryAttempt(ctx, tx, message, actor, resolved, &pending); err != nil {
			return pendingMessageDelivery{}, err
		}
	}
	if err := finishPendingMessageDelivery(ctx, tx, s, message, replyThread, &pending); err != nil {
		return pendingMessageDelivery{}, err
	}
	if superseded != nil {
		s.publish(ctx, *superseded)
	}
	return pending, nil
}

func (s *server) openFirstMessageDeliveryAttempt(
	ctx context.Context,
	tx pgx.Tx,
	message model.Message,
	target string,
	actor model.Actor,
	resolved ResolvedMention,
	replyThread *messageReplyThread,
	resumeAttempt int,
) (pendingMessageDelivery, error) {
	if resumeAttempt != 1 {
		return pendingMessageDelivery{}, errAttemptNotPending
	}
	var attempted bool
	if err := tx.QueryRow(ctx,
		`select exists (select 1 from message_deliveries where message_id = $1)`, message.ID,
	).Scan(&attempted); err != nil {
		return pendingMessageDelivery{}, err
	}
	if attempted {
		return pendingMessageDelivery{}, errAttemptNotPending
	}
	if target != resolved.Target {
		return pendingMessageDelivery{}, errStaleResolution
	}
	pending := pendingMessageDelivery{resolved: resolved}
	if err := s.insertMessageDeliveryAttempt(ctx, tx, message, actor, resolved, &pending); err != nil {
		return pendingMessageDelivery{}, err
	}
	if err := finishPendingMessageDelivery(ctx, tx, s, message, replyThread, &pending); err != nil {
		return pendingMessageDelivery{}, err
	}
	return pending, nil
}

func finishPendingMessageDelivery(
	ctx context.Context,
	tx pgx.Tx,
	s *server,
	message model.Message,
	replyThread *messageReplyThread,
	pending *pendingMessageDelivery,
) error {
	thread := replyThread
	if thread == nil {
		if err := hydrateMessageReplyBlocks(ctx, tx, everyReader, &message); err != nil {
			return err
		}
		derived, err := loadMessageReplyThread(ctx, tx, message)
		if err != nil {
			return err
		}
		thread = &derived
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
		})
}

func (s *server) completeMessageDelivery(
	ctx context.Context,
	message model.Message,
	actor model.Actor,
	pending pendingMessageDelivery,
	outcome sendOutcome,
) (model.MessageDelivery, error) {
	state, failure := deliveryOutcome(outcome.failure, outcome.queued)
	reported := model.MessageDelivery{
		MessageID: message.ID, Attempt: pending.attempt, Delivery: pending.resolved.Delivery,
		SessionID: pending.resolved.attemptSessionID, EnvelopeID: outcome.envelopeID, State: state,
		Duplicate: outcome.duplicate, Error: failure,
	}
	return s.settleMessageDelivery(ctx, message, actor, pending, reported,
		func(ctx context.Context, tx pgx.Tx) (model.MessageDelivery, error) {
			post := listenerwire.DispatchPost{Kind: listenerwire.DispatchPostMessage, ID: message.ID}
			written, writtenFailure, envelopeID, err := keptDeliveryExpired(ctx, tx, post, messageTarget(message.Target),
				reported.State, reported.Error, reported.EnvelopeID)
			if err != nil {
				return model.MessageDelivery{}, err
			}
			return scanMessageDelivery(tx.QueryRow(ctx, `
				update message_deliveries set envelope_id = $4, state = $5, error = $6, duplicate = $7, session_id = $8
				where message_id = $1 and attempt = $2 and state = 'pending' and claimed_at = $3
				returning `+messageDeliveryColumns,
				message.ID, pending.attempt, pending.claimedAt, envelopeID, written, writtenFailure, reported.Duplicate,
				reported.SessionID,
			))
		},
		func(b *store.WriteBatch, settled model.MessageDelivery) error {
			return graphstore.QueueReached(b, settled.State, settled.SessionID, actor, settled.CreatedAt, graphstore.LatestEvent)
		},
	)
}

func (s *server) settleMessageDelivery(
	ctx context.Context, message model.Message, actor model.Actor, pending pendingMessageDelivery,
	reported model.MessageDelivery,
	settle func(context.Context, pgx.Tx) (model.MessageDelivery, error),
	stated func(*store.WriteBatch, model.MessageDelivery) error,
) (model.MessageDelivery, error) {
	return settleDeliveryAttempt(ctx, s, reported, settle,
		func(ctx context.Context, tx pgx.Tx) (model.MessageDelivery, bool, *string, error) {
			var mine bool
			answered, err := scanMessageDelivery(tx.QueryRow(ctx, `
				select `+messageDeliveryColumns+`, claimed_at is not distinct from $3
				from message_deliveries where message_id = $1 and attempt = $2
			`, message.ID, pending.attempt, pending.claimedAt), &mine)
			return answered, mine, answered.ReplyID, err
		},
		func(settled model.MessageDelivery) model.Event {
			return messageDeliveryReceipt(message, actor, settled, pending.resolved.title)
		},
		stated,
	)
}

func (s *server) deliverMessage(
	ctx context.Context,
	message model.Message,
	delivery string,
	actor model.Actor,
	replyThread *messageReplyThread,
) (model.MessageDelivery, error) {
	return s.deliverMessageResuming(ctx, message, delivery, actor, replyThread, 0)
}

var errAttemptNotPending = errors.New("delivery attempt is no longer pending")

func (s *server) deliverMessageResuming(
	ctx context.Context,
	message model.Message,
	delivery string,
	actor model.Actor,
	replyThread *messageReplyThread,
	resumeAttempt int,
) (model.MessageDelivery, error) {
	pending, err := resolveThenLock(ctx,
		func(ctx context.Context) (ResolvedMention, error) {
			route, err := s.messageDeliveryRoute(ctx, message, resumeAttempt)
			if err != nil {
				return ResolvedMention{}, err
			}
			return s.resolveMentionTarget(ctx, route, delivery, 0), nil
		},
		func(ctx context.Context, resolved ResolvedMention) (pendingMessageDelivery, error) {
			return s.recordPendingMessageDelivery(ctx, message, actor, resolved, replyThread, resumeAttempt)
		},
		errorf(apicode.MessageTargetChanged,
			"the message's target changed while this delivery was being recorded"),
	)
	if err != nil {
		return model.MessageDelivery{}, err
	}
	message = pending.message
	key := message.ID + ":" + pending.resolved.Delivery
	connectedOnly := pending.connectedOnly || isSessionSwitch(message, pending.resolved.Delivery)
	wanted := contracts.ExpectsReplyOptional
	takeover := s.newTakeoverRetry()
	var outcome sendOutcome
	held := true
	err = takeover.retry(ctx,
		func() string {
			outcome = s.sendResolvedDelivery(ctx, resolvedDelivery{
				target: pending.resolved, route: messageTarget(message.Target),
				post: listenerwire.DispatchPost{Kind: listenerwire.DispatchPostMessage, ID: message.ID},
				body: message.Body, idempotencyKey: key, urgency: pending.urgency, wanted: wanted, frame: pending.frame,
				connectedOnly: connectedOnly,
			})
			return outcome.failure
		},
		func() (bool, error) {
			renewed, stillHeld, err := s.renewMessageDeliveryClaim(ctx, message, pending)
			if stillHeld {
				pending = renewed
			}
			held = stillHeld
			return stillHeld, err
		},
	)
	if err != nil {
		return model.MessageDelivery{}, err
	}
	if held && outcome.roleNotKept {
		waiting, ok, err := s.awaitRoleHolder(ctx, message, pending)
		if err != nil {
			return model.MessageDelivery{}, err
		}
		if ok {
			return waiting, nil
		}
	}
	if refused := outcome.refused; refused != nil {
		pending.resolved.attemptSessionID, pending.resolved.title = refused.attemptSessionID, refused.title
	}
	if outcome.reached != "" {
		pending.resolved.attemptSessionID, pending.resolved.title = outcome.reached, s.storedSessionTitle(ctx, outcome.reached)
	}
	if held && s.mayQueueForUnknownSession(message, pending, connectedOnly, outcome.failure) {
		pending, held, err = s.holdMessageDeliveryClaim(ctx, message, pending, pending)
		if err != nil {
			return model.MessageDelivery{}, err
		}
		if held {
			var cutoff error
			outcome, cutoff = s.queueForUnknownSession(ctx, message, pending, key, wanted, outcome.failure)
			if cutoff != nil {
				waiting, released, err := s.releaseMessageDeliveryClaim(ctx, message, pending, 0)
				if err != nil || released {
					return waiting, err
				}
				reported := model.MessageDelivery{
					MessageID: message.ID, Attempt: pending.attempt, Delivery: pending.resolved.Delivery,
					SessionID: pending.resolved.attemptSessionID, State: model.DeliveryStatePending,
				}
				return s.settleMessageDelivery(ctx, message, actor, pending, reported, nil, nil)
			}
		}
	}
	return s.completeMessageDelivery(ctx, message, actor, pending, outcome)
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

func (s *server) renewMessageDeliveryClaim(
	ctx context.Context, message model.Message, pending pendingMessageDelivery,
) (pendingMessageDelivery, bool, error) {
	route := messageTarget(message.Target)
	if pending.resolved.attemptSessionID != "" {
		route = "session:" + pending.resolved.attemptSessionID
	}
	renewed := pending
	renewed.resolved = s.resolveMentionTarget(ctx, route, pending.resolved.Delivery, 0)
	return s.holdMessageDeliveryClaim(ctx, message, pending, renewed)
}

func (s *server) holdMessageDeliveryClaim(
	ctx context.Context, message model.Message, pending, next pendingMessageDelivery,
) (pendingMessageDelivery, bool, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return pending, false, err
	}
	defer tx.Rollback(ctx)
	err = tx.QueryRow(ctx, `
		update message_deliveries
		set claimed_at = now(), session_id = coalesce(nullif(session_id, ''), $4)
		where message_id = $1 and attempt = $2 and state = 'pending' and claimed_at = $3
		returning claimed_at, session_id
	`, message.ID, pending.attempt, pending.claimedAt, next.resolved.attemptSessionID,
	).Scan(&next.claimedAt, &next.resolved.attemptSessionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return pending, false, nil
	}
	if err != nil {
		return pending, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return pending, false, err
	}
	return next, true, nil
}

const roleHolderWait = roleholder.KeptRoleWindow

func (s *server) awaitRoleHolder(
	ctx context.Context, message model.Message, pending pendingMessageDelivery,
) (model.MessageDelivery, bool, error) {
	return s.releaseMessageDeliveryClaim(ctx, message, pending, roleHolderWait)
}

func (s *server) releaseMessageDeliveryClaim(
	ctx context.Context, message model.Message, pending pendingMessageDelivery, maxAge time.Duration,
) (model.MessageDelivery, bool, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return model.MessageDelivery{}, false, err
	}
	defer tx.Rollback(ctx)
	waiting, err := scanMessageDelivery(tx.QueryRow(ctx, `
		update message_deliveries set claimed_at = null
		where message_id = $1 and attempt = $2 and state = 'pending' and claimed_at = $3
		  and ($4::float8 = 0 or created_at > now() - make_interval(secs => $4))
		returning `+messageDeliveryColumns,
		message.ID, pending.attempt, pending.claimedAt, maxAge.Seconds(),
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return model.MessageDelivery{}, false, nil
	}
	if err != nil {
		return model.MessageDelivery{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return model.MessageDelivery{}, false, err
	}
	return waiting, true, nil
}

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
	`, message.ID, input.Attempt))
	if err != nil {
		writeError(w, r, apicode.MessageNotFound, "message delivery not found")
		return
	}
	if kept.takes(messageTarget(message.Target), attempt.SessionID, attempt.State, actor.ID) {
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
	if attempt.SessionID != actor.ID && !roleReply.allows(messageTarget(message.Target)) {
		writeError(w, r, apicode.ReplyForbidden, replyForbiddenSession)
		return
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
