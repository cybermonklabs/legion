package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/threads"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/platform/writequeue"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const maxMessageReplyPreview16 = 160

type CreateMessageInput struct {
	Body           string                                      `json:"body" required:"true"`
	InReplyTo      *string                                     `json:"in_reply_to"`
	InReplyToBlock *string                                     `json:"in_reply_to_block"`
	Quote          *string                                     `json:"quote"`
	Occurrence     *int                                        `json:"occurrence"`
	Target         *string                                     `json:"target"`
	Delivery       *string                                     `json:"delivery"`
	Urgency        *string                                     `json:"urgency" closedset:"urgency"`
	Actor          *model.Actor                                `json:"actor"`
	SendRequestKey *string                                     `json:"-" dispatch:"private"`
	LiveView       bool                                        `json:"-" dispatch:"private"`
	ReturnPending  bool                                        `json:"-" dispatch:"private"`
	MentionPeople  *[]string                                   `json:"-" dispatch:"private"`
	RecordWith     func(b *store.WriteBatch, messageID string) `json:"-" dispatch:"private"`
}

type MessageRecovery struct {
	MessageID string `json:"message_id"`
	CommentID string `json:"comment_id,omitempty"`
	Delivery  string `json:"delivery"`
	LiveView  bool   `json:"live_view,omitempty"`
}

func (s *Server) RecoveredMessage(ctx context.Context, who model.Actor, point MessageRecovery) (model.Message, error) {
	if point.MessageID == "" && point.CommentID != "" {
		return model.Message{}, LaterBuildRecovery()
	}
	message, err := s.LoadMessage(ctx, s.Deps.Store.Pool, "", point.MessageID)
	if errors.Is(err, pgx.ErrNoRows) && point.MessageID != "" {
		return model.Message{}, LaterBuildRecovery()
	}
	if err != nil {
		return model.Message{}, err
	}
	if err := HydrateMessageReplyBlocks(ctx, s.Deps.Store.Pool, who, &message); err != nil {
		return model.Message{}, err
	}
	if err := s.HydrateWrittenMessage(ctx, s.Deps.Store.Pool, &message); err != nil {
		return model.Message{}, err
	}
	return message, nil
}

func LaterBuildRecovery() error {
	return Errorf(apicode.RecoveryUnreadable,
		"the write under this %s made a post this server does not read: send it again under the same key", contracts.IdempotencyKeyHeader)
}

func PlanMessageNode(
	ctx context.Context, tx pgx.Tx, id string, issueKey, inReplyTo *string, author model.Actor, target *string, at time.Time,
) (graphstore.Uncaused, error) {
	var project string
	var parties []string
	switch {
	case issueKey != nil:
		var err error
		if project, _, err = graphstore.ScopeOf(ctx, tx, issueKey, nil); err != nil {
			return graphstore.Uncaused{}, err
		}
	case inReplyTo != nil:
		var rootAuthor []byte
		var rootTarget *string
		if err := tx.QueryRow(ctx, MessageThreadCTE+`
			select m.author, m.target from messages m join thread t on t.id = m.id
			where t.in_reply_to is null
		`, *inReplyTo).Scan(&rootAuthor, &rootTarget); err != nil {
			return graphstore.Uncaused{}, fmt.Errorf("read the thread root of a reply to message %s: %w", *inReplyTo, err)
		}
		var root model.Actor
		if err := json.Unmarshal(rootAuthor, &root); err != nil {
			return graphstore.Uncaused{}, fmt.Errorf("decode the author of the thread root of message %s: %w", *inReplyTo, err)
		}
		parties = graphstore.ThreadParties(root, rootTarget)
	default:
		parties = graphstore.ThreadParties(author, target)
	}
	return graphstore.PlanUncaused([]graphstore.Node{graphstore.Created(graphstore.MessageNode(id, project, parties, author, at))}, nil), nil
}

