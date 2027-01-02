package conversations

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/posts"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/roleholder"
)

type createDeliveryInput struct {
	Delivery string       `json:"delivery" required:"true"`
	Actor    *model.Actor `json:"actor"`
}

func (s *Server) createDelivery(w http.ResponseWriter, r *http.Request) {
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

func (s *Server) retryMessageDelivery(w http.ResponseWriter, r *http.Request, actor model.Actor, delivery string) {
	if !listenerwire.IsDeliveryMode(delivery) {
		core.WriteError(w, r, apicode.MessageInput, "delivery must be one of btw, aside, steer")
		return
	}
	message, err := conversationkit.Of(s.Server).LoadMessage(r.Context(), s.Deps.Store.Pool, "", r.PathValue("id"))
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
	withheld, err := core.AttemptsWithheld(r.Context(), s.Deps.Store.Pool, message.ID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var attempt model.MessageDelivery
	var committed retriedIntent
	if err := s.recordPendingMessageDelivery(r.Context(), message, actor, delivery,
		func(ctx context.Context, tx pgx.Tx, pending PendingMessageDelivery, superseded *model.MessageDelivery) error {
			var err error
			attempt, committed, err = s.commitMessageRetryIntent(ctx, tx, message, pending, superseded)
			return err
		},
	); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	awaited := intentsOfRetry(committed)
	if withheld {
		core.WithholdWriteRecipients(r.Context())
		awaited = nil
		if attempt, err = conversationkit.LoadReadersAttempt(r.Context(), s.Deps.Store.Pool, message.ID, 1); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	conversationkit.Of(s.Server).AwaitRelayOutcome(r.Context(), committed.write, awaited, func(ctx context.Context) (bool, error) {
		settled, err := conversationkit.LoadReadersAttempt(ctx, s.Deps.Store.Pool, message.ID, attempt.Attempt)
		if err != nil {
			return false, err
		}
		attempt = settled
		return settled.State != model.DeliveryStatePending, nil
	})
	routing.WriteJSON(w, http.StatusCreated, attempt)
}

func (s *Server) commitMessageRetryIntent(
	ctx context.Context, tx pgx.Tx, message model.Message, pending PendingMessageDelivery, superseded *model.MessageDelivery,
) (model.MessageDelivery, retriedIntent, error) {
	target := conversationkit.MessageTarget(message.Target)
	postKind, reason := messageIntentPostKind(message), model.IntentReasonDirect
	if postKind == model.IntentPostBroadcast {
		reason = model.IntentReasonBroadcast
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
	attempt, err := conversationkit.LoadMessageDeliveryAttempt(ctx, tx, message.ID, pending.attempt)
	if err != nil {
		return model.MessageDelivery{}, retriedIntent{}, err
	}
	dedupeID, eventID, eventSeq, err := messageRetryProvenance(ctx, tx, message, attempt.Delivery)
	if err != nil {
		return model.MessageDelivery{}, retriedIntent{}, err
	}
	committed, err := s.commitRetryIntent(ctx, tx, conversationkit.DeliveryIntentInsert{
		PostKind:      postKind,
		PostID:        message.ID,
		Target:        target,
		Attempt:       attempt.Attempt,
		EventOwner:    conversationkit.MessageEventOwnerKey(message, target),
		Addressee:     conversationkit.IntentAddressee(target),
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
			from delivery_intents where post_kind = 'message' and post_id = $1 and attempt = 1
				and (starts_with(dedupe_id, $2) or starts_with(dedupe_id, $3))`,
			message.ID, legionkit.TaskFixFindingIntentPrefix, core.CheckDefectNoticeKeyPrefix).Scan(&key, &event, &seq)
		if !errors.Is(err, pgx.ErrNoRows) {
			return key, event, seq, err
		}
	}
	event, seq, err := loadMessageFirstEvent(ctx, tx, message.ID)
	return model.MessageIdempotencyKey(message.ID, delivery), event, seq, err
}

const AcceptedAsUserTurn = "user_turn"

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

type AcceptDeliveryInput struct {
	Actor                   *model.Actor    `json:"actor"`
	EnvoyStoredAt           json.RawMessage `json:"envoy_stored_at,omitempty"`
	PluginReceiptToAcceptMS json.RawMessage `json:"plugin_receipt_to_accept_ms,omitempty"`
	FirstHandling           string          `json:"first_handling,omitempty"`
}

const MaxPluginReceiptToAcceptMS = 60_000

var envoyStoreTimeRFC3339 = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,9})?(Z|[+-]([01][0-9]|2[0-3]):[0-5][0-9])$`)

func acceptTimingOf(envoyStoredAt, pluginReceiptToAcceptMS json.RawMessage) (time.Time, float64) {
	if len(envoyStoredAt) == 0 || len(pluginReceiptToAcceptMS) == 0 {
		return time.Time{}, 0
	}
	var stamp string
	if json.Unmarshal(envoyStoredAt, &stamp) != nil || !envoyStoreTimeRFC3339.MatchString(stamp) {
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
	elapsedMs, err := strconv.ParseFloat(string(pluginReceiptToAcceptMS), 64)
	if err != nil || !(elapsedMs >= 0 && elapsedMs <= MaxPluginReceiptToAcceptMS) {
		return time.Time{}, 0
	}
	return storedAt, elapsedMs
}

func (s *Server) acceptDelivery(w http.ResponseWriter, r *http.Request) {
	var input AcceptDeliveryInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	actor, ok := s.RequireActor(w, r, input.Actor)
	if !ok {
		return
	}
	storedAt, elapsedMs := acceptTimingOf(input.EnvoyStoredAt, input.PluginReceiptToAcceptMS)
	s.acceptDeliveryAs(w, r, actor, storedAt, elapsedMs, acceptReceipt{token: input.FirstHandling}, nil)
}

func messageIntentNamesSession(ctx context.Context, q core.Queryer, message model.Message, attempt int, session string) (bool, error) {
	target := conversationkit.MessageTarget(message.Target)
	if named, ok := strings.CutPrefix(target, "session:"); !ok || named != session {
		return false, nil
	}
	var named bool
	err := q.QueryRow(ctx, `
		select exists (
			select 1 from delivery_intents
			where post_kind in ($1, 'comment') and post_id = $2 and target = $3
			  and attempt = $4 and addressee = $5
		)
	`, messageIntentPostKind(message), message.ID, target, attempt, session).Scan(&named)
	return named, err
}

func messageIntentPostKind(message model.Message) string {
	if message.BroadcastID != nil {
		return model.IntentPostBroadcast
	}
	return model.IntentPostMessage
}

func PendingIntentNamesSession(ctx context.Context, q core.Queryer, message model.Message, attempt model.MessageDelivery, number int, session string) (bool, error) {
	if attempt.SessionID != "" || attempt.State != model.DeliveryStatePending {
		return false, nil
	}
	return messageIntentNamesSession(ctx, q, message, number, session)
}

// DirectSendReceiptWait is how long the accept of a direct Send older than a minute waits for the
// listener's records of it, where the session does not say how long it waits for the answer
// (receiptEnd). It is exported because a test whose server runs on a held clock moves that clock
// past the wait to make an accept find no record.
const DirectSendReceiptWait = 750 * time.Millisecond

const receiptAnswerMargin = time.Second

const acceptWaitDescription = "The header Prefer: wait=N says that the session still waits N whole seconds for the answer. " +
	"Dispatch then waits for that record until one second before that time ends, counted from the request's arrival, " +
	"and accepts nothing by the record after it. "

func receiptEnd(r *http.Request) (end time.Time, said bool) {
	arrived, known := accesslog.Arrived(r.Context())
	if !known {
		return time.Time{}, false
	}
	for _, value := range r.Header.Values("Prefer") {
		for _, preference := range strings.Split(value, ",") {
			name, seconds, _ := strings.Cut(strings.TrimSpace(preference), "=")
			if !strings.EqualFold(strings.TrimSpace(name), "wait") {
				continue
			}
			wait, err := strconv.ParseUint(strings.TrimSpace(seconds), 10, 31)
			if err != nil {
				return time.Time{}, false
			}
			return arrived.Add(min(time.Duration(wait)*time.Second, contracts.UserTurnAcceptLongest) - receiptAnswerMargin), true
		}
	}
	return time.Time{}, false
}

type directSendReceiptReader interface {
	DirectSendReceivedAt(context.Context, string, string, int, string, string) (time.Time, string, error)
}

type acceptReceipt struct {
	saved      bool
	token      string
	receivedAt time.Time
	eventID    string
	acceptBy   time.Time
}

type repeatedAcceptAnswer func(w http.ResponseWriter, r *http.Request, tx pgx.Tx, message model.Message, number int)

func (s *Server) acceptDeliveryAs(w http.ResponseWriter, r *http.Request, actor model.Actor, storedAt time.Time, elapsedMs float64, receipt acceptReceipt, repeated repeatedAcceptAnswer) {
	number, err := strconv.Atoi(r.PathValue("attempt"))
	if err != nil || number < 1 || !core.FitsIntegerColumn(number) {
		core.WriteError(w, r, apicode.MessageNotFound, "message delivery not found")
		return
	}
	ctx := r.Context()
	message, err := conversationkit.Of(s.Server).LoadMessage(ctx, s.Deps.Store.Pool, "", r.PathValue("id"))
	if errors.Is(err, pgx.ErrNoRows) {
		s.RefuseMissingMessage(w, r, s.Deps.Store.Pool, conversationkit.ErrMessageMissing)
		return
	}
	if err != nil {
		if core.Unaddressed(err) {
			s.WriteHandlerError(w, r, conversationkit.ErrMessageMissing)
			return
		}
		s.WriteHandlerError(w, r, err)
		return
	}
	s.acceptDeliveryLocked(w, r, actor, message, number, storedAt, elapsedMs, receipt, repeated)
}

func (s *Server) acceptDeliveryLocked(w http.ResponseWriter, r *http.Request, actor model.Actor, message model.Message, number int, storedAt time.Time, elapsedMs float64, receipt acceptReceipt, repeated repeatedAcceptAnswer) {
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
	ownsAttempt := AttemptIsFor(sessionID, actor.ID)
	if sessionID == "" && state == model.DeliveryStatePending {
		ownsAttempt, err = messageIntentNamesSession(ctx, tx, message, number, actor.ID)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	switch {
	case !ownsAttempt:
		shown, err := showsAttempt(ctx, tx, message.ID, number)
		switch {
		case err != nil:
			s.WriteHandlerError(w, r, err)
		case !shown:
			core.WriteError(w, r, apicode.MessageNotFound, "message delivery not found")
		default:
			core.WriteError(w, r, apicode.AcceptForbidden, "session may accept only its own delivery")
		}
		return
	case repeated != nil && taken != nil && *taken == number:
		repeated(w, r, tx, message, number)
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
	fresh = fresh || receipt.saved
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
			end, said := receiptEnd(r)
			var proofCtx context.Context
			var cancel context.CancelFunc
			if said {
				proofCtx, cancel = s.Clock().WithDeadline(ctx, end)
			} else {
				proofCtx, cancel = s.Clock().WithTimeout(ctx, DirectSendReceiptWait)
			}
			at, eventID, err := reader.DirectSendReceivedAt(proofCtx, actor.ID, message.ID, number, claim.Logical, receipt.token)
			cancel()
			if err != nil || at.IsZero() || eventID == "" {
				stale()
				return
			}
			s.acceptDeliveryLocked(w, r, actor, message, number, storedAt, elapsedMs, acceptReceipt{receivedAt: at, eventID: eventID, acceptBy: end}, repeated)
			return
		}
		if envelopeID != nil && *envelopeID != receipt.eventID ||
			!receipt.acceptBy.IsZero() && !s.Clock().Now().Before(receipt.acceptBy) {
			stale()
			return
		}
	}
	var receivedAt *time.Time
	if !fresh {
		receivedAt = &receipt.receivedAt
	}
	accepted, err := conversationkit.ScanMessageDelivery(tx.QueryRow(ctx, `
		update message_deliveries set accepted_at = now(), accepted_as = $3, session_id = $4
		where message_id = $1 and attempt = $2
		  and ($5::timestamptz is null or $5::timestamptz between clock_timestamp() - interval '1 minute' and clock_timestamp())
		returning `+conversationkit.MessageDeliveryColumns,
		message.ID, number, AcceptedAsUserTurn, actor.ID, receivedAt,
	))
	if !fresh && errors.Is(err, pgx.ErrNoRows) {
		core.WriteError(w, r, apicode.AcceptStale, fmt.Sprintf("attempt %d was requested more than a minute ago", number))
		return
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	event := conversationkit.MessageEvent(message, model.MessageAccepted, actor, model.MessageAcceptedEventPayload{
		MessageID: message.ID, Attempt: number, SessionID: actor.ID,
		AcceptedAs: AcceptedAsUserTurn, Target: conversationkit.MessageTarget(message.Target),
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
	committed := s.Deps.Events.CommitReturned()
	accesslog.NoteDeliveryAccept(ctx, message.ID, storedAt, elapsedMs)
	if s.DeliveryAcceptLatency != nil && accepted.AcceptedAt != nil && !receipt.saved {
		if elapsed := accepted.AcceptedAt.Sub(accepted.CreatedAt); elapsed >= 0 {
			s.DeliveryAcceptLatency.Observe(elapsed.Seconds())
		}
	}
	s.PublishAt(ctx, committed, appended)
	routing.WriteJSON(w, http.StatusOK, AcceptedDelivery{MessageDelivery: accepted, Body: message.Body})
}

func lockDeliveredMessage(ctx context.Context, tx pgx.Tx, id string) error {
	return store.ExecLockWait(ctx, tx, `select 1 from messages where id = $1 for no key update`, id)
}

func lockWithdrawnMessages(ctx context.Context, tx pgx.Tx, ids []string) error {
	return store.ExecLockWait(ctx, tx, `select id from messages where id = any($1::uuid[]) order by id for no key update`, ids)
}

type PendingMessageDelivery struct {
	AttemptClaim  `dispatch:"private"`
	resolved      ResolvedMention
	urgency       *string
	connectedOnly bool
	frame         []byte
	project       string
	message       model.Message
	anyPrivate    bool
	protected     access.ProtectedProjects

	publicationNumber *int
}

func (s *Server) recordPendingMessageDelivery(
	ctx context.Context,
	message model.Message,
	actor model.Actor,
	delivery string,
	retry func(ctx context.Context, tx pgx.Tx, pending PendingMessageDelivery, superseded *model.MessageDelivery) error,
) error {
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
		if message.IssueKey != nil {
			_, err = s.LockIssue(ctx, tx, *message.IssueKey)
		}
		return err
	})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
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
	var pending PendingMessageDelivery
	var stranded model.MessageDelivery
	var strandedUrgency *string
	var lapsed, untried bool
	err = tx.QueryRow(ctx, `
		select attempt, delivery, session_id, coalesce(holder_epoch, 0), urgency, `+model.ConnectedOnlySQL+`, `+model.DeliveryClaimFreeSQL+`,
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
		&stranded.Attempt, &stranded.Delivery, &stranded.SessionID, &resolved.holderEpoch, &strandedUrgency, &pending.connectedOnly, &lapsed, &untried,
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
			failure := sessionanswers.MessageReplacedError(untried)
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
	s *core.Server,
	message model.Message,
	pending *PendingMessageDelivery,
) error {
	if err := core.HydrateMessageReplyBlocksForServer(ctx, tx, &message); err != nil {
		return err
	}
	thread, err := loadMessageReplyThread(ctx, tx, message)
	if err != nil {
		return err
	}
	written := message
	if message.IssueKey != nil && message.EditedAt != nil {
		written.Author, err = editor(ctx, tx, message.Author, model.MessageEdited.Type(), "issue_key", *message.IssueKey, message.ID, *message.EditedAt)
		if err != nil {
			return err
		}
	}
	frame, err := json.Marshal(model.DeliveryFrame{
		Event: conversationkit.MessageEvent(
			written, model.MessageCreated, written.Author, thread.Payload(written, model.ReferenceChanges{}),
		),
		Delivery: model.FrameDelivery{Attempt: pending.attempt, Mode: pending.resolved.Delivery},
	})
	if err != nil {
		return fmt.Errorf("encode target delivery frame: %w", err)
	}
	if message.IssueKey != nil {
		pending.project, _ = contracts.IssueProject(*message.IssueKey)
	}
	pending.frame, pending.message = frame, message
	return tx.Commit(ctx)
}

func (s *Server) insertMessageDeliveryAttempt(
	ctx context.Context, tx pgx.Tx, message model.Message, requestedBy model.Actor, resolved ResolvedMention,
	pending *PendingMessageDelivery,
) error {
	requester, err := json.Marshal(requestedBy)
	if err != nil {
		return err
	}
	return tx.QueryRow(ctx, `
		with next as (
			select coalesce(max(attempt), 0) + 1 as attempt from message_deliveries where message_id = $1
		), ended as (
			select attempt, coalesce(publication_number, 1) + 1 + coalesce(payload_left_out, false)::int as unused
			from message_deliveries where message_id = $1 and delivery = $2 and role_send_ended
			order by attempt desc limit 1
		)
		insert into message_deliveries (message_id, attempt, delivery, session_id, holder_epoch, state, claimed_at,
		                                requested_by, connected_only, publication_number)
		select
			$1, next.attempt, $2, $3, nullif($5::bigint, 0), 'pending', now(), $4,
			(select connected_only from message_deliveries where message_id = $1 order by attempt limit 1),
			case when true then coalesce((case when true then next.attempt end), (
				select publication_number from message_deliveries
				where message_id = $1 and delivery = $2 and attempt > ended.attempt
				order by attempt limit 1
			), greatest(next.attempt, ended.unused)) end
		from next left join ended on true
		returning attempt, claimed_at, `+model.ConnectedOnlySQL+`
	`, message.ID, resolved.Delivery, resolved.attemptSessionID, requester, resolved.holderEpoch,
	).Scan(&pending.attempt, &pending.claimedAt, &pending.connectedOnly)
}

func messageDeliveryReceipt(
	message model.Message, actor model.Actor, attempt model.MessageDelivery, title string,
) model.Event {
	return conversationkit.MessageEvent(message, model.MessageDeliveryEvent, actor,
		model.MessageDeliveryEventPayload{
			MessageID: attempt.MessageID, Attempt: attempt.Attempt, Delivery: attempt.Delivery,
			SessionID: attempt.SessionID, Target: conversationkit.MessageTarget(message.Target), Title: title,
			State: attempt.State, Duplicate: attempt.Duplicate, Error: receiptError(attempt.Error),
		})
}

func (s *Server) storedSessionTitle(ctx context.Context, sessionID string) string {
	titles, err := delivery.ResolveSessionTitles(ctx, s.Deps.Store.Pool, []string{sessionID})
	if err != nil {
		slog.Warn("dispatch: read the stored title of a delivery's session; its delivery line names none",
			"session", sessionID, "error", err)
		return ""
	}
	return titles[sessionID]
}

const roleHolderWait = roleholder.KeptRoleWindow

type MessageReplyInput struct {
	posts.MessageReply
	Actor *model.Actor `json:"actor"`
}

type messageReplyPlan struct {
	replyRowPlan
	block *conversationkit.NamedBlock
	body  string
	node  graphstore.Uncaused
}

func (s *Server) planMessageReply(
	ctx context.Context, tx pgx.Tx, who model.Actor, message model.Message, body string, inReplyToBlock, quote *string, occurrence *int,
) (messageReplyPlan, error) {
	plan := messageReplyPlan{body: body}
	if message.DeletedAt != nil {
		return plan, nil
	}
	if inReplyToBlock != nil {
		repair, block, err := conversationkit.Of(s.Server).PlanReplyBlock(ctx, tx, who, conversationkit.AnsweredMessage(message.ID), *inReplyToBlock, "in_reply_to_block", apicode.InvalidMessage, quote, occurrence)
		if err != nil {
			plan.refusal, err = DeferredRefusal(err)
			return plan, err
		}
		plan.parentIndex, plan.block = repair, block
		plan.replyBlock = block.ReplyBlock(message.IssueKey, "", "")
	}
	if err := tx.QueryRow(ctx, `select gen_random_uuid()::text, now()`).Scan(&plan.id, &plan.createdAt); err != nil {
		return plan, err
	}
	var err error
	if plan.node, err = conversationkit.PlanMessageNode(ctx, tx, plan.id, message.IssueKey, &message.ID, who, message.Target, plan.createdAt); err != nil {
		return plan, err
	}
	plan.changes, plan.write, err = s.PlanPendingItem(
		ctx, tx, who, refs.ItemMessage, plan.id, plan.body, refs.PendingSource{IssueKey: message.IssueKey},
		plan.createdAt, message.IssueKey != nil, nil,
	)
	return plan, err
}

func (s *Server) replyMessage(w http.ResponseWriter, r *http.Request) {
	var input MessageReplyInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	followUp, followUpErr := followUpRequested(r)
	s.answerMessageDelivery(w, r, input, followUp, followUpErr)
}

func (s *Server) answerMessageDelivery(w http.ResponseWriter, r *http.Request, input MessageReplyInput, followUp bool, followUpErr error) {
	if s.AnsweredUnderWriteSchema(w, r, func(w http.ResponseWriter, r *http.Request) {
		s.answerMessageDelivery(w, r, input, followUp, followUpErr)
	}) {
		return
	}
	actor, ok := s.RequireActor(w, r, input.Actor)
	if !ok {
		return
	}
	if err := DeliveryReplyRefusal(actor, input.Attempt, input.Body != nil, input.Error != nil); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if input.Body != nil {
		body, err := conversationkit.MessageBody(*input.Body, apicode.MessageInput)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		input.Body = &body
	}
	input.Error = core.LineFeedsOf(input.Error)
	if err := ReplyInputRefusal(input, input.Body != nil); err != nil {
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
	by, err := s.messageReplier(r, actor, input.Attempt)
	if err == nil {
		err = s.answerForRole(r.Context(), actor, by, func(by roleReplier) string {
			return s.answerMessageAttempt(w, r, input, actor, followUp, by)
		})
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
	}
}

func (s *Server) messageReplier(r *http.Request, actor model.Actor, attempt int) (roleReplier, error) {
	if !core.FitsIntegerColumn(attempt) {
		return roleReplier{}, nil
	}
	reply, err := s.roleHolderReplyOf(r, actor, r.PathValue("id"), `
		select coalesce(m.target, ''), d.session_id
		from messages m left join message_deliveries d on d.message_id = m.id and d.attempt = $2
		where m.id = $1
	`, attempt)
	if err != nil {
		return roleReplier{}, err
	}
	kept, err := s.KeptMessageReplier(r.Context(), r.PathValue("id"), attempt)
	return roleReplier{reply: reply, kept: kept}, err
}

func (s *Server) answerMessageAttempt(
	w http.ResponseWriter, r *http.Request, input MessageReplyInput, actor model.Actor, followUp bool, by roleReplier,
) (superseded string) {
	var message model.Message
	tx, err := s.BeginInTurn(r.Context(), func(ctx context.Context, tx pgx.Tx) (err error) {
		if message, err = s.DeliveredMessage(ctx, tx, r.PathValue("id")); err != nil || message.IssueKey == nil {
			return err
		}
		if _, err = s.LockIssue(ctx, tx, *message.IssueKey); err != nil {
			return err
		}
		message, err = conversationkit.Of(s.Server).LoadMessage(ctx, tx, "", message.ID)
		return err
	})
	if errors.Is(err, conversationkit.ErrMessageMissing) {
		s.RefuseMissingMessage(w, r, s.Deps.Store.Pool, conversationkit.ErrMessageMissing)
		return
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	if err := DeletedMessageReplyRefusal(r.Context(), tx, message, input, actor, by.reply); err != nil {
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
	attempt, storedEpoch, err := DeliveryAttemptOf(r.Context(), tx, DeliveryAttemptSelect+" for update", message.ID, input.Attempt)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	target := conversationkit.MessageTarget(message.Target)
	epoch, takesKept := by.epochFor(target, attempt.SessionID, attempt.State, actor.ID, storedEpoch)
	epoch = s.heldEpoch(target, epoch)
	if superseded, err = s.raiseRole(r.Context(), tx, target, epoch); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if superseded != "" {
		return
	}
	pinnedKept := false
	if takesKept {
		pinned, err := conversationkit.ScanMessageDelivery(tx.QueryRow(r.Context(), `
			update message_deliveries set session_id = $3, holder_epoch = nullif($4::bigint, 0)
			where message_id = $1 and attempt = $2 and coalesce(session_id, '') = '' and state = 'queued'
			returning `+conversationkit.MessageDeliveryColumns,
			message.ID, input.Attempt, actor.ID, epoch,
		))
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			s.WriteHandlerError(w, r, err)
			return
		}
		if err == nil {
			attempt, pinnedKept = pinned, true
		}
	}
	intentNamesActor, err := PendingIntentNamesSession(r.Context(), tx, message, attempt, input.Attempt, actor.ID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if refusal := ReplierRefusal(attempt, actor, by.reply, target, intentNamesActor); refusal != nil {
		shown, err := showsAttempt(r.Context(), tx, message.ID, input.Attempt)
		if err == nil && !shown {
			refusal = errAttemptMissing
		}
		s.WriteHandlerError(w, r, cmp.Or(err, refusal))
		return
	}
	if intentNamesActor {
		attempt.SessionID = actor.ID
	}
	session := s.answeredBy(target, attempt.SessionID, attempt.State, actor.ID)
	sessionEpoch := epochBeside(session, actor.ID, epoch, storedEpoch)
	if err := CommandOutcomeRefusal(input.CommandOutcome != nil, message, attempt, actor); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var response any
	status := http.StatusOK
	var events, receipts []model.Event
	switch {
	case attempt.ReplyID != nil:
		if err := FollowUpBlockRefusal(followUp, input.InReplyToBlock, message.ID); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		answer, err := conversationkit.Of(s.Server).LoadMessage(r.Context(), tx, MessageIssueKey(message), *attempt.ReplyID)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if answer.IssueKey == nil {
			if err := core.RefuseUnreadDirectMessage(r.Context(), tx, answer.ID, conversationkit.ErrMessageMissing); err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
		}
		if err := CommandOutcomeFollowUpRefusal(input.CommandOutcome != nil && followUp && input.Body != nil, answer, actor); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		read, posted, err := s.replyAfterAnswer(r.Context(), tx, message, answer, actor, input.Body != nil && followUp, plan, texttrees.Wanted(r))
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if posted == nil {
			if err := HydrateMessageReplyBlocks(r.Context(), tx, actor, &read.Message); err != nil {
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
		failed, err := conversationkit.LoadReadersAttempt(r.Context(), tx, message.ID, input.Attempt)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		response = failed
	case input.Error != nil:
		errorAuthor, err := json.Marshal(actor)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		updated, err := conversationkit.ScanMessageDelivery(tx.QueryRow(r.Context(), `
			update message_deliveries
			set state = 'failed', error = $3, error_author = $4, session_id = $5, holder_epoch = nullif($6::bigint, 0)
			where message_id = $1 and attempt = $2
			returning `+conversationkit.MessageDeliveryColumns,
			message.ID, input.Attempt, *input.Error, errorAuthor, session, sessionEpoch,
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
		receipted := replyOwesReceipt(attempt.State, pinnedKept)
		title := ""
		if receipted {
			if actor.Origin != nil && actor.ID == session {
				title = actor.Origin.SessionTitle
			}
			if title == "" && session != "" {
				titles, err := delivery.ResolveSessionTitles(r.Context(), tx, []string{session})
				if err != nil {
					s.WriteHandlerError(w, r, err)
					return
				}
				title = titles[session]
			}
		}
		events = append(events, answered)
		if err := store.RunWrite(r.Context(), tx, func(b *store.WriteBatch) error {
			b.Queue("", `
				update message_deliveries set reply_id = $3, state = 'sent', error = null, session_id = $4,
				    claimed_at = case when $5 then null else claimed_at end, holder_epoch = nullif($6::bigint, 0)
				where message_id = $1 and attempt = $2
			`, message.ID, input.Attempt, reply.ID, session, receipted, sessionEpoch)
			if err := queueAnsweredDelivery(b, answeredDelivery{
				session: session, was: attempt.State,
			}, actor, answered.CreatedAt, answered.ID); err != nil {
				return err
			}
			if !receipted {
				return nil
			}
			sent := attempt
			sent.SessionID, sent.State, sent.Error = session, model.DeliveryStateSent, nil
			receipt := messageDeliveryReceipt(message, replyReceiptActor(attempt.RequestedBy, message.Author), sent, title)
			return s.queueReplyReceipt(b, receipt, messageIntentPostKind(message), message.ID, target, attempt.Attempt,
				func(written model.Event) { receipts = append(receipts, written) })
		}); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		response, status = ReplyRead{ShapedMessage: NewShapedMessage(reply, texttrees.Wanted(r))}, http.StatusCreated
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
	s.PublishUnnamed(r.Context(), receipts...)
	routing.WriteJSON(w, status, response)
	return ""
}

func ReplyInputRefusal(input MessageReplyInput, body bool) error {
	if input.Error != nil && slices.Contains(sessionanswers.MessageReplacedErrors, *input.Error) {
		return core.Errorf(apicode.InvalidMessage, "error holds the words Dispatch writes for an attempt that a Retry in another mode replaced; say in other words why this attempt failed")
	}
	if input.InReplyToBlock != nil && !body {
		return core.Errorf(apicode.InvalidMessage, "in_reply_to_block names the block a reply's body answers; an error report has none")
	}
	if err := conversationkit.ReplyQuoteRefusal(apicode.InvalidMessage, "in_reply_to_block", input.InReplyToBlock, input.Quote, input.Occurrence); err != nil {
		return err
	}
	if input.CommandOutcome != nil && !model.SessionAnswerCommandOutcome(*input.CommandOutcome).Terminal() {
		return core.Errorf(apicode.InvalidMessage, "command_outcome must be one of ran, refused, not_sent")
	}
	return nil
}

// DeletedMessageReplyRefusal refuses each reply to a deleted message but one that repeats what its attempt holds, by a session that may
// answer the attempt. Another session gets the same refusal whatever the attempt holds.
func DeletedMessageReplyRefusal(
	ctx context.Context, q core.Queryer, message model.Message, input MessageReplyInput, actor model.Actor, roleReply RoleHolderReply,
) error {
	if message.DeletedAt == nil {
		return nil
	}
	var stored bool
	if err := q.QueryRow(ctx, `
		select exists (
			select from message_deliveries
			where message_id = $1 and attempt = $2::bigint and (reply_id is not null or state = 'failed' and error = $3)
			  and ($5 or session_id = $4)
		)
	`, message.ID, input.Attempt, input.Error, actor.ID, roleReply.Allows(conversationkit.MessageTarget(message.Target))).Scan(&stored); err != nil {
		return err
	}
	return conversationkit.WithdrawnMessageRefusal(!stored)
}

func DeliveryReplyRefusal(actor model.Actor, attempt int, body, failure bool) error {
	if actor.Kind != "session" || body == failure {
		return core.Errorf(apicode.ReplyForbidden, "reply requires one body or error for a delivery attempt")
	}
	if attempt < 1 {
		return core.InputErrorf("attempt", apicode.ReplyForbidden, "reply requires one body or error for a delivery attempt")
	}
	return nil
}

func (s *Server) DeliveredMessage(ctx context.Context, q core.Queryer, id string) (model.Message, error) {
	message, err := conversationkit.Of(s.Server).LoadMessage(ctx, q, "", id)
	if core.Unaddressed(err) {
		return model.Message{}, conversationkit.ErrMessageMissing
	}
	if err != nil {
		return model.Message{}, err
	}
	return message, nil
}

// DeliveryAttemptSelect reads the attempt $2 of the message $1, as DeliveryAttemptOf scans it.
const DeliveryAttemptSelect = `select ` + conversationkit.MessageDeliveryColumns + `, coalesce(holder_epoch, 0) from message_deliveries where message_id = $1 and attempt = $2`

var errAttemptMissing = core.Errorf(apicode.MessageNotFound, "message delivery not found")

func showsAttempt(ctx context.Context, q core.Queryer, messageID string, attempt int) (bool, error) {
	_, err := conversationkit.LoadReadersAttempt(ctx, q, messageID, attempt)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// DeliveryAttemptOf reads an attempt by statement, and the epoch under which the session that it names holds the
// message's role. The epoch is 0 where the attempt is for no role, names nobody or went out through the listener.
func DeliveryAttemptOf(ctx context.Context, q core.Queryer, statement, messageID string, attempt int) (read model.MessageDelivery, holderEpoch uint64, err error) {
	if !core.FitsIntegerColumn(attempt) {
		return model.MessageDelivery{}, 0, errAttemptMissing
	}
	read, err = conversationkit.ScanMessageDelivery(q.QueryRow(ctx, statement, messageID, attempt), &holderEpoch)
	if core.Unaddressed(err) {
		return model.MessageDelivery{}, 0, errAttemptMissing
	}
	if err != nil {
		return model.MessageDelivery{}, 0, err
	}
	return read, holderEpoch, nil
}

func ReplierRefusal(attempt model.MessageDelivery, actor model.Actor, roleReply RoleHolderReply, route string, intentNamesActor bool) error {
	if !AttemptIsFor(attempt.SessionID, actor.ID) && !intentNamesActor && !roleReply.Allows(route) {
		return core.Errorf(apicode.ReplyForbidden, replyForbiddenSession)
	}
	return nil
}

func CommandOutcomeRefusal(outcome bool, message model.Message, attempt model.MessageDelivery, actor model.Actor) error {
	if outcome && (!model.IsCommandLine(message.Body) || attempt.AcceptedAt == nil || attempt.SessionID != actor.ID) {
		return core.Errorf(apicode.ReplyForbidden, "command_outcome requires the original session of an accepted direct command Send or Aside")
	}
	return nil
}

func FollowUpBlockRefusal(followUp bool, block *string, messageID string) error {
	if followUp && block != nil {
		return core.Errorf(apicode.InvalidMessage, "a follow-up is filed under the session's first reply, so it names no block of message %s", messageID)
	}
	return nil
}

func CommandOutcomeFollowUpRefusal(outcome bool, answer model.Message, actor model.Actor) error {
	if outcome && (answer.Author.Kind != "session" || answer.Author.ID != actor.ID) {
		return core.Errorf(apicode.ReplyForbidden, "a command outcome follow-up requires a first reply by the original session")
	}
	return nil
}

func (s *Server) KeptMessageReplier(ctx context.Context, messageID string, attempt int) (KeptRoleReplier, error) {
	if _, err := uuid.Parse(messageID); err != nil || !core.FitsIntegerColumn(attempt) {
		return KeptRoleReplier{}, nil
	}
	var target *string
	var sessionID, state string
	err := s.Deps.Store.Pool.QueryRow(ctx, `
		select m.target, coalesce(d.session_id, ''), d.state
		from messages m join message_deliveries d on d.message_id = m.id
		where m.id = $1 and d.attempt = $2
	`, messageID, attempt).Scan(&target, &sessionID, &state)
	if errors.Is(err, pgx.ErrNoRows) {
		return KeptRoleReplier{}, nil
	}
	if err != nil {
		return KeptRoleReplier{}, err
	}
	if !keptRoleAttempt(conversationkit.MessageTarget(target), sessionID, state) {
		return KeptRoleReplier{}, nil
	}
	return s.KeptRoleHolder(ctx, conversationkit.MessageTarget(target))
}

func PostedUnderAnswer(ctx context.Context, q core.Queryer, answer model.Message, actor model.Actor, body string) (model.Message, error) {
	return conversationkit.ScanMessage(q.QueryRow(ctx, `
		select `+conversationkit.MessageColumns+`
		from messages
		where (id = $1 or in_reply_to = $1) and body = $2
		  and author->>'kind' = 'session' and author->>'id' = $3
		order by created_at desc limit 1
	`, answer.ID, body, actor.ID))
}

func (s *Server) replyAfterAnswer(
	ctx context.Context, tx pgx.Tx, message, answer model.Message, actor model.Actor, post bool,
	plan messageReplyPlan, trees bool,
) (ReplyRead, *model.Event, error) {
	if !post {
		return ReplyRead{ShapedMessage: NewShapedMessage(answer, trees), Duplicate: true}, nil, nil
	}
	posted, err := PostedUnderAnswer(ctx, tx, answer, actor, plan.body)
	if err == nil {
		return ReplyRead{ShapedMessage: NewShapedMessage(posted, trees), Duplicate: true}, nil, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return ReplyRead{}, nil, err
	}
	if err := conversationkit.WithdrawnMessageRefusal(message.DeletedAt != nil || answer.DeletedAt != nil); err != nil {
		return ReplyRead{}, nil, err
	}
	followUpReply, event, err := s.insertSessionReply(ctx, tx, answer, actor, plan)
	if err != nil {
		return ReplyRead{}, nil, err
	}
	return ReplyRead{ShapedMessage: NewShapedMessage(followUpReply, trees)}, &event, nil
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

func (s *Server) insertSessionReply(
	ctx context.Context, tx pgx.Tx, parent model.Message, actor model.Actor, plan messageReplyPlan,
) (model.Message, model.Event, error) {
	author, err := json.Marshal(actor)
	if err != nil {
		return model.Message{}, model.Event{}, err
	}
	quote, occurrence := conversationkit.ReplyQuote(plan.replyBlock)
	var reply model.Message
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		graphstore.QueueNodes(b, plan.node)
		b.Queue("", `
			insert into messages (id, issue_key, author, body, target, in_reply_to, replies_to_block, replies_to_quote, replies_to_occurrence, created_at)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
			returning `+conversationkit.MessageColumns+`
		`, plan.id, parent.IssueKey, author, plan.body, parent.Target, parent.ID, plan.block.NodeID(), quote, occurrence, plan.createdAt).QueryRow(func(row pgx.Row) error {
			var err error
			reply, err = conversationkit.ScanMessage(row)
			return err
		})
		return nil
	}); err != nil {
		return model.Message{}, model.Event{}, err
	}
	reply.ReplyBlock = plan.replyBlock
	replyParent := messageReplyParentOf(parent)
	if plan.block != nil {
		replyParent.ReplyBody = conversationkit.MessageReplyPreview(plan.block.Excerpt)
	}
	if err := store.RunWrite(ctx, tx, plan.write); err != nil {
		return model.Message{}, model.Event{}, err
	}
	thread, err := replyParent.Thread(ctx, tx)
	if err != nil {
		return model.Message{}, model.Event{}, err
	}
	payload := thread.Payload(reply, plan.changes)
	payload.ThreadLogins, err = MessageThreadLogins(ctx, tx, reply)
	if err != nil {
		return model.Message{}, model.Event{}, err
	}
	event, err := s.AppendCausingEvent(ctx, tx, conversationkit.MessageEvent(reply, model.MessageAnswered, actor, payload), plan.node)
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

type AcceptedDelivery struct {
	model.MessageDelivery
	Body string `json:"body"`
}

type ReplyRead struct {
	core.ShapedMessage `dispatch:"private"`
	Duplicate          bool `json:"duplicate,omitempty"`
}

// ProjectKeptAttempt is the kept answer of one more attempt. A caller who may not read what became of it (AttemptsWithheld) gets
// what their first answer would be now: the message's first attempt as it was committed, with no recipient. An agent goes on reading
// the message that it wrote once the one that it wrote to is hidden, so its repeat reaches the answer that was kept before. What an
// attempt leaves out for its caller (conversationkit.AttemptSight), its kept answer leaves out too.
func ProjectKeptAttempt(ctx context.Context, q core.Queryer, stored []byte) ([]byte, error) {
	var attempt model.MessageDelivery
	if err := json.Unmarshal(stored, &attempt); err != nil {
		return nil, fmt.Errorf("decode a kept attempt: %w", err)
	}
	sight, err := conversationkit.SightOfAttempt(ctx, q, attempt.MessageID, attempt.Attempt)
	if err != nil {
		return nil, err
	}
	if !sight.Withheld {
		return sight.Kept(stored)
	}
	first, err := conversationkit.LoadReadersAttempt(ctx, q, attempt.MessageID, 1)
	if err != nil {
		return nil, err
	}
	committed, err := json.Marshal(first)
	if err != nil {
		return nil, err
	}
	return json.Marshal(core.RecipientJSON{Body: committed, Recipients: &model.WriteRecipients{Items: []model.WriteRecipient{}, EventIDs: []int64{}}})
}

// LoadMessageDeliveries reads the attempts of each message as the caller may read them (conversationkit.AttemptSight). At a past time an attempt has
// its mode and its requester only from the moment when something became of it, so a caller who may not read what became of it gets neither.
func (s *Server) LoadMessageDeliveries(ctx context.Context, q core.Queryer, messageIDs []string) (map[string][]model.MessageDelivery, error) {
	deliveries := make(map[string][]model.MessageDelivery, len(messageIDs))
	for _, id := range messageIDs {
		deliveries[id] = []model.MessageDelivery{}
	}
	if len(messageIDs) == 0 {
		return deliveries, nil
	}
	credential, err := core.CredentialArgumentIn(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := q.Query(ctx, conversationkit.MessageDeliveriesQuery, messageIDs, credential)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	_, past := asof.CutFrom(ctx)
	var sight conversationkit.AttemptSight
	for rows.Next() {
		sight = conversationkit.AttemptSight{}
		read, err := conversationkit.ScanMessageDelivery(rows, sight.Columns()...)
		if err != nil {
			return nil, err
		}
		delivery, held := sight.Shown(read)
		if !held {
			continue
		}
		if sight.Withheld && past {
			delivery.Delivery, delivery.RequestedBy = "", nil
		}
		deliveries[delivery.MessageID] = append(deliveries[delivery.MessageID], delivery)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	if err := sight.KeepReader(ctx); err != nil {
		return nil, err
	}
	var failed []conversationkit.FailedAttempt
	for _, attempts := range deliveries {
		failed = conversationkit.AppendFailedMessageAttempts(failed, attempts)
	}
	if err := conversationkit.LoadMessageAttemptTimes(ctx, q, failed); err != nil {
		return nil, err
	}
	return deliveries, nil
}

func (s *Server) HydrateWrittenMessage(ctx context.Context, q core.Queryer, message *model.Message) error {
	deliveries, err := s.LoadMessageDeliveries(ctx, q, []string{message.ID})
	if err != nil {
		return err
	}
	message.Deliveries = deliveries[message.ID]
	return nil
}
