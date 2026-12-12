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
	"github.com/sjawhar/envoy/internal/dispatch/failpoint"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/inboxwrite"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/roleholder"
)

// createDeliveryInput is the body of POST /api/v1/messages/{id}/deliveries and of POST
// /api/v2/messages/{id}/deliveries.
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

// retryMessageDelivery opens or resumes a delivery attempt of the targeted message the path's {id}
// names, in mode delivery, for actor, once the route has read its body and resolved who acts: the
// work of POST /api/v1/messages/{id}/deliveries and POST /api/v2/messages/{id}/deliveries. It
// answers 201 the attempt as it settled, or the refusal.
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
	// A send of a deleted message would carry the text the delete withdrew, so there is nothing
	// left to send; every attempt still pending when the delete ran was failed by it.
	if message.DeletedAt != nil {
		s.writeHandlerError(w, r, deletedPostError(refs.ItemMessage))
		return
	}
	// The send outlives the request's connection, keeping its values and dropping its
	// cancellation, as createStoredMessage's does: the attempt is committed before the listener
	// call, a cut connection must not strand it, and one a process death strands the delivery
	// sweep resumes. It carries the urgency of the attempt it resumes, and none on an attempt it
	// opens: a Retry asks for none.
	attempt, err := s.deliverMessage(context.WithoutCancel(r.Context()), message, delivery, actor, nil)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusCreated, attempt)
}

// acceptedAsUserTurn is what an accepted attempt records it became: the session's own user turn.
const acceptedAsUserTurn = "user_turn"

// MessageDeliveryAcceptances are the marks a session can leave on an accepted delivery.
var MessageDeliveryAcceptances = []string{acceptedAsUserTurn}

// acceptFresh is one of the accept's checks, judged by Postgres against the created_at Postgres
// wrote, as model.DeliveryClaimFreeSQL is: the attempt was opened within the last minute.
// claimed_at, because a resume moves claimed_at. So only an attempt a person has just asked for
// can be taken, and one that reached its session as a card - an older plugin, a card fallback of
// the last minute's accept - can never be taken as a turn later.
// Inside that minute the session itself keeps a carded attempt a card, since only it knows that
// frame already reached it (the handled attempts of `@legion/pi-shared/dispatch-user-turn`, kept
// in an Oh My Pi session's transcript and in claude-envoy's `turns/<session id>.json`).
const acceptFresh = `created_at >= now() - interval '1 minute'`

// acceptByAuthor is the check that the person who asked for the attempt (its requested_by) is
// the person who wrote message $1, so a message becomes a session's turn only on its author's own
// Send or Aside, never on another person's retry of it. People are compared case-insensitively,
// as model.CanonicalLogin compares them: an email names one person however it is cased.
const acceptByAuthor = `coalesce(
	lower(requested_by ->> 'id') = (select lower(author ->> 'id') from messages where id = $1),
	false)`

// acceptDirect is the check that the message is the one kind a session takes as a turn, a direct
// message from the Agents page: on no issue, neither a broadcast's copy nor a reply in a
// broadcast's thread, in a thread whose root targets the accepting session ($3). Who wrote it and
// how it was sent are the accept's own checks beside it. "Accepted as a user turn" means nothing
// for any other message, so it is refused rather than let a bearer have the page say one reached
// the conversation. It reads messageThreadCTE's thread of the message ($1); a message's author,
// issue, broadcast, target and parent are written once, at insert.
const acceptDirect = `coalesce((
	select m.issue_key is null and m.broadcast_id is null
	       and root.target = 'session:' || $3::text and root.broadcast_id is null
	from messages m, thread t join messages root on root.id = t.id
	where m.id = $1 and t.in_reply_to is null
), false)`

// acceptedDelivery is the accept route's answer: the attempt it accepted and the body of the
// message as Dispatch stored it.
type acceptedDelivery struct {
	model.MessageDelivery
	Body string `json:"body"`
}

// acceptDeliveryInput leaves the optional timing unparsed so a bad sample does not refuse an
// otherwise valid v1 accept, including requests from clients built before the timing fields.
type acceptDeliveryInput struct {
	Actor                   *model.Actor    `json:"actor"`
	EnvoyStoredAt           json.RawMessage `json:"envoy_stored_at,omitempty"`
	PluginReceiptToAcceptMS json.RawMessage `json:"plugin_receipt_to_accept_ms,omitempty"`
}

// The accept window bounds a useful sample, regardless of the wall clocks of the host and server.
const maxPluginReceiptToAcceptMS = 60_000

// Go's time parser also takes a comma fraction and some out-of-range offsets. Take only the
// RFC3339 shape the relay uses, with a fraction that fits in a Go timestamp without truncation.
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

// acceptDelivery is POST /api/v1/messages/{id}/deliveries/{attempt}/accept: the session an
// attempt went to records that it took the message as its user's own turn, and is answered the
// message's stored body in that attempt's mode. It is one compare-and-set under the message's
// row lock, and it succeeds only for a person's direct message to that session (acceptDirect)
// which that person wrote themselves, sent as a Send or an Aside, and only for the latest attempt
// of one none of whose attempts was accepted before, which the message's own author asked for
// within the last minute and which did not fail; a refusal names the check.
//
// "That person wrote themselves" is two checks, because a person's own credential now reaches the
// send route through an agent: the author is a person (byPerson), and that author carries no act
// (byAgent), the agent an answer, message or review records when one was made for its person. A
// message an agent wrote for the person must never become words the person typed into the
// session, so it is refused here and reaches the session as a card naming the agent instead.
//
// It may land while the attempt is still pending, since a session answers the frame before
// Dispatch settles the send, so it writes neither state nor claimed_at, which the settle is
// scoped to, and appends its own message.accepted rather than a second message.delivery receipt.
// It takes no owner lock: the message it accepts is a direct message (acceptDirect), whose event
// names no owner, and a message on an issue is refused 409 ACCEPT_NOT_DIRECT before any write, so
// no append of this route takes an owner's lock either.
//
// The attempt in the path is a positive number that fits message_deliveries.attempt, an integer
// column (fitsIntegerColumn): any other is an attempt no message has, so it is the 404
// MESSAGE_NOT_FOUND a missing attempt is, answered before any query is made with it.
//
// The actor is a bearer's own claim of its session, as on every session write, so a bearer
// naming another session can spend that session's one acceptance of a fresh attempt: the real
// session is then refused and shows a card, and nothing is injected.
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

// acceptDeliveryAs is the accept's compare-and-set for the attempt the path's {attempt} names of
// the message its {id} names, by the session actor, once the route has read its body and resolved
// who acts: the work of POST /api/v1/messages/{id}/deliveries/{attempt}/accept and PUT
// /api/v2/messages/{id}/deliveries/{attempt}/state {state: accepted}. It answers the accepted
// attempt with the message's stored body, or the refusal naming the check.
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
	// Every attempt is opened, resumed and accepted under this lock, so what the checks below
	// read cannot move before the update. It is FOR NO KEY UPDATE, which serialises it against
	// the claim's, and not FOR UPDATE. A session's reply takes its thread root's row FOR NO KEY
	// UPDATE before its attempt (inboxwrite's Recording.QueueRootLock), so where this message is
	// that root the reply queues behind this lock before it holds anything. Where it is not, the
	// reply takes the attempt row and then, through its insert's foreign key, this row FOR KEY
	// SHARE, which FOR UPDATE would wait for while this transaction waits for the attempt row the
	// reply holds.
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
		// Dispatch told the person this attempt failed, and they may already have sent the message
		// another way; a frame naming it is not the delivery they were shown. A queued attempt is
		// not one of those: the listener took it, and the session accepting it now is the session
		// it was stored for, reading it as it runs again.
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
	// The event, and under it what the attempt's row now holds (graphstore.QueueAttempted), in one
	// batch.
	appended, err := s.appendEventThen(ctx, tx, event, func(b *store.WriteBatch) error {
		graphstore.QueueAttempted(b, actor, graphstore.LatestEvent, graphstore.MessageAttempt(message.ID, number))
		return nil
	})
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

