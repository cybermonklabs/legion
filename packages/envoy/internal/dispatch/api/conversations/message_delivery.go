package conversations

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/posts"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
	s.retryCommentMention(w, conversationkit.AsMessageRoute(r, true), actor, createCommentDeliveryInput{Delivery: delivery})
}

const AcceptedAsUserTurn = "user_turn"

const acceptFresh = `created_at >= now() - interval '` + contracts.DeliveryAcceptWindowInterval + `'`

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
	r = conversationkit.AsMessageRoute(r, true)
	var input AcceptDeliveryInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.takeCommentDeliveryOf(w, r, AcceptDeliveryStateInput{
		State: "accepted", Actor: input.Actor, EnvoyStoredAt: input.EnvoyStoredAt, PluginReceiptToAcceptMS: input.PluginReceiptToAcceptMS,
		FirstHandling: input.FirstHandling,
	})
}

const roleHolderWait = roleholder.KeptRoleWindow

type MessageReplyInput struct {
	posts.MessageReply
	Actor *model.Actor `json:"actor"`
}

func (s *Server) replyMessage(w http.ResponseWriter, r *http.Request) {
	var input MessageReplyInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	followUp, followUpErr := FollowUpRequested(r)
	s.answerMessageDelivery(w, r, input, followUp, followUpErr)
}

func (s *Server) answerMessageDelivery(w http.ResponseWriter, r *http.Request, input MessageReplyInput, followUp bool, followUpErr error) {
	r = conversationkit.AsMessageRoute(r, true)
	reply, err := input.CommentReply(r.Context(), s.Deps.Store.Pool, r.PathValue("id"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.answerCommentDelivery(w, r, reply, followUp, followUpErr)
}

// commentReply is the reply to the comment that message is stored as, on the attempt of its recipient.
func (input MessageReplyInput) CommentReply(ctx context.Context, q core.Queryer, message string) (CommentReplyInput, error) {
	if err := replacedErrorRefusal(apicode.InvalidMessage, input.Error); err != nil {
		return CommentReplyInput{}, err
	}
	if err := conversationkit.ReplyQuoteRefusal(apicode.InvalidMessage, "in_reply_to_block", input.InReplyToBlock, input.Quote, input.Occurrence); err != nil {
		return CommentReplyInput{}, err
	}
	target, err := core.MessageMention(ctx, q, message)
	return CommentReplyInput{
		CommentReply: posts.CommentReply{
			Target: target, Attempt: input.Attempt, Body: input.Body, Error: input.Error,
			ReplyToBlock: input.InReplyToBlock, Quote: input.Quote, Occurrence: input.Occurrence,
		},
		Actor: input.Actor, CommandOutcome: (*model.SessionAnswerCommandOutcome)(input.CommandOutcome),
	}, err
}

func FollowUpRequested(r *http.Request) (bool, error) {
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
<<<<<<< HEAD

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
	thread.InheritedTarget = reply.Target != nil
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
=======
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