type StoredMessagePlan struct {
	Message  model.Message `json:"-" dispatch:"private"`
	advice   *displaymodel.WriteAdvice
	delivery string
	Queue    writequeue.Step `json:"-" dispatch:"private"`
	Event    model.Event     `json:"-" dispatch:"private"`
	attempt  model.MessageDelivery
	intents  []string
}

func (s *Server) CreateStoredMessage(
	ctx context.Context,
	chosenID string,
	issueKey *string,
	input CreateMessageInput,
	delivery string,
	connectedOnly bool,
	actor model.Actor,
) (model.Message, *displaymodel.WriteAdvice, error) {
	var opening messageOpening
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
		var status string
		if issueKey != nil {
			if status, err = s.LockIssue(ctx, tx, *issueKey); err != nil {
				return err
			}
		}
		opening, err = openMessage(ctx, tx, status, chosenID, issueKey, input, actor)
		return err
	})
	if err != nil {
		return model.Message{}, nil, err
	}
	defer tx.Rollback(ctx)
	plan, err := s.prepareOpenedMessage(ctx, tx, opening, chosenID, issueKey, input, delivery, connectedOnly, actor)
	if err != nil {
		return model.Message{}, nil, err
	}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		if err := plan.Queue(b); err != nil {
			return err
		}
		return QueueRequestKeyRecovery(ctx, b, MessageRecovery{
			MessageID: plan.Message.ID, Delivery: plan.delivery, LiveView: input.LiveView,
		})
	}); err != nil {
		return model.Message{}, nil, err
	}
	message := plan.Message
	if err := s.Hooks.beforeMessageCommit(ctx, tx, message, plan.intents); err != nil {
		return model.Message{}, nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return model.Message{}, nil, err
	}
	s.Publish(ctx, plan.Event)
	if plan.Event.Payload.(model.MessageEventPayload).BodyTruncated {
		s.StoreBodyDisplayTrees(ctx, message.ID, input.Body)
	}
	if message.Target != nil {
		message.Deliveries = []model.MessageDelivery{plan.attempt}
		write := DeliveryWrite{PostKind: model.IntentPostMessage, PostID: message.ID, IntentIDs: plan.intents}
		if input.ReturnPending {
			s.Hooks.afterDeliveryCommit(ctx, write)
			return message, plan.advice, nil
		}
		s.AwaitRelayOutcome(ctx, write, plan.intents, func(ctx context.Context) (bool, error) {
			settled, err := LoadReadersAttempt(ctx, s.Deps.Store.Pool, message.ID, plan.attempt.Attempt)
			if err != nil {
				return false, err
			}
			message.Deliveries = []model.MessageDelivery{settled}
			return settled.State != model.DeliveryStatePending, nil
		})
	}
	return message, plan.advice, nil
}

func (s *Server) PrepareStoredMessage(
	ctx context.Context, tx pgx.Tx, status, chosenID string, issueKey *string, input CreateMessageInput,
	delivery string, connectedOnly bool, actor model.Actor,
) (*StoredMessagePlan, error) {
	opening, err := openMessage(ctx, tx, status, chosenID, issueKey, input, actor)
	if err != nil {
		return nil, err
	}
	return s.prepareOpenedMessage(ctx, tx, opening, chosenID, issueKey, input, delivery, connectedOnly, actor)
}

type messageOpening struct {
	status, login  string
	parent         MessageReplyParent
	directLogins   []string
	marksAgentRead bool
}

func openMessage(
	ctx context.Context, tx pgx.Tx, status, chosenID string, issueKey *string, input CreateMessageInput, actor model.Actor,
) (opening messageOpening, err error) {
	opening.status = status
	if opening.parent, err = LoadMessageReplyParent(ctx, tx, issueKey, input.Target, input.InReplyTo); err != nil {
		return opening, err
	}
	if _, _, admitted := AdmittedCallerIn(ctx); admitted && issueKey == nil && opening.parent.ID != "" {
		if err := RefuseUnreadDirectMessage(ctx, tx, opening.parent.ID, ErrReplyParentOutsideConversation); err != nil {
			return opening, err
		}
	}
	if err := WithdrawnMessageRefusal(opening.parent.Deleted); err != nil || issueKey != nil {
		return opening, err
	}
	if opening.directLogins, err = directThreadLogins(ctx, tx, model.Message{Author: actor, InReplyTo: input.InReplyTo}); err != nil {
		return opening, err
	}
	opening.login = threads.DirectLogin(actor)
	opening.marksAgentRead = chosenID == "" && input.InReplyTo != nil && opening.login != "" &&
		slices.Contains(opening.directLogins, opening.login)
	if opening.marksAgentRead {
		err = LockPersonMarks(ctx, tx, opening.login, MarksBesideTheInbox)
	}
	return opening, err
}