// pendingMessageDelivery is the attempt one targeted send owns: committed as pending under
// the message's lock, carrying the frame, the listener resolution and the urgency it is sent
// with. The urgency is the one the attempt's row recorded (message_deliveries.urgency), so every
// send of one attempt - its first, the delivery sweep's, a person's same-mode Retry - carries the
// same one, and an attempt a Retry opens, which records none, carries none.
type pendingMessageDelivery struct {
	attemptClaim
	resolved ResolvedMention
	urgency  *string
	// connectedOnly is the attempt row's own connected_only, the request's flag: attempt 1's,
	// which createStoredMessage writes from the request that stored the message, and attempt 1's
	// again for every later one (insertMessageDeliveryAttempt). Every send of the attempt asks the
	// listener for a session that is running now when it is set or the send is a model or thinking
	// switch the session runs as its own turn (deliverMessageResuming, isSessionSwitch): a person's
	// own issue-less Send or Aside (not one an agent wrote for them), no broadcast's copy, whose
	// body is one switch line. The listener then refuses a stopped target rather than storing the
	// message for it, and no role is kept for its next holder either (publishForRole): attempt 1's
	// own send, the delivery sweep's resume, a Retry and a mode change alike. No row records the
	// switch rule, which each send judges from the message and the mode it is sent in: a switch an
	// earlier release stored has rows with no flag, which a resume claims as they stand, and the
	// rule's verdict for a Send must not pass to a Use BTW instead, which changes no model. Every
	// other message - an issue message, a broadcast copy, a BTW, a session's message - is queued
	// for a stopped session, and a role-routed one published for the holder of a role no live
	// session holds whose project answers.
	connectedOnly bool
	frame         []byte
	// message is the message this attempt is sent with, carrying the text its row held under the
	// claim's lock (recordPendingMessageDelivery): the body and edited_at an edit moves. The
	// frame is built from it and the send carries its body, so neither carries text an edit or a
	// delete that committed while the claim waited on its lock took away.
	message model.Message
}

// messageDeliveryRoute is what a targeted send resolves against the listener: the session a
// resumable pending attempt is already pointed at, or the message's own target when there is no
// such attempt or it was stranded before anything was resolved. A resumed attempt keeps its
// recipient - it is the attempt the listener has already deduplicated under its idempotency key,
// so re-pointing it at whoever holds the message's role now would deliver one attempt number to
// two sessions and leave the first unable to answer the frame it was sent. The attempt read is
// the one a bound sender (resumeAttempt > 0) owns, and otherwise the lowest pending one, which is
// the one an unbound send resumes. This runs with nothing held, before the resolution;
// recordPendingMessageDelivery re-reads the attempt under the message's lock and redoes the pair
// when the row it locked names a different recipient.
//
// A send bound to resumeAttempt routes by that attempt alone, whoever holds it, as its claim
// judges its recipient: routed by the oldest pending attempt instead - one a later retry overtook,
// pinned to the session that held the message's role then - it would never match its own attempt,
// and an owed attempt would be refused its send on every pass of the delivery sweep.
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

// recordPendingMessageDelivery is the claim transaction of a targeted delivery: it locks the
// message, settles which attempt this send owns and commits it as pending, all before the
// listener send, so the send holds no pooled connection. The locked rows re-verify the
// recipient the resolution was taken for: the attempt's own for a resumed attempt, the
// message's target for a new one.
//
// The idempotency key is scoped to the message and the mode, so resuming a stranded attempt
// under a DIFFERENT mode would publish a second frame under one attempt number: the row would
// name one mode while the agent had been sent two. A mode change therefore settles the stranded
// attempt rather than resuming it, and opens an attempt of its own pinned to the session that
// attempt named - the recipient the resolution was taken for, whatever the message's target
// says now.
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
	// The issue is locked before the message row and the attempt rows, the order every other
	// message transaction takes them in, so the two halves of a delivery cannot deadlock
	// against each other. It is also the receipt owner a supersede below appends against. A
	// closed issue still takes a delivery, so the lock refuses nothing.
	if message.IssueKey != nil {
		if _, err := s.lockIssue(ctx, tx, *message.IssueKey); err != nil {
			return pendingMessageDelivery{}, err
		}
	}
	// FOR NO KEY UPDATE, as the accept's is: a session's reply whose thread root is this message
	// takes this row FOR NO KEY UPDATE before its attempt (inboxwrite's Recording.QueueRootLock)
	// and so queues behind this lock; one whose root is another message takes an attempt row and
	// then this row FOR KEY SHARE through its insert's foreign key, and FOR UPDATE would wait for
	// that while this transaction waits below for the attempt row the reply holds. A message of an
	// issue has its text read here too, under the issue's owner lock every writer of it holds
	// (lockedMessageForCorrection), so the frame and the send carry the body as the lock's
	// previous holder left it, not as the caller read it before the lock. A message with no issue,
	// a direct message or a broadcast's copy, takes no edit and no delete (NOT_AN_ISSUE_MESSAGE),
	// so the body the caller read is the body it has, and its row gives the target alone.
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
	// An unbound send is a Retry (retryMessageDelivery), which resumes or opens an attempt of the
	// message, so it is this row that decides whether any text is left to send: a delete that
	// committed while the Retry waited on the lock refuses it here, where the route's own check
	// read the message before the lock. A bound sender takes its own attempt and no other, which
	// that delete has already settled (queueDeletedPostSettlement), so it finds the attempt no
	// longer pending below and sends nothing; one bound to the first attempt of a message that has
	// none opens nothing for a deleted message either (below).
	if resumeAttempt == 0 && deleted {
		return pendingMessageDelivery{}, deletedPostError(refs.ItemMessage)
	}
	pending := pendingMessageDelivery{resolved: resolved}
	if resumeAttempt > 0 {
		// A bound sender takes its own attempt or nothing. The row must still be pending, still
		// in the mode this send resolved for, and free (nobody else inside the claim lease) -
		// anything else means this send is not the one that owes the frame. Its recipient is the
		// one the resolution must have been taken for: the session a pinned row names, which a
		// different resolution means another sender's; or, for a row written before anything was
		// resolved (a direct message's attempt 1, which createStoredMessage opens in the
		// transaction that stores the message), the message's own target, which a different
		// resolution means a stale one.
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
			// A deleted message opens no first attempt. Its delete settled each attempt it had
			// pending and wrote none for a message that had none, so there is no attempt of it to
			// open, settled or not: an attempt opened failed here would be one the delete never
			// ended, with a receipt the delete never appended. The sender is told, as a bound
			// sender whose attempt was settled is, that it has nothing to send.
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
		// An unpinned row takes the session this resolution found, as the unbound resume below
		// pins one, so the row names the session its frame is going to and that session can
		// answer it. What the row then holds is stated in the same batch as the claim, so the
		// claim costs one round trip (claimAttempt).
		pending.attempt = bound.Attempt
		if err := claimAttempt(ctx, tx, message.ID, &pending, `
			update message_deliveries
			set session_id = coalesce(nullif(session_id, ''), $3), claimed_at = now()
			where message_id = $1 and attempt = $2 and state = 'pending'
			returning claimed_at, session_id
		`, message.ID, pending.attempt, resolved.attemptSessionID); err != nil {
			return pendingMessageDelivery{}, err
		}
		if err := finishPendingMessageDelivery(ctx, tx, s, message, replyThread, &pending); err != nil {
			return pendingMessageDelivery{}, err
		}
		return pending, nil
	}
	// The pending attempt this send would resume, if there is one, and the number an attempt this
	// send opens would take, with the transaction's now() its node is made at, are read in one
	// statement, so the claim's xid window, which the message row's lock opens, holds no read of the
	// number of its own (insertMessageDeliveryAttempt). The number rides here and not on the lock: a
	// lock statement that waited for an earlier holder reads under a snapshot taken before that
	// holder committed, so it would miss the attempt that holder opened. This statement starts once
	// the lock is held, so it sees every attempt an earlier holder opened, and no other is opened
	// until this transaction ends. The row comes back with no attempt pending too: its pending
	// columns are then zero and lapsed is false.
	var stranded model.MessageDelivery
	var strandedUrgency *string
	var lapsed bool
	var nextAttempt int
	var at time.Time
	err = tx.QueryRow(ctx, `
		select coalesce(pending.attempt, 0), coalesce(pending.delivery, ''), coalesce(pending.session_id, ''),
		       pending.urgency, coalesce(pending.connected_only, false), coalesce(pending.free, false),
		       highest.attempt + 1, now()
		from (select coalesce(max(attempt), 0) as attempt from message_deliveries where message_id = $1) highest
		left join (
			select attempt, delivery, session_id, urgency, `+model.ConnectedOnlySQL+` as connected_only,
			       `+model.DeliveryClaimFreeSQL+` as free
			from message_deliveries
			where message_id = $1 and state = 'pending'
			order by attempt
			limit 1
			for update
		) pending on true
	`, message.ID).Scan(
		&stranded.Attempt, &stranded.Delivery, &stranded.SessionID, &strandedUrgency, &pending.connectedOnly, &lapsed,
		&nextAttempt, &at,
	)
	var superseded *model.Event
	switch {
	case err != nil:
		return pendingMessageDelivery{}, err
	case lapsed:
		// Nobody holds this attempt, or whoever claimed it never came back. It keeps the
		// recipient its row names; only an attempt stranded before anything was resolved,
		// whose row names none, goes to the message's target. Either way the resolution has
		// to have been taken for that recipient.
		recipient := target
		if stranded.SessionID != "" {
			recipient = "session:" + stranded.SessionID
		}
		if recipient != resolved.Target {
			return pendingMessageDelivery{}, errStaleResolution
		}
		if stranded.SessionID != "" && stranded.Delivery != resolved.Delivery {
			// A different mode: this send may not ride on that attempt's key. Settle it,
			// append the receipt its row now owes - the dashboard's attempt history is built
			// from receipts alone, so a row settled without one never reads failed there -
			// and open an attempt of this send's own, pinned to the same session.
			stranded.MessageID, stranded.State = message.ID, "failed"
			failure := supersededByModeChangeText
			stranded.Error = &failure
			// claimed_at moves with the settle, exactly as the resume branch below moves it:
			// it is how a sender still holding the old claim learns the row is no longer its
			// own. Without it, a sender that returns after its lease lapsed still reads
			// `mine`, and if the agent answered the frame it already held it would append a
			// SECOND message.delivery receipt for this attempt.
			if err := tx.QueryRow(ctx, `
				update message_deliveries set state = 'failed', error = $3, claimed_at = now()
				where message_id = $1 and attempt = $2 and state = 'pending'
				returning attempt
			`, message.ID, stranded.Attempt, failure).Scan(&stranded.Attempt); err != nil {
				return pendingMessageDelivery{}, err
			}
			receipt, err := s.appendEventThen(ctx, tx, messageDeliveryReceipt(message, actor, stranded, resolved.title), func(b *store.WriteBatch) error {
				graphstore.QueueAttempted(b, actor, graphstore.LatestEvent, graphstore.MessageAttempt(message.ID, stranded.Attempt))
				return nil
			})
			if err != nil {
				return pendingMessageDelivery{}, err
			}
			superseded = &receipt
			// The settle above updates the stranded row and adds none, so the number read with
			// it is still the next one.
			if err := s.insertMessageDeliveryAttempt(ctx, tx, message, actor, resolved, nextAttempt, at, &pending); err != nil {
				return pendingMessageDelivery{}, err
			}
			break
		}
		// The same mode: resume it under its original number, and so its original
		// idempotency key, whose repeat of a send that did land is recognised and dropped
		// (DELIVERY_DUPLICATE_WINDOW_MS in packages/contracts), and with the urgency it
		// recorded, as the delivery sweep would send it. An attempt that already names
		// a session keeps it; one stranded before anything was resolved takes the recipient
		// this resolution found, so the row names the session its frame is going to either
		// way and that session can answer it.
		pending.attempt, pending.urgency = stranded.Attempt, strandedUrgency
		if err := claimAttempt(ctx, tx, message.ID, &pending, `
			update message_deliveries
			set delivery = $3, session_id = coalesce(nullif(session_id, ''), $4), claimed_at = now()
			where message_id = $1 and attempt = $2
			returning claimed_at, session_id
		`, message.ID, pending.attempt, resolved.Delivery, resolved.attemptSessionID); err != nil {
			return pendingMessageDelivery{}, err
		}
	default:
		// No attempt is pending, or a live sender holds the one that is, so this send opens an
		// attempt of its own rather than two senders driving the same one. The message row is
		// locked, so the highest attempt cannot move between reading it with the pending attempt
		// above and inserting beside it.
		if target != resolved.Target {
			return pendingMessageDelivery{}, errStaleResolution
		}
		if err := s.insertMessageDeliveryAttempt(ctx, tx, message, actor, resolved, nextAttempt, at, &pending); err != nil {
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

// openFirstMessageDeliveryAttempt is a bound sender's claim when its attempt is not a pending row:
// bound to the first attempt of a message that has none, it opens that attempt, and otherwise the
// attempt was settled or superseded and it is errAttemptNotPending. Two senders bind to a message's
// first attempt before it exists - a repeat of a keyed send that found the message committed with
// no attempt (sendHeldMessageOn) and the delivery sweep's resume of that keyed send, both of them
// recoveries for a message an earlier release stored - and the message's
// lock, which tx holds, makes whichever claims first open the attempt; the other then finds it
// taken and sends nothing. No request's connected_only was recorded for a message that reaches
// here, so the attempt it opens records none, and its send asks for a session running now only
// when it is a switch the session runs as its own turn (deliverMessageResuming, isSessionSwitch).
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
	// The check reads the transaction's now() beside it, which the attempt's node is made at: a
	// message with no attempt, under the lock tx holds, gets none but the one this opens, attempt 1.
	var attempted bool
	var at time.Time
	if err := tx.QueryRow(ctx,
		`select exists (select 1 from message_deliveries where message_id = $1), now()`, message.ID,
	).Scan(&attempted, &at); err != nil {
		return pendingMessageDelivery{}, err
	}
	if attempted {
		return pendingMessageDelivery{}, errAttemptNotPending
	}
	if target != resolved.Target {
		return pendingMessageDelivery{}, errStaleResolution
	}
	pending := pendingMessageDelivery{resolved: resolved}
	if err := s.insertMessageDeliveryAttempt(ctx, tx, message, actor, resolved, 1, at, &pending); err != nil {
		return pendingMessageDelivery{}, err
	}
	if err := finishPendingMessageDelivery(ctx, tx, s, message, replyThread, &pending); err != nil {
		return pendingMessageDelivery{}, err
	}
	return pending, nil
}

// claimAttempt runs claim, the statement that claims pending's attempt of messageID, an update
// returning the claim's time and the session it names, and the statement of what the row then
// holds after it, in one batch: a claim opens no event, so the facts are the delivery machinery's,
// at the sentinel (graphstore.QueueAttempted, graphstore.AttemptWriter).
func claimAttempt(ctx context.Context, tx pgx.Tx, messageID string, pending *pendingMessageDelivery, claim string, args ...any) error {
	return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		b.Queue("", claim, args...).QueryRow(func(row pgx.Row) error {
			return row.Scan(&pending.claimedAt, &pending.resolved.attemptSessionID)
		})
		// This repeat depends on the resolved session and claim time just written. The claim
		// commits before listener I/O, so neither opening nor later settlement can replace it.
		graphstore.QueueAttempted(b, graphstore.AttemptWriter, graphstore.NoEvent, graphstore.MessageAttempt(messageID, pending.attempt))
		return nil
	})
}

// finishPendingMessageDelivery builds the frame the claimed attempt will be sent with and commits
// the claim transaction. Both claim paths end here, so a bound sender's frame says exactly what an
// ordinary one's does. Whichever statement claimed the attempt - a resume that pinned it, or the
// insert that opened it - stated what its row holds in its own batch (claimAttempt,
// insertMessageDeliveryAttempt). message is the message as the claim read it under its lock,
// which the attempt's send carries too (pendingMessageDelivery.message).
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
		// A retry sends the stored message, so the block it answers is read as its write named
		// it, for the frame's message and the preview its thread carries. The frame is sent where
		// every reader of the conversation reads it, so the block is read as everyReader.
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
		// A delivery frame replays the message to one session; the reference changes belong to
		// the appended event, which the stream already carried.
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

// supersededByModeChangeText is what a stranded attempt records when a retry in another mode
// takes over: that mode is a different idempotency key, so the new send is genuinely a second
// delivery, and this attempt's own fate was never learned.
const supersededByModeChangeText = "superseded by a retry in another mode; it may already have been delivered"