func (s *Server) prepareOpenedMessage(
	ctx context.Context, tx pgx.Tx, opening messageOpening, chosenID string, issueKey *string, input CreateMessageInput,
	delivery string, connectedOnly bool, actor model.Actor,
) (*StoredMessagePlan, error) {
	parent, login, marksAgentRead := opening.parent, opening.login, opening.marksAgentRead
	var err error
	var block *NamedBlock
	var parentRepair refs.ItemRepair
	if input.InReplyToBlock != nil {
		if parentRepair, block, err = s.PlanReplyBlock(ctx, tx, actor, AnsweredMessage(parent.ID), *input.InReplyToBlock, "in_reply_to_block", apicode.InvalidMessage, input.Quote, input.Occurrence); err != nil {
			return nil, err
		}
		parent.ReplyBody = MessageReplyPreview(block.Excerpt)
	}
	thread := MessageReplyThread{ReplyBody: parent.ReplyBody}
	if input.InReplyTo != nil {
		if input.Target == nil && actor.Kind == "user" {
			var rootTarget *string
			rootTarget, delivery, err = threadRootDelivery(ctx, tx, *input.InReplyTo)
			if err != nil {
				return nil, err
			}
			input.Target = rootTarget
			thread = MessageReplyThread{ReplyBody: parent.ReplyBody, ThreadTarget: MessageTarget(rootTarget)}
		} else {
			thread, err = parent.Thread(ctx, tx)
			if err != nil {
				return nil, err
			}
		}
	}
	author, err := json.Marshal(actor)
	if err != nil {
		return nil, err
	}
	var messageID string
	var createdAt time.Time
	if err := tx.QueryRow(ctx, `select coalesce(nullif($1, ''), gen_random_uuid()::text), now()`, chosenID).Scan(&messageID, &createdAt); err != nil {
		return nil, err
	}
	kind := model.MessageCreated
	if input.InReplyTo != nil {
		kind = model.MessageAnswered
	}
	var logins *events.Logins
	var advice *displaymodel.WriteAdvice
	root := parent.RootID
	if issueKey != nil {
		root, err = MessageThreadRoot(ctx, tx, messageID, input.InReplyTo)
		if err != nil {
			return nil, err
		}
		logins = events.ThreadLoginsOf(root)
		advice = s.WriteAdvice(ctx, tx, RouteName(ctx), *issueKey, actor, adviceAsks{}, opening.status, kind.Type(), false)
	}
	message, err := insertedMessage(messageID, issueKey, author, input, createdAt)
	if err != nil {
		return nil, err
	}
	message.RepliesToBlock = block.NodeID()
	message.ReplyBlock = block.ReplyBlock(issueKey, "", "")
	cites := issueKey != nil
	var referenceChanges model.ReferenceChanges
	var indexWrite writequeue.Step
	if !cites && input.InReplyTo == nil && chosenID == "" {
		plan, err := refs.PlanNewItemIndex(refs.ItemMessage, input.Body, s.Deps.Origins, nil)
		if err != nil {
			return nil, err
		}
		indexWrite = func(b *store.WriteBatch) error {
			plan.For(messageID, createdAt).Queue(b)
			return nil
		}
	} else {
		referenceChanges, indexWrite, err = s.PlanPendingItem(ctx, tx, actor, refs.ItemMessage, messageID,
			input.Body, refs.PendingSource{IssueKey: issueKey}, createdAt, cites, nil)
		if err != nil {
			return nil, err
		}
	}
	messageNode, err := PlanMessageNode(ctx, tx, messageID, issueKey, input.InReplyTo, actor, input.Target, createdAt)
	if err != nil {
		return nil, err
	}
	quote, occurrence := ReplyQuote(message.ReplyBlock)
	mention := threads.Write{ThreadID: root, Kind: "message", ItemKind: "message", IssueKey: issueKey, ID: messageID, At: createdAt, Author: actor}
	var mentionTargets []string
	if input.MentionPeople != nil {
		mentionTargets, err = VisiblePersonMentions(ctx, tx, mention, threads.PeopleIn(input.Body, s.Deps.Origins), nil)
		if err != nil {
			return nil, err
		}
	}
	plan := &StoredMessagePlan{Message: message, advice: advice, delivery: delivery}
	plan.Queue = func(b *store.WriteBatch) error {
		if block != nil && (!marksAgentRead || parent.ID != root) {
			QueueReplyParentMessageLock(b, parent.ID)
		}
		if marksAgentRead {
			queueOwnAgentReplyRootLock(b, root)
		}
		if block != nil {
			parentRepair.Queue(b)
		}
		graphstore.QueueNodes(b, messageNode)
		b.Queue("", `
			insert into messages (id, issue_key, author, body, target, in_reply_to, replies_to_block, replies_to_quote, replies_to_occurrence, created_at)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		`, messageID, issueKey, author, input.Body, input.Target, input.InReplyTo, message.RepliesToBlock, quote, occurrence, createdAt)
		if len(mentionTargets) != 0 {
			threads.Record(b, mention, mentionTargets, nil, mentionedPeople(input.MentionPeople))
		}
		if input.SendRequestKey != nil {
			b.Queue("", `insert into message_send_request_keys (message_id, send_request_key) values ($1, $2)`,
				messageID, *input.SendRequestKey)
		}
		if marksAgentRead {
			statement, args := HeldStatement(ctx, ownAgentReplyMarksRead, seenOwnAgentReplyMarksRead, login, actor.ID, nil, root)
			b.Queue("mark the writer's Agent thread read", statement, args...)
		}
		if err := indexWrite(b); err != nil {
			return err
		}
		payload := thread.Payload(message, referenceChanges)
		payload.ThreadLogins = opening.directLogins
		stamped := ""
		if issueKey != nil {
			stamped = "message"
		}
		if err := s.QueueLoggedEventOn(b, MessageEvent(message, kind, actor, payload), logins, stamped, message.ID, func(appended model.Event) {
			plan.Event = appended
		}); err != nil {
			return err
		}
		graphstore.QueueCaused(b, messageNode, graphstore.LatestEvent)
		if message.Target != nil {
			b.Queue("", `
				insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at, requested_by,
				                                urgency, connected_only)
				values ($1, 1, $2, '', 'pending', now(), $3, $4, $5)
				returning `+MessageDeliveryColumns,
				messageID, delivery, author, input.Urgency, model.ConnectedOnlyColumn(connectedOnly),
			).QueryRow(func(row pgx.Row) error {
				var err error
				plan.attempt, err = ScanMessageDelivery(row)
				return err
			})
			QueueLatestEventDeliveryIntent(b, DeliveryIntentInsert{
				PostKind: model.IntentPostMessage, PostID: messageID, Target: *message.Target, Attempt: 1,
				EventOwner: MessageEventOwnerKey(message, *message.Target), Addressee: IntentAddressee(*message.Target),
				Reason: model.IntentReasonDirect, Delivery: delivery, ConnectedOnly: connectedOnly,
				DedupeID: model.MessageIdempotencyKey(messageID, delivery),
			}, &plan.intents)
		}
		if input.RecordWith != nil {
			input.RecordWith(b, messageID)
		}
		return nil
	}
	return plan, nil
}