// insertMessageDeliveryAttempt opens attempt number attempt, of this send's own, under the
// recipient the resolution was taken for, recording requestedBy - the actor this send carries - as
// who asked for it. The message row is locked by the caller, so the highest attempt cannot move
// between its caller's read of it and the insert beside it: attempt is that read's next number,
// and at the transaction's now() read beside it, because the attempt's node is addressed by the
// number and goes in before the row that names it (graphstore.AttemptOpened). The caller reads
// both in a statement its claim makes anyway - the read of the pending attempt it would resume
// (recordPendingMessageDelivery), or the check that the message has no attempt, which makes this
// attempt 1 (openFirstMessageDeliveryAttempt) - so the claim's xid window holds no read of its
// own for them. The node, the row and what the row holds go in one batch.
//
// connected_only is attempt 1's, never this send's request's: the request that stored the message
// is the only one that says whether it asks for a session running now (createStoredMessage), so a
// Retry or a mode change of a message that asked it asks it again, and the listener stores nothing
// for a stopped session. The switch rule is no row's (pendingMessageDelivery.connectedOnly): each
// send judges it in its own mode (deliverMessageResuming, isSessionSwitch), so a Retry or a Use
// Aside instead of a switch whose request asked nothing is refused for a stopped session and a
// Use BTW instead of it is queued, whether this release wrote its attempt 1, an earlier release
// wrote it with no column to write, or it has none and this opens it
// (openFirstMessageDeliveryAttempt).
func (s *server) insertMessageDeliveryAttempt(
	ctx context.Context, tx pgx.Tx, message model.Message, requestedBy model.Actor, resolved ResolvedMention,
	attempt int, at time.Time, pending *pendingMessageDelivery,
) error {
	requester, err := json.Marshal(requestedBy)
	if err != nil {
		return err
	}
	pending.attempt = attempt
	// A send's claim opens the attempt and records no event of its own, so the node and what the
	// row holds are the delivery machinery's, at the sentinel (graphstore.AttemptWriter).
	key := graphstore.MessageAttempt(message.ID, attempt)
	nodeKind, nodeAddress, opened := graphstore.AttemptOpened(key, graphstore.AttemptWriter, at)
	return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		graphstore.QueueNodes(b, opened)
		b.Queue("", `
			insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at,
			                                requested_by, connected_only, node_kind, node_address)
			values (
				$1, $2, $3, $4, 'pending', now(), $5,
				(select connected_only from message_deliveries where message_id = $1 order by attempt limit 1),
				$6, $7
			)
			returning claimed_at, `+model.ConnectedOnlySQL+`
		`, message.ID, attempt, resolved.Delivery, resolved.attemptSessionID, requester, nodeKind, nodeAddress,
		).QueryRow(func(row pgx.Row) error { return row.Scan(&pending.claimedAt, &pending.connectedOnly) })
		graphstore.QueueCaused(b, opened, graphstore.NoEvent)
		graphstore.QueueAttempted(b, graphstore.AttemptWriter, graphstore.NoEvent, key)
		return nil
	})
}

// messageDeliveryReceipt is the message.delivery receipt an attempt row owes, read off that
// row: which attempt of which message went where, how it ended, and under which mode. Two
// fields the row does not carry come from either side of it - the target is the message's own,
// the conversation every attempt of it belongs to, and title is what the listener resolution
// called the session, empty where the session itself appends the receipt. Every producer of a
// message.delivery event builds it here.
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

// completeMessageDelivery is the settle transaction of a targeted delivery: it records what the
// send did and appends the message.delivery receipt, holding no listener call. The attempt's
// session is written back with the outcome, which changes it only for a send the listener refused
// to a redirected session and for a publish for a role's holder whose answer names the session it
// reached (deliverMessageResuming). A send that reported the copy the listener kept for a role
// queued settles failed instead when the outbox has read the listener's notice that the copy
// ended before this settle (settleDeliveryAttempt, keptDeliveryExpired), so the attempt ends
// settled whichever came first.
func (s *server) completeMessageDelivery(
	ctx context.Context,
	message model.Message,
	actor model.Actor,
	pending pendingMessageDelivery,
	outcome sendOutcome,
) (model.MessageDelivery, error) {
	state, failure := deliveryOutcome(outcome.failure, outcome.queued)
	// The attempt as this send reported it, the row it is about to write.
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
		// The session this attempt reached, in the transaction that records that it did and
		// under the receipt that records it (graphstore.QueueReached): an attempt the listener
		// took, sent or queued (model.DeliveryTaken), is a delivery and its session is a node
		// from this moment, a pending or failed one reached nobody and writes nothing. Then what
		// the settle made of the attempt, under the same receipt, as the receipt's actor writes it
		// (graphstore.QueueAttempted).
		func(b *store.WriteBatch, settled model.MessageDelivery) error {
			if err := graphstore.QueueReached(b, settled.State, settled.SessionID, actor, settled.CreatedAt, graphstore.LatestEvent); err != nil {
				return err
			}
			// This repeat depends on the listener's outcome and the fenced settlement row,
			// which did not exist when opening or claiming committed.
			graphstore.QueueAttempted(b, actor, graphstore.LatestEvent, graphstore.MessageAttempt(message.ID, settled.Attempt))
			return nil
		},
	)
}

// settleMessageDelivery reads the actual attempt if settle is nil or did not write the row.
// It then appends only the receipt still owed for a reply under this sender's claim.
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

// deliverMessage records one delivery attempt of a targeted message and sends it to the
// resolved session: the listener resolution first with nothing held, the attempt committed as
// pending, the send, then the outcome. replyThread is what the delivery frame says about the
// thread the message joins; a caller that has not derived it passes nil and it is read from
// the stored parent.
func (s *server) deliverMessage(
	ctx context.Context,
	message model.Message,
	delivery string,
	actor model.Actor,
	replyThread *messageReplyThread,
) (model.MessageDelivery, error) {
	return s.deliverMessageResuming(ctx, message, delivery, actor, replyThread, 0)
}

// errAttemptNotPending reports that the attempt a bound sender owns is no longer its to send:
// something else settled it, superseded it, or is sending it right now, or it is the first
// attempt of a message deleted before it had one (recordPendingMessageDelivery). Only a bound
// sender (resumeAttempt > 0) can see it, and its caller drops the send rather than opening
// another attempt - a second attempt here is a second frame on the wire.
var errAttemptNotPending = errors.New("delivery attempt is no longer pending")