func MessageEvent[T any](message model.Message, kind model.EventPayload[T], actor model.Actor, payload T) model.Event {
	return kind.New(model.Event{IssueKey: message.IssueKey}, actor, payload)
}

func MessageBody(body string, blank apicode.Code) (string, error) {
	body = pmdoc.LineFeeds(body)
	if strings.TrimSpace(body) == "" {
		return "", Errorf(blank, "message body is required")
	}
	if err := BlockBoundError(itemblocks.Check("body", body)); err != nil {
		return "", err
	}
	return body, nil
}

func ValidateCreateMessage(input *CreateMessageInput) (string, error) {
	body, err := MessageBody(input.Body, apicode.InvalidMessage)
	if err != nil {
		return "", err
	}
	input.Body = body
	return validateMessageRouting(input)
}

func validateMessageRouting(input *CreateMessageInput) (string, error) {
	target, delivery, err := validateMessageDelivery(input.Target, input.Delivery)
	if err != nil {
		return "", err
	}
	input.Target = target
	if input.InReplyToBlock != nil && input.InReplyTo == nil {
		return "", Errorf(apicode.InvalidMessage, "in_reply_to_block requires in_reply_to, the message whose block it names")
	}
	if err := ReplyQuoteRefusal(apicode.InvalidMessage, "in_reply_to_block", input.InReplyToBlock, input.Quote, input.Occurrence); err != nil {
		return "", err
	}
	if input.Urgency != nil && !validMessageUrgency(*input.Urgency) {
		return "", Errorf(apicode.MessageInput, "urgency must be one of low, med, high, blocking")
	}
	return delivery, nil
}

func validMessageUrgency(value string) bool {
	return slices.Contains(pmdoc.AskUrgencyChoices, value)
}

func ValidDelivery(value string) bool {
	return value == "btw" || value == "aside" || value == "steer"
}

func validateMessageDelivery(target *string, delivery *string) (*string, string, error) {
	if target == nil && delivery == nil {
		return nil, "", nil
	}
	if target == nil || strings.TrimSpace(*target) == "" {
		return nil, "", Errorf(apicode.MessageInput, "delivery requires target")
	}
	if delivery == nil || !ValidDelivery(*delivery) {
		return nil, "", InputErrorf("delivery", apicode.MessageInput, "delivery must be one of btw, aside, steer")
	}
	parsed, err := model.ParseRoute(*target)
	if err != nil || (parsed.Kind != "role" && parsed.Kind != "session") {
		return nil, "", Errorf(apicode.MessageInput, "target must be role:<name> or session:<id>")
	}
	canonical := parsed.Kind + ":" + parsed.ID
	return &canonical, *delivery, nil
}

type MessageReplyParent struct {
	ID        string
	ReplyBody string
	Target    *string
	InReplyTo *string
	RootID    string
	Deleted   bool
}

func MessageReplyPreview(body string) string {
	return text.HeadRunes(body, maxMessageReplyPreview16)
}

func (p MessageReplyParent) Thread(ctx context.Context, tx pgx.Tx) (MessageReplyThread, error) {
	threadTarget, err := replyThreadTarget(ctx, tx, p)
	if err != nil {
		return MessageReplyThread{}, err
	}
	return MessageReplyThread{ReplyBody: p.ReplyBody, ThreadTarget: threadTarget}, nil
}

func WithdrawnMessageRefusal(deleted bool) error {
	if deleted {
		return DeletedPostError(refs.ItemMessage)
	}
	return nil
}

var ErrReplyParentOutsideConversation = Errorf(apicode.MessageInput, "in_reply_to must identify a message of this session's conversation")

// RefuseUnreadDirectMessage answers hidden where the admitted caller may not read the direct message id. While no project is
// private, everybody may who reaches the question.
func RefuseUnreadDirectMessage(ctx context.Context, q Queryer, id string, hidden error) error {
	credential, err := CredentialArgumentIn(ctx)
	if err != nil {
		return err
	}
	var reads bool
	if err := q.QueryRow(ctx, directMessageReadableQuery, id, credential).Scan(&reads); err != nil {
		return fmt.Errorf("read whether the caller may read direct message %s: %w", id, err)
	}
	if !reads {
		return hidden
	}
	return nil
}