// deliverMessageResuming is deliverMessage bound to one attempt. resumeAttempt > 0 sends that
// attempt and nothing else: it never opens a second attempt beside it and never supersedes it,
// answering errAttemptNotPending instead. Every sender whose attempt exists before it starts sends
// that way: a direct message's own request (createStoredMessage opens attempt 1 in the
// transaction that stores the message), a broadcast's workers, and the delivery sweep
// (delivery_sweep.go). A human who changes the mode from the agent card in the meantime settles
// the attempt and sends their own, and a bound sender that then opened an attempt of its own
// would put a second frame on the session's subject. Bound to attempt 1 of a message that has no
// attempt yet - only a message an earlier release stored before it opened one, since
// createStoredMessage writes attempt 1 in the transaction that stores the message - it opens that
// attempt (openFirstMessageDeliveryAttempt): a repeat of a keyed send that finds its message
// committed with no attempt does, and only the first of the two to claim sends.
//
// Bound or not, a send that meets a listener take-over tries again under the attempt it claimed
// (takeoverRetry.retry, renewMessageDeliveryClaim) and settles only with the last try's outcome.
// A last try that found no live session for the session the attempt names - the registry read's
// answer or the send's own 404, so neither the listener's registry nor its known-session store
// holds that session - is queued by Dispatch itself on that session's own subject
// (queueForUnknownSession) while this sender still holds the attempt, so every sender of a
// targeted message queues it alike: the request, a keyed repeat, a broadcast's copy, a Retry and
// the delivery sweep. The queued copy is a send too, so the sender re-checks its claim
// immediately before it (holdMessageDeliveryClaim), as it does before every try. A publish cut
// off by the exit deadline leaves the pinned attempt pending for the sweep. A last try the
// listener refused for a role no session holds live, keeping nothing (sendOutcome.roleNotKept),
// leaves the attempt pending and unclaimed for the delivery sweep to send again
// (awaitRoleHolder) while it opened less than roleHolderWait ago, and is answered as it stands,
// pending; past that wait it settles with the listener's reason as any refusal does.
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
	// The message as the claim read it under its lock, so the send, any queued copy and the
	// settle carry the text the frame does.
	message = pending.message
	// The key is scoped to the message and the mode, stable across every attempt of that pair,
	// so a retry of a send that already landed repeats its dedupe key and is recognised as the
	// repeat it is (DELIVERY_DUPLICATE_WINDOW_MS in packages/contracts says by what). The
	// listener scopes it further by recipient, which is what lets a role's new holder still be
	// reached.
	key := message.ID + ":" + pending.resolved.Delivery
	// A model or thinking switch the session runs as its own turn asks for a session running now
	// on every send of it, whatever its row holds, judged in the mode this attempt is sent in
	// (isSessionSwitch, pendingMessageDelivery.connectedOnly).
	connectedOnly := pending.connectedOnly || isSessionSwitch(message, pending.resolved.Delivery)
	// A direct message is written to the session it names and invites its answer; nothing about
	// one says a reply is unwanted. A copy Dispatch queues for its session says the same.
	wanted := contracts.ExpectsReplyOptional
	takeover := s.newTakeoverRetry()
	var outcome sendOutcome
	// held is whether this sender still holds the attempt's claim when its tries end. A renew that
	// found the attempt answered or taken meanwhile ends them holding nothing, and then nothing is
	// queued: the settle below reads what the row holds now.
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
	// The listener refused the redirected session, or only stored the send for it with no daemon
	// taking it (state stopped), or this connected-only send met a role it would be kept for, which
	// no such send is, so the attempt records the session and title the listener's own answer gave:
	// none for a role, the requested id for a session. An attempt pinned to a session earlier is
	// one whose message targets that session, which that answer names too.
	if refused := outcome.refused; refused != nil {
		pending.resolved.attemptSessionID, pending.resolved.title = refused.attemptSessionID, refused.title
	}
	// The publish for a role's holder reached the session the listener's answer names - the role's
	// stopped agent whose daemon it handed the message to, or a live holder - so the attempt
	// records that session, whose reply answers it, under the title Dispatch's own read gives it.
	if outcome.reached != "" {
		pending.resolved.attemptSessionID, pending.resolved.title = outcome.reached, s.storedSessionTitle(ctx, outcome.reached)
	}
	// The listener's own answer is then the attempt's, so a session neither of the listener's
	// stores holds is queued by Dispatch itself all the same.
	if held && s.mayQueueForUnknownSession(message, pending, connectedOnly, outcome.failure) {
		// The last try was a listener call with nothing held, and a delete that committed during it
		// settled the attempt and moved its claim (queueDeletedPostSettlement); a copy published
		// now would store the deleted body for the session to read when it registers again. So the
		// claim is re-checked first, in a statement scoped to it, as every try's renew is, and a
		// claim no longer this sender's publishes nothing: the settle below reads the row as it
		// stands and appends whatever receipt that row still owes.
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
				// The row changed while the publish was in flight. Read it under the receipt's
				// owner lock, without attempting to settle it using the publish result.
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

// storedSessionTitle is what Dispatch's own session-title read names sessionID by
// (delivery.ResolveSessionTitles): the newest title the session stamped, "" where it stamped
// none. It names, on its attempt's receipt (messageDeliveryReceipt), the session a role publish
// reached (sendOutcome.reached), which the listener's answer names by its id alone. A read that
// fails is logged and names no title: the publish reached the session, and the attempt records
// it all the same.
func (s *server) storedSessionTitle(ctx context.Context, sessionID string) string {
	titles, err := delivery.ResolveSessionTitles(ctx, s.deps.Store.Pool, []string{sessionID})
	if err != nil {
		slog.Warn("dispatch: read the title of the session a role publish reached; its attempt names none",
			"session", sessionID, "error", err)
		return ""
	}
	return titles[sessionID]
}

// renewMessageDeliveryClaim prepares one more try of an attempt this sender holds, after a try a
// listener take-over failed: it resolves again only the recipient the attempt names - the session
// its row is pinned to, or, for a row still unpinned, the message's own target, which is written
// once - and renews the claim on that resolution (holdMessageDeliveryClaim). It answers the
// attempt as the next try sends and settles it, and held = false, with pending unchanged, when
// the claim is no longer this sender's.
func (s *server) renewMessageDeliveryClaim(
	ctx context.Context, message model.Message, pending pendingMessageDelivery,
) (pendingMessageDelivery, bool, error) {
	route := messageTarget(message.Target)
	if pending.resolved.attemptSessionID != "" {
		route = "session:" + pending.resolved.attemptSessionID
	}
	renewed := pending
	// Unbounded, as the message's own resolution above is: only a comment's creation bounds its
	// lookups at mentionLookupTimeout, because it answers without them. A read cut short here
	// would leave the attempt unanswered with no resolve error, and this sender settles it.
	renewed.resolved = s.resolveMentionTarget(ctx, route, pending.resolved.Delivery, 0)
	return s.holdMessageDeliveryClaim(ctx, message, pending, renewed)
}

// holdMessageDeliveryClaim renews the claim pending holds on its attempt, pinning a row still
// unpinned to the session next resolved to, in one statement scoped to the claim held, as every
// settle statement is, in a transaction of its own, as every write a keyed request makes is
// (markRequestKeyCommitted). It answers next with the claim it renewed and the session the row is
// pinned to, and held = false, with pending unchanged, when the claim is no longer this sender's:
// the attempt was answered, taken or settled by its post's delete meanwhile, and the settle that
// follows reads which. A sender about to queue its message passes pending as next: the row is
// pinned already, and the statement only re-checks and renews the claim.
func (s *server) holdMessageDeliveryClaim(
	ctx context.Context, message model.Message, pending, next pendingMessageDelivery,
) (pendingMessageDelivery, bool, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return pending, false, err
	}
	defer tx.Rollback(ctx)
	// The renewal and what the row then holds, in one batch (claimAttempt).
	err = claimAttempt(ctx, tx, message.ID, &next, `
		update message_deliveries
		set claimed_at = now(), session_id = coalesce(nullif(session_id, ''), $4)
		where message_id = $1 and attempt = $2 and state = 'pending' and claimed_at = $3
		returning claimed_at, session_id
	`, message.ID, pending.attempt, pending.claimedAt, next.resolved.attemptSessionID)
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

// roleHolderWait bounds retries after a refused send to a role with no live holder. It uses
// the same hour as a kept role copy, from the attempt's creation rather than a stream write.
const roleHolderWait = roleholder.KeptRoleWindow

// awaitRoleHolder keeps an attempt pending whose last try the listener refused because the role
// the message is for has no live holder and no Legion daemon took it, and the send named no source
// session, so nothing was kept (dispatchenvoy.ErrRoleNotKept, sendOutcome.roleNotKept). The
// listener raised the role's wake report with that answer, and a released pod that the wake brings
// back claims the role again; the delivery sweep then sends the attempt again
// (owedMessageAttempt), about once a minute, the maintenance loop's interval
// (MaintenanceSweepInterval), and its send reaches the new holder through the listener's kept lane
// as any send whose role moved does. One statement, scoped to the claim this sender holds, gives
// that claim up, so the sweep and a person's Retry both find the attempt free to send at once, and
// does so only while the attempt opened less than roleHolderWait ago, by Postgres's clock as every
// delivery predicate reads it. It answers the attempt as it now stands and ok; and ok = false when
// the wait has passed or the claim is no longer this sender's, so the caller settles the attempt
// with the listener's reason, or reads what settled it.
func (s *server) awaitRoleHolder(
	ctx context.Context, message model.Message, pending pendingMessageDelivery,
) (model.MessageDelivery, bool, error) {
	return s.releaseMessageDeliveryClaim(ctx, message, pending, roleHolderWait)
}

// releaseMessageDeliveryClaim gives up only the claim this sender holds on a pending attempt, and
// states what the row then holds in the same batch, at the sentinel (graphstore.QueueAttempted,
// graphstore.AttemptWriter), as claimAttempt states the claim: the attempt node's claimed_at is
// retracted in the write that clears the row's. maxAge bounds the role-holder wait; zero leaves
// age to the sweep's own predicate. If the claim or age no longer matches, it returns
// released=false and no error, and its transaction commits nothing.
func (s *server) releaseMessageDeliveryClaim(
	ctx context.Context, message model.Message, pending pendingMessageDelivery, maxAge time.Duration,
) (model.MessageDelivery, bool, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return model.MessageDelivery{}, false, err
	}
	defer tx.Rollback(ctx)
	var waiting model.MessageDelivery
	err = store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		b.Queue("", `
			update message_deliveries set claimed_at = null
			where message_id = $1 and attempt = $2 and state = 'pending' and claimed_at = $3
			  and ($4::float8 = 0 or created_at > now() - make_interval(secs => $4))
			returning `+messageDeliveryColumns,
			message.ID, pending.attempt, pending.claimedAt, maxAge.Seconds(),
		).QueryRow(func(row pgx.Row) error {
			var err error
			waiting, err = scanMessageDelivery(row)
			return err
		})
		graphstore.QueueAttempted(b, graphstore.AttemptWriter, graphstore.NoEvent, graphstore.MessageAttempt(message.ID, pending.attempt))
		return nil
	})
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