func LoadMessageReplyParent(
	ctx context.Context, q Queryer, issueKey, target, inReplyTo *string,
) (MessageReplyParent, error) {
	if inReplyTo == nil {
		return MessageReplyParent{}, nil
	}
	invalid := Errorf(apicode.MessageInput, "in_reply_to must identify a message on this issue")
	if issueKey == nil {
		invalid = ErrReplyParentOutsideConversation
	}
	if strings.TrimSpace(*inReplyTo) == "" {
		return MessageReplyParent{}, invalid
	}
	if !isRowID(*inReplyTo) {
		return MessageReplyParent{}, invalid
	}
	var parent MessageReplyParent
	var parentBody string
	var err error
	if issueKey != nil {
		err = q.QueryRow(ctx, `
			select body, target, in_reply_to::text, deleted_at is not null from messages where id = $1 and issue_key = $2
		`, *inReplyTo, *issueKey).Scan(&parentBody, &parent.Target, &parent.InReplyTo, &parent.Deleted)
	} else {
		if target == nil {
			return MessageReplyParent{}, invalid
		}
		err = q.QueryRow(ctx, `
			with recursive thread as (
				select id, body, issue_key, target, in_reply_to, deleted_at, 0 as depth from messages where id = $1
				union all
				select m.id, m.body, m.issue_key, m.target, m.in_reply_to, m.deleted_at, t.depth + 1
				from messages m join thread t on m.id = t.in_reply_to
			)
			select
				(select body from thread where depth = 0),
				(select target from thread where depth = 0),
				(select in_reply_to::text from thread where depth = 0),
				(select deleted_at is not null from thread where depth = 0),
				id::text
			from thread
			where in_reply_to is null and issue_key is null and target = $2
			  and not exists (select 1 from thread where issue_key is not null)
		`, *inReplyTo, *target).Scan(&parentBody, &parent.Target, &parent.InReplyTo, &parent.Deleted, &parent.RootID)
	}
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return MessageReplyParent{}, invalid
		}
		return MessageReplyParent{}, err
	}
	parent.ID = *inReplyTo
	parent.ReplyBody = MessageReplyPreview(parentBody)
	return parent, nil
}

type MessageReplyThread struct {
	ReplyBody    string
	ThreadTarget string
}

func (t MessageReplyThread) Payload(
	message model.Message,
	changes model.ReferenceChanges,
) model.MessageEventPayload {
	payload := model.MessageEventPayload{
		Message:                 message,
		ReferenceChangesPayload: model.NewReferenceChangesPayload(changes),
		ReplyBody:               t.ReplyBody,
		ThreadTarget:            t.ThreadTarget,
	}
	payload.Body, payload.BodyTruncated = model.EventBody(message.Body)
	return payload
}

const MessageThreadCTE = `
		with recursive thread as (
			select id, target, in_reply_to from messages where id = $1
			union all
			select m.id, m.target, m.in_reply_to from messages m join thread t on m.id = t.in_reply_to
		)`

func threadRootDelivery(ctx context.Context, tx pgx.Tx, inReplyTo string) (*string, string, error) {
	var target *string
	var delivery *string
	err := tx.QueryRow(ctx, MessageThreadCTE+`
		select
			(select target from thread where in_reply_to is null),
			(select d.delivery from message_deliveries d join thread t on d.message_id = t.id
			 order by d.created_at desc, d.attempt desc limit 1)
	`, inReplyTo).Scan(&target, &delivery)
	if err != nil {
		return nil, "", err
	}
	if target == nil {
		return nil, "", nil
	}
	if delivery == nil {
		return target, "steer", nil
	}
	return target, *delivery, nil
}