// messageReplyInput is the body of POST /api/v1/messages/{id}/reply and of POST
// /api/v2/messages/{id}/replies.
type messageReplyInput struct {
	Actor   *model.Actor `json:"actor"`
	Attempt int          `json:"attempt" required:"true"`
	Body    *string      `json:"body"`
	Error   *string      `json:"error"`
	// CommandOutcome is optional terminal metadata from the original session of an accepted
	// direct command Send or Aside. A notice that the command is still running leaves it out.
	CommandOutcome *model.SessionAnswerCommandOutcome `json:"command_outcome,omitempty" enum:"ran,refused,not_sent" description:"Terminal outcome reported by the original session of an accepted direct command Send or Aside. Omit while the command is still running."`
	// InReplyToBlock is the id of the block of message {id} the reply answers ("b2"), and Quote
	// and Occurrence the words of that block the reply quotes, as createMessageInput's.
	InReplyToBlock *string `json:"in_reply_to_block"`
	Quote          *string `json:"quote"`
	Occurrence     *int    `json:"occurrence"`
}

// messageReplyPlan is everything a session's reply to a message delivery is decided on, read
// and planned before the route takes its first row lock (replyRowPlan), with the body that
// reply carries and the block of its parent it names.
//
// One plan serves both rows the route can insert - the reply to the attempt, and a follow-up
// posted under a reply the session already made (replyAfterAnswer) - because at most one of
// them is written and both carry this body, in this conversation's issue.
type messageReplyPlan struct {
	replyRowPlan
	// block is the block of the answered message the reply names, nil when it names none; a
	// follow-up names none, so one plan serves both rows.
	block *namedBlock
	// body is the reply row's, which its index and its references were planned for.
	body string
	// parent is the message the plan was made for, which a first reply answers; stored is the
	// reply's node and the facts its row states under parent (planMessageNode), and recording its
	// record in its thread (inboxwrite.PlanRecord). A follow-up answers that first reply instead,
	// in the same thread and issue, so insertSessionReply plans the two again under it.
	parent    string
	stored    messageStoreWrite
	recording inboxwrite.Recording
}

// planMessageReply plans one session reply above every row lock the route takes but one: the
// block the reply names, with the words of it the reply quotes (quote, occurrence), and the index
// its message owes, the reply's node, its own index and references, and last its record in its
// thread, whose plan takes the thread's root first where the message is on no issue
// (inboxwrite.PlanRecord), for an id and a created_at reserved here. Nothing it plans is written
// here.
//
// The reply row is not inserted yet, so the document its `#id`s resolve against is handed over,
// named by the fields that row will hold (planPendingItem, refs.PendingSource), as
// createStoredMessage hands it over for a row it has only queued, and so is the reply's node,
// out of which its blocks are stated (refs.WrittenItem). The named block is addressed here for the
// same reason: the read that gives a stored reply its block would find no row yet. A direct
// message writes no mention, so its blocks hold none and it moves nothing. who is the session
// replying, which a block it may not see is refused to.
func (s *server) planMessageReply(
	ctx context.Context, tx pgx.Tx, who model.Actor, message model.Message, body string, inReplyToBlock, quote *string, occurrence *int,
) (messageReplyPlan, error) {
	plan := messageReplyPlan{body: body, parent: message.ID}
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
	// The reply's node, in its message's issue's project or between its thread's parties, then its
	// own index and references, then its record in its thread, which reaches each person its text
	// newly mentions (planSessionReplyRecord).
	var err error
	if plan.stored, err = planSessionReplyNode(ctx, tx, plan, message, who); err != nil {
		return plan, err
	}
	plan.changes, plan.write, plan.indexed, err = s.planPendingItem(
		ctx, tx, who, refs.ItemMessage, plan.id, plan.body, refs.PendingSource{IssueKey: message.IssueKey},
		refs.WrittenItem(plan.stored.node), plan.createdAt, message.IssueKey != nil,
	)
	if err != nil {
		return plan, err
	}
	plan.recording, err = planSessionReplyRecord(ctx, tx, plan, plan.stored, message, who)
	return plan, err
}

// planSessionReplyNode plans, for the session reply plan holds under parent, the reply's node and
// the facts its row states (planMessageNode), naming the block the plan names.
func planSessionReplyNode(ctx context.Context, tx pgx.Tx, plan messageReplyPlan, parent model.Message, who model.Actor) (messageStoreWrite, error) {
	return planMessageNode(ctx, tx, graphstore.MessageRow{
		ID: plan.id, IssueKey: deref(parent.IssueKey), InReplyTo: parent.ID,
		RepliesToBlock: deref(plan.block.nodeID()), Target: deref(parent.Target),
	}, who, plan.createdAt, nil)
}