func replyThreadTarget(ctx context.Context, tx pgx.Tx, parent MessageReplyParent) (string, error) {
	if parent.InReplyTo == nil {
		return MessageTarget(parent.Target), nil
	}
	var rootTarget *string
	if err := tx.QueryRow(ctx, MessageThreadCTE+`
		select (select target from thread where in_reply_to is null)
	`, parent.ID).Scan(&rootTarget); err != nil {
		return "", err
	}
	return MessageTarget(rootTarget), nil
}

func MessageTarget(target *string) string {
	if target == nil {
		return ""
	}
	return *target
}

func (s *Server) RefuseNamedConversationSession(ctx context.Context, q Queryer, caller model.Actor, session string) error {
	if CredentialProvesSession(caller) && caller.ID == session {
		return nil
	}
	return refuseSessionOfAnotherPerson(ctx, q, caller.Owner, session)
}

func (s *Server) HydrateMessageThreadRows(ctx context.Context, q Queryer, who model.Actor, roots []model.Message) (map[string][]model.MessageDelivery, map[string][]model.Message, error) {
	rootIDs := make([]string, len(roots))
	for index, root := range roots {
		rootIDs[index] = root.ID
	}
	deliveries, err := s.LoadMessageDeliveries(ctx, q, rootIDs)
	if err != nil {
		return nil, nil, err
	}
	replies, scopes, err := s.LoadMessageReplyChains(ctx, q, rootIDs, who)
	if err != nil {
		return nil, nil, err
	}
	if err := HydrateThreadReplyBlocks(ctx, q, who, roots, replies); err != nil {
		return nil, nil, err
	}
	NameMessageScopes(roots, replies, scopes)
	return deliveries, replies, nil
}

func NameMessageScopes(roots []model.Message, chains map[string][]model.Message, scopes map[string]commentScopes) {
	name := func(message *model.Message) {
		scope := scopes[message.ID]
		message.Scope = scope.body
		if message.ReplyBlock != nil {
			message.ReplyBlock.Scope = scope.block
		}
	}
	for index := range roots {
		name(&roots[index])
		chain := chains[roots[index].ID]
		for reply := range chain {
			name(&chain[reply])
		}
	}
}

const (
	messageByIDSQL = `
		select ` + MessageColumns + `
		from messages where id = $1`
	issueMessageByIDSQL = messageByIDSQL + " and issue_key = $2"
)

func (s *Server) LoadMessage(ctx context.Context, q Queryer, issueKey, id string) (model.Message, error) {
	if issueKey != "" {
		return ScanMessage(q.QueryRow(ctx, issueMessageByIDSQL, id, issueKey))
	}
	return ScanMessage(q.QueryRow(ctx, messageByIDSQL, id))
}

func insertedMessage(id string, issueKey *string, author []byte, input CreateMessageInput, createdAt time.Time) (model.Message, error) {
	message := model.Message{
		ID: id, IssueKey: issueKey, Body: input.Body, Target: input.Target, CreatedAt: createdAt,
		Deliveries: []model.MessageDelivery{},
	}
	if input.InReplyTo != nil {
		parent, err := uuid.Parse(*input.InReplyTo)
		if err != nil {
			return model.Message{}, fmt.Errorf("message in_reply_to: %w", err)
		}
		message.InReplyTo = new(parent.String())
	}
	if err := json.Unmarshal(author, &message.Author); err != nil {
		return model.Message{}, fmt.Errorf("decode message author: %w", err)
	}
	return message, nil
}

const MessageColumns = `id::text, issue_key, author, body, target, in_reply_to::text, broadcast_id::text, created_at, replies_to_block, edited_at, deleted_at, deleted_by`

func ScanMessage(row pgx.Row, extra ...any) (model.Message, error) {
	var message model.Message
	var author, deletedBy []byte
	var deletedAt *time.Time
	dest := append([]any{
		&message.ID, &message.IssueKey, &author, &message.Body, &message.Target, &message.InReplyTo, &message.BroadcastID, &message.CreatedAt, &message.RepliesToBlock,
		&message.EditedAt, &deletedAt, &deletedBy,
	}, extra...)
	if err := row.Scan(dest...); err != nil {
		return model.Message{}, err
	}
	if err := json.Unmarshal(author, &message.Author); err != nil {
		return model.Message{}, fmt.Errorf("decode message author: %w", err)
	}
	var err error
	if message.DeletedAt, message.DeletedBy, err = model.DeletedPostMark(deletedAt, deletedBy); err != nil {
		return model.Message{}, err
	}
	message.Deliveries = []model.MessageDelivery{}
	return message, nil
}

func (s *Server) LoadMessageReplyChains(ctx context.Context, q Queryer, seedIDs []string, who model.Actor) (map[string][]model.Message, map[string]commentScopes, error) {
	chains := make(map[string][]model.Message, len(seedIDs))
	for _, id := range seedIDs {
		chains[id] = []model.Message{}
	}
	if len(seedIDs) == 0 {
		return chains, nil, nil
	}
	credential, err := CredentialArgumentIn(ctx)
	if err != nil {
		return nil, nil, err
	}
	rows, err := q.Query(ctx, messageReplyChainsQuery, seedIDs, refs.VisibilityArg(who), credential)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var replyIDs []string
	scopes := make(map[string]commentScopes, len(seedIDs))
	var seedID string
	var seed bool
	var body, block *string
	for rows.Next() {
		message, err := ScanMessage(rows, &seedID, &seed, &body, &block)
		if err != nil {
			return nil, nil, err
		}
		scopes[message.ID] = commentScopes{body: model.ScopeNamed(body), block: model.ScopeNamed(block)}
		if seed {
			continue
		}
		chains[seedID] = append(chains[seedID], message)
		replyIDs = append(replyIDs, message.ID)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	rows.Close()
	deliveries, err := s.LoadMessageDeliveries(ctx, q, replyIDs)
	if err != nil {
		return nil, nil, err
	}
	for _, chain := range chains {
		for index := range chain {
			chain[index].Deliveries = deliveries[chain[index].ID]
		}
	}
	return chains, scopes, nil
}

const replyVisibility = `(select arg from reply_visibility)`

var directMessageReadableQuery = `
	with reply_visibility as materialized (select ` + access.ResolveArgumentSQL("$2") + ` as arg)
	select not ` + access.ViewerFlag(replyVisibility, "private") + ` or ` + access.MessageClause("m", replyVisibility) + `
	from messages m where m.id = $1`

// A reply that the caller may not read is left out after the walk, so that one below it stays.
var messageReplyChainsQuery = `
		with recursive replies as (
			select id, issue_key, author, body, target, in_reply_to, broadcast_id, created_at, replies_to_block, edited_at, deleted_at, deleted_by, in_reply_to as seed_id
			from messages where in_reply_to = any($1::uuid[])
			union all
			select m.id, m.issue_key, m.author, m.body, m.target, m.in_reply_to, m.broadcast_id, m.created_at, m.replies_to_block, m.edited_at, m.deleted_at, m.deleted_by, r.seed_id
			from replies r
			join lateral (
				select m.id, m.issue_key, m.author, m.body, m.target, m.in_reply_to, m.broadcast_id, m.created_at, m.replies_to_block, m.edited_at, m.deleted_at, m.deleted_by
				from messages m where m.in_reply_to = r.id
				offset 0
			) m on true
		),
		listed as (
			select replies.*, false as seed from replies
			union all
			select id, issue_key, author, ''::text, target, in_reply_to, broadcast_id, created_at, replies_to_block, edited_at, deleted_at, deleted_by, id, true
			from messages where id = any($1::uuid[])
		),
		reply_visibility as materialized (select ` + access.ResolveArgumentSQL("$3") + ` as arg)
		select ` + MessageColumns + `, seed_id::text, seed,
		       ` + refs.ScopeColumn("message", "listed.id", "$2") + `,
		       ` + refs.ReplyBlockScopeColumn("listed.replies_to_block", "$2") + `
		from listed
		where seed or not ` + access.ViewerFlag(replyVisibility, "private") + ` or ` + access.MessageClause("listed", replyVisibility) + `
		order by created_at, id
	`