// planSessionReplyRecord plans the record in its thread (inboxwrite.PlanRecord) of the session
// reply plan holds under parent, whose node and facts are stored: it reaches the person who started
// a direct conversation the reply joins (inboxwrite.Write.Starter) and each person the reply's text
// newly mentions, as its index states them (plan.indexed, inboxwrite.Write.ReachesMentioned). A reply
// whose row names no node is recorded as the trigger bodies would have recorded it: its thread's
// rows moved and left to the backfill, its root's Agent dismissals cleared, and no tuple of its
// own (inboxwrite.Write.Unstored).
func planSessionReplyRecord(
	ctx context.Context, tx pgx.Tx, plan messageReplyPlan, stored messageStoreWrite, parent model.Message, who model.Actor,
) (inboxwrite.Recording, error) {
	inbox := stored.inbox(model.Message{ID: plan.id, IssueKey: parent.IssueKey, InReplyTo: &parent.ID, CreatedAt: plan.createdAt}, who).ReachesMentioned(plan.indexed)
	inbox.Starter = stored.starter
	return inboxwrite.PlanRecord(ctx, tx, inbox)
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

// answerMessageDelivery is the targeted session's answer to one delivery attempt of the message
// the path's {id} names - a reply's body, or the error the session met - once the route has read
// its body and its follow_up: the work of POST /api/v1/messages/{id}/reply and POST
// /api/v2/messages/{id}/replies, whose caller has already shown a bearer credential. followUpErr
// is the refusal of a follow_up that is neither true nor false, which /api/v1 reads off the raw
// query and answers after the body's own checks, as it always has; /api/v2's decoder refuses such
// a value before the handler runs, so it passes nil. It answers the reply, an answered attempt's
// stored reply, the failed attempt, or the refusal.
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
		// A reply is stored as a message of its own, so it takes the message route's bound.
		if err := blockBoundError(itemblocks.Check("body", *input.Body)); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	// The error the session met is stored on its attempt with line feeds alone (pmdoc.LineFeeds),
	// as every text a write stores is.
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
	// A reply to a definition's side question names the definition's id: it is the asking
	// session's answer, kept with the definition, and no message (definitions.go). Only /api/v1's
	// route reaches here with such an id: /api/v2's reads the message its path names first
	// (requireMessageV2), and a definition's id names none.
	if s.answerDefinitionFrame(w, r, actor, input) {
		return
	}
	// The message's target and the session its attempt names are read before the transaction,
	// so a reply from a session the attempt does not name asks the listener, with nothing held,
	// whether that session holds the role now, for a message sent for a route to a role, or
	// replaced the attempt's session, for one sent to a session (lookUpRoleHolderReply). A read
	// that finds nothing asks nothing: the transaction below answers that message or attempt as it
	// always has. A read that fails is the route's 500. An attempt past
	// message_deliveries.attempt's range names no delivery, so no read is made with it: the bound
	// below (fitsIntegerColumn) answers it, where it always has.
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

	// A reply to an attempt Dispatch kept for a role is taken from the session holding that role
	// now, which only the listener can say, so it is read here with nothing held, before the
	// transaction opens (keptMessageReplier).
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
	// The first read is for the issue key alone. A delete committing behind it leaves the row
	// it holds stale, so the issue is locked first - the order createStoredMessage takes
	// (messages.go) - and the row this route judges and answers from is the one read again
	// under that lock. A message with no issue takes no owner lock: a delete refuses one
	// (NOT_AN_ISSUE_MESSAGE), so its deleted_at is never set, and its thread's root, which orders
	// the writers of a thread on no issue as an issue's owner lock orders an issue's, is taken
	// where the reply is planned, before the reply reads who takes part in the thread
	// (planMessageReply, inboxwrite.PlanRecord).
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
	// A reply adds text under the post, which a deleted one no longer holds. The session keeps
	// its attempt: a reply it cannot post is this refusal, not a lost delivery.
	if message.DeletedAt != nil {
		s.writeHandlerError(w, r, deletedPostError(refs.ItemMessage))
		return
	}
	// This reply - its own body, and the block it names - is read and planned here, before the
	// first statement that takes a row lock, so no document work runs while the transaction holds a
	// transaction id (INFRA-636): the plan's own last statement, a reply on no issue's lock of its
	// thread's root, comes after every read of the body (planMessageReply). The refusal the
	// planning earns is raised in the branch that answers with it, where it was raised; the index
	// it finds the parent owes is written there too, under the parent's lock, which is taken below:
	// the order refs.IndexItemIfOwed states, and the one queueReplyParentMessageLock queues for a
	// route with a write phase.
	var plan messageReplyPlan
	if input.Body != nil {
		if plan, err = s.planMessageReply(r.Context(), tx, actor, message, *input.Body, input.InReplyToBlock, input.Quote, input.Occurrence); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		// The thread's root before every other row this reply takes, `for no key update`: the
		// reply's clear of its root's Agent dismissals moves message_direct_roots.agent_dismissed_at,
		// so the root is the first row of the thread a writer of it holds (inboxwrite.Recording.QueueRootLock,
		// the lock order written on api/inbox_read.go's markInboxReadThreads). A reply on no issue
		// took the root already, as its plan walked to it, and this queues nothing. A follow-up is
		// planned again under the first reply, in the same thread, so its root is this one.
		if err := store.RunWrite(r.Context(), tx, func(b *store.WriteBatch) error {
			plan.recording.QueueRootLock(b)
			return nil
		}); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	if input.InReplyToBlock != nil {
		// Before the attempt row, as the accept route takes them: issue, message, attempt.
		if err := lockReplyParentMessage(r.Context(), tx, message.ID); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	// The attempt is a number message_deliveries keeps in an integer column, so one past that
	// column (fitsIntegerColumn) is a delivery no message has, answered as the read below answers
	// one, before any query is made with it.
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
		// The role's holder answers the attempt kept for its role: the attempt is pinned to it,
		// guarded on still naming no session, so every later reply of this attempt passes the
		// check below as its own. A later live holder of the role passes it too, by the
		// role-holder rule every attempt sent for a role takes (roleHolderReply).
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
	// The session the attempt names answers it, and so does the session that holds the role the
	// message went to now, while it is live, and a session that replaced the one the attempt
	// names: a different session that took the role, or that replaced the session, is handed what
	// that session had not read (lookUpRoleHolderReply).
	if attempt.SessionID != actor.ID && !roleReply.allows(messageTarget(message.Target)) {
		writeError(w, r, apicode.ReplyForbidden, replyForbiddenSession)
		return
	}
	// Acceptance proves the message was the person's own direct message to this session.
	// Unlike the reply itself, its command outcome cannot come from a replacement session.
	if input.CommandOutcome != nil && (!model.IsCommandLine(message.Body) || attempt.AcceptedAt == nil || attempt.SessionID != actor.ID) {
		writeError(w, r, apicode.ReplyForbidden, "command_outcome requires the original session of an accepted direct command Send or Aside")
		return
	}
	// Each outcome is a response, its status, and the event it appended, if any; they share one
	// commit, publish and write.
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
		// A message handed back as it is stored reads the block it answers as every read does.
		// It is a database read, and loadMessage beside it is in this window whatever this read
		// does, so it stays on the transaction, where replyComment's own replay hydrates too.
		if posted == nil {
			if err := hydrateMessageReplyBlocks(r.Context(), tx, actor, &read.Message); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			// The hydration wrote the block into the row the shape stands in front of, so the
			// shape is taken again over it (display_trees.go).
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
		// The receipt, and under it what the attempt's row now holds (graphstore.QueueAttempted).
		receipt, err := s.appendEventThen(r.Context(), tx, messageDeliveryReceipt(message, actor, updated, ""), func(b *store.WriteBatch) error {
			graphstore.QueueAttempted(b, actor, graphstore.LatestEvent, graphstore.MessageAttempt(message.ID, updated.Attempt))
			return nil
		})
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
		// The session answered, so the message reached it whatever the attempt recorded: a failed
		// attempt (a stale receipt, an error the session itself reported) reads as sent and answered.
		// So the session that attempt names is a node of the store from this write on, as a
		// settle's is, written in the same batch as the attempt's update. The answer states that
		// node alone and no delivered_to out of the message's node (queueAnsweredDelivery, which is
		// handed no item): the store records a message attempt's delivery on the attempt's node,
		// which the attempt's statement below states once its row reads sent. Then the attempt,
		// sent and answered by the reply, whose node insertSessionReply wrote, is stated under the
		// message.answered event insertSessionReply appended for the reply
		// (graphstore.QueueAttempted).
		if err := store.RunWrite(r.Context(), tx, func(b *store.WriteBatch) error {
			b.Queue("", `
				update message_deliveries set reply_id = $3, state = 'sent', error = null
				where message_id = $1 and attempt = $2
			`, message.ID, input.Attempt, reply.ID)
			if err := queueAnsweredDelivery(b, answeredDelivery{
				session: attempt.SessionID, was: attempt.State,
			}, actor, answered.CreatedAt, answered.ID); err != nil {
				return err
			}
			graphstore.QueueAttempted(b, actor, answered.ID, graphstore.MessageAttempt(message.ID, input.Attempt))
			return nil
		}); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		response, events, status = replyRead{shapedMessage: newShapedMessage(reply, wantsDisplayTrees(r))}, append(events, answered), http.StatusCreated
	}
	// Only a newly written reply or failed receipt can settle a command, never a duplicate.
	// The attempt lock above serializes the first outcome with all other replies. now() is
	// the transaction time used by both the reply and the receipt in the historical read.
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

// keptMessageReplier is who may answer attempt of a targeted message when that attempt is one
// Dispatch kept for a role (keptRoleAttempt), and nobody otherwise. It reads the attempt through
// the pool and then the listener, before the reply's transaction opens; the transaction judges the
// row again under its lock (keptRoleReplier.takes). An attempt past message_deliveries.attempt's
// range names no delivery and is read for nobody, as the role-holder read above it skips one
// (fitsIntegerColumn): the transaction answers it not found.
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

// replyAfterAnswer is the reply route on an attempt the session already answered with answer.
// post is this call asking to post the plan's body under that answer: the request carried a
// body and named ?follow_up=true. Without it every call is a retry of that answer and posts
// nothing: the host's automatic BTW answer is sent that way, so a frame the session is handed
// twice can never post a second answer, and an error report after an answer is a retry too. A
// follow-up whose text the session already posted in this conversation (its first reply, or an
// earlier follow-up) is a resend and posts nothing; any other is posted under the first reply,
// and its event is returned. A follow-up under an answer the session has deleted is refused, as
// a reply to any other deleted post is. A posted follow-up is the plan's row: the route planned
// one reply for this body above its locks, and at most one of the two branches writes it
// (messageReplyPlan).
func (s *server) replyAfterAnswer(
	ctx context.Context, tx pgx.Tx, answer model.Message, actor model.Actor, post bool,
	plan messageReplyPlan, trees bool,
) (replyRead, *model.Event, error) {
	if !post {
		return replyRead{shapedMessage: newShapedMessage(answer, trees), Duplicate: true}, nil, nil
	}
	// The answer is the session's own post, which it may have deleted since it wrote it: a
	// follow-up adds text under it, and a deleted post takes none, which is the refusal the
	// message replied to takes above. A retry above this line posts nothing, so it stands and
	// hands back the answer as every other read of a deleted post gives it, with no body.
	//
	// The answer was read under its issue's lock (answerMessageDelivery), so no delete commits behind
	// it; an answer in a conversation with no issue is never deleted at all.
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

// replyRead is what the reply route answers with a message: the message, and `duplicate` when
// the route posted nothing and handed back one the conversation already holds (an answered
// attempt's stored reply, or a follow-up whose text the session already posted). A caller cannot
// otherwise tell a resend from a send, since both carry the message it asked for.
type replyRead struct {
	shapedMessage
	Duplicate bool `json:"duplicate,omitempty"`
}

// followUpRequested reads the reply route's `?follow_up=`: `true` is the session asking to post
// more in a conversation whose attempt it already answered, `false` or absent is not, and any
// other value is refused rather than read as a retry. It is a query parameter rather than a body
// field because the route decodes its body strictly, so a Dispatch that predates follow-ups
// would refuse a body naming it, where it ignores the parameter and answers with its stored
// reply, which the tool already reports as "already answered".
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

// insertSessionReply writes a session's reply to parent in parent's conversation - its issue,
// or none, and its target - with the reply's references and its message.answered event. A reply
// naming a block of parent stores it and previews that block's text in place of the parent's.
//
// plan carries the row: its id and created_at, written explicitly because its index and its
// references were planned for them before this insert ran, the body, the block it names with the
// words of it the reply quotes (replyQuote), the step that writes its index, the write of its node
// and its record in its thread (planMessageReply). A follow-up names no block, and its thread and
// issue are the first reply's, so the plan's index serves both rows the route can insert; its
// node's facts and its record name the message it answers, so a follow-up plans those two again
// under the first reply (planSessionReplyNode, planSessionReplyRecord). Nothing of the body and
// nothing of the reply's own row is read here.
func (s *server) insertSessionReply(
	ctx context.Context, tx pgx.Tx, parent model.Message, actor model.Actor, plan messageReplyPlan,
) (model.Message, model.Event, error) {
	author, err := json.Marshal(actor)
	if err != nil {
		return model.Message{}, model.Event{}, err
	}
	stored, recording := plan.stored, plan.recording
	if parent.ID != plan.parent {
		if stored, err = planSessionReplyNode(ctx, tx, plan, parent, actor); err != nil {
			return model.Message{}, model.Event{}, err
		}
		if recording, err = planSessionReplyRecord(ctx, tx, plan, stored, parent, actor); err != nil {
			return model.Message{}, model.Event{}, err
		}
	}
	indexed := graphstore.PlanInboxItem(plan.indexed, stored.nodes, stored.facts)
	// The reply's node goes in before its row, in the parent's issue's project or between its
	// thread's parties, under the message it answers, in one batch with the row, which names the
	// node in its insert; what that write states waits for the message.answered event below. The
	// failure point between the two is decided here and queued between them
	// (failpoint.DirectReply). The reply's blocks, the mentions each holds and its own references
	// were planned above the route's locks; their statements follow the row in the same batch,
	// where the index of a reply this route wrote has always run, right after its row.
	fails := failpoint.Planned(ctx, failpoint.DirectReply)
	nodeKind, nodeAddress := stored.rowNode()
	quote, occurrence := replyQuote(plan.replyBlock)
	var reply model.Message
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		graphstore.QueueNodes(b, indexed)
		failpoint.Queue(b, fails)
		// kept for one release: user-threads-triggers
		b.Queue("", `
			insert into message_nodes (message_id, node_kind, node_address, threads_recorded)
			values ($1, $2, $3, true)
		`, plan.id, nodeKind, nodeAddress)
		b.Queue("", `
			insert into messages (id, issue_key, author, body, target, in_reply_to, replies_to_block, replies_to_quote, replies_to_occurrence, created_at)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
			returning `+messageColumns+`
		`, plan.id, parent.IssueKey, author, plan.body, parent.Target, parent.ID, plan.block.nodeID(), quote, occurrence, plan.createdAt,
		).QueryRow(func(row pgx.Row) error {
			var err error
			reply, err = scanMessage(row)
			return err
		})
		return plan.write(b)
	}); err != nil {
		return model.Message{}, model.Event{}, err
	}
	// The block was read above the route's locks, where this row did not exist yet, so the
	// reply carries it from the plan rather than reading it back (createStoredMessage).
	reply.ReplyBlock = plan.replyBlock
	replyParent := messageReplyParentOf(parent)
	if plan.block != nil {
		replyParent.ReplyBody = messageReplyPreview(plan.block.excerpt)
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
	// The event, and in the batch that appends it the stamp of the reply's references, what its
	// node write and its index stated, who wrote it and its record in its thread. The session
	// takes no row of its own, so the event names exactly the rows already there. A reply under a
	// direct conversation reaches the person who started it (R2's direct-conversation arm): the
	// record appends that delivered_to beside the participants' own, whether or not that person's
	// participation still stands, and user_threads_message, which returns on a message on no
	// issue, never did. Who wrote it is stated before any write of the session the answered
	// attempt names (queueAnsweredDelivery), which is the order that write is held to, and the
	// clear trigger passes a reply that holds threads_recorded (migration 20261116160001), so the
	// record also ends every Agent dismissal of its root - a reply whose row names no node too, by
	// its record's thread pass alone (inboxwrite.Write.Unstored).
	event, err := s.appendEventThen(ctx, tx, messageEvent(reply, "message.answered", actor, payload), func(b *store.WriteBatch) error {
		if reply.IssueKey != nil {
			refs.QueueStamp(b, graphstore.KindMessage, reply.ID)
		}
		graphstore.QueueCaused(b, indexed, graphstore.LatestEvent)
		if stored.projected {
			if err := graphstore.QueueAuthored(b, graphstore.KindMessage, reply.ID, actor, reply.CreatedAt, graphstore.LatestEvent); err != nil {
				return err
			}
		}
		return recording.Queue(b, graphstore.LatestEvent)
	})
	if err != nil {
		return model.Message{}, model.Event{}, err
	}
	return reply, event, nil
}

// messageDeliveryColumns is the message_deliveries select list scanMessageDelivery reads, in
// scan order.
const messageDeliveryColumns = `message_id::text, attempt, delivery, session_id, envelope_id, duplicate, state, error, reply_id::text, created_at, requested_by, accepted_at, accepted_as, withdrawn_at`

// scanMessageDelivery decodes one messageDeliveryColumns row; extra receives any columns
// selected after them.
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

// messageDeliveriesQuery is every delivery attempt of the messages $1 names (uuid[]), each
// message's in attempt order, one row per attempt (scanMessageDelivery). GET /api/v1/me/inbox
// splices it into its one statement over the messages of its page.
const messageDeliveriesQuery = `
		select ` + messageDeliveryColumns + `
		from message_deliveries where message_id = any($1::uuid[]) order by message_id, attempt
	`

// loadMessageDeliveries reads every delivery attempt of the given messages in one query, keyed
// by message id and ordered by attempt within each; a message with no attempts maps to an empty
// (never nil) slice.
func (s *server) loadMessageDeliveries(ctx context.Context, q queryer, messageIDs []string) (map[string][]model.MessageDelivery, error) {
	deliveries := make(map[string][]model.MessageDelivery, len(messageIDs))
	for _, id := range messageIDs {
		deliveries[id] = []model.MessageDelivery{}
	}
	if len(messageIDs) == 0 {
		return deliveries, nil
	}
	rows, err := q.Query(ctx, messageDeliveriesQuery, messageIDs)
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

// hydrateWrittenMessage sets message.Deliveries to every attempt of the message, as GET
// /api/v1/messages/{id} and GET /api/v2/messages/{id} list them (hydrateMessageThreads), for the
// answer of a write of it. A correction (editMessageAs, deleteMessageAs) passes its own
// transaction as q, in its read phase, before its write phase runs, so a read that fails ends the
// request with nothing written; the
// delete sets the attempts its settle leaves in the answer itself. The other callers pass the
// pool after the write committed, so a read that fails there fails the answer of a write that
// stands: a keyed repeat's answer (recoveredMessage, freshMessage), and the answer of a targeted
// message whose attempt 1 another sender took (createStoredMessage's errAttemptNotPending).
func (s *server) hydrateWrittenMessage(ctx context.Context, q queryer, message *model.Message) error {
	deliveries, err := s.loadMessageDeliveries(ctx, q, []string{message.ID})
	if err != nil {
		return err
	}
	message.Deliveries = deliveries[message.ID]
	return nil
}
