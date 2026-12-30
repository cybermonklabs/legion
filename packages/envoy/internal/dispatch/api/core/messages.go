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
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/contracts"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/writequeue"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/accessrule"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const maxMessageReplyPreview16 = 160

type CreateMessageInput struct {
	Body           string                                             `json:"body" required:"true"`
	InReplyTo      *string                                            `json:"in_reply_to"`
	InReplyToBlock *string                                            `json:"in_reply_to_block"`
	Quote          *string                                            `json:"quote"`
	Occurrence     *int                                               `json:"occurrence"`
	Target         *string                                            `json:"target"`
	InheritTarget  bool                                               `json:"inherit_target,omitempty"`
	Delivery       *string                                            `json:"delivery"`
	Urgency        *string                                            `json:"urgency"`
	Actor          *model.Actor                                       `json:"actor"`
	NotifyAssignee bool                                               `json:"notify_assignee,omitempty" description:"Notify the issue assignee who can read the issue, or the project default assignee. Only the issue project's daemon can request this on a new unaddressed message."`
	SendRequestKey *string                                            `json:"-" dispatch:"private"`
	LiveView       bool                                               `json:"-" dispatch:"private"`
	ReturnPending  bool                                               `json:"-" dispatch:"private"`
	SearchIntake   bool                                               `json:"-" dispatch:"private"`
	MentionPeople  *[]string                                          `json:"-" dispatch:"private"`
	RecordWith     func(b *store.WriteBatch, messageID string)        `json:"-" dispatch:"private"`
	BeforeCommit   func(context.Context, pgx.Tx, model.Message) error `json:"-" dispatch:"private"`
}

type MessageRecovery struct {
	MessageID      string `json:"message_id"`
	CommentID      string `json:"comment_id,omitempty"`
	Delivery       string `json:"delivery"`
	LiveView       bool   `json:"live_view,omitempty"`
	NotifyAssignee bool   `json:"notify_assignee,omitempty"`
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

func (s *Server) CreateStoredMessage(
	ctx context.Context,
	chosenID string,
	issueKey *string,
	input CreateMessageInput,
	delivery string,
	connectedOnly bool,
	actor model.Actor,
) (model.Message, *WriteAdvice, error) {
	tx, err := s.Begin(ctx)
	if err != nil {
		return model.Message{}, nil, err
	}
	defer tx.Rollback(ctx)
	var status string
	if issueKey != nil {
		status, err = s.LockIssue(ctx, tx, *issueKey)
		if err != nil {
			return model.Message{}, nil, err
		}
	}
	parent, err := LoadMessageReplyParent(ctx, tx, issueKey, input.Target, input.InReplyTo)
	if err != nil {
		return model.Message{}, nil, err
	}
	if err := WithdrawnMessageRefusal(parent.Deleted); err != nil {
		return model.Message{}, nil, err
	}
	var block *NamedBlock
	var parentRepair refs.ItemRepair
	if input.InReplyToBlock != nil {
		if parentRepair, block, err = s.PlanReplyBlock(ctx, tx, actor, refs.ItemMessage, parent.ID, *input.InReplyToBlock, "in_reply_to_block", apicode.InvalidMessage, input.Quote, input.Occurrence); err != nil {
			return model.Message{}, nil, err
		}
		parent.ReplyBody = MessageReplyPreview(block.Excerpt)
	}
	thread := MessageReplyThread{ReplyBody: parent.ReplyBody}
	if input.InReplyTo != nil {
		if input.Target == nil && actor.Kind == "user" {
			rootTarget, inheritedDelivery, err := threadRootDelivery(ctx, tx, *input.InReplyTo)
			if err != nil {
				return model.Message{}, nil, err
			}
			delivery = inheritedDelivery
			input.Target = rootTarget
			thread = MessageReplyThread{
				ReplyBody:       parent.ReplyBody,
				ThreadTarget:    MessageTarget(rootTarget),
				InheritedTarget: rootTarget != nil,
			}
		} else {
			thread, err = parent.Thread(ctx, tx)
			if err != nil {
				return model.Message{}, nil, err
			}
			thread.InheritedTarget = input.InheritTarget && thread.ThreadTarget != "" && thread.ThreadTarget == MessageTarget(input.Target)
		}
	}
	author, err := json.Marshal(actor)
	if err != nil {
		return model.Message{}, nil, err
	}
	var messageID string
	var createdAt time.Time
	if err := tx.QueryRow(ctx, `select coalesce(nullif($1, ''), gen_random_uuid()::text), now()`, chosenID).Scan(&messageID, &createdAt); err != nil {
		return model.Message{}, nil, err
	}
	eventType := "message.created"
	if input.InReplyTo != nil {
		eventType = "message.answered"
	}
	var logins *events.Logins
	var advice *WriteAdvice
	root := parent.RootID
	if issueKey != nil {
		root, err = MessageThreadRoot(ctx, tx, messageID, input.InReplyTo)
		if err != nil {
			return model.Message{}, nil, err
		}
		if !input.NotifyAssignee {
			logins = events.ThreadLoginsOf(root)
		}
		advice = s.WriteAdvice(
			ctx, tx, RouteName(ctx), *issueKey, actor, adviceAsks{}, status, eventType, false,
		)
	}
	message, err := insertedMessage(messageID, issueKey, author, input, createdAt)
	if err != nil {
		return model.Message{}, nil, err
	}
	message.RepliesToBlock = block.NodeID()
	message.ReplyBlock = block.ReplyBlock(issueKey, "", "")
	var directLogins []string
	if issueKey == nil {
		if directLogins, err = directThreadLogins(ctx, tx, message); err != nil {
			return model.Message{}, nil, err
		}
	}
	cites := issueKey != nil
	var referenceChanges model.ReferenceChanges
	var indexWrite writequeue.Step
	if !cites && input.InReplyTo == nil && chosenID == "" {
		plan, err := refs.PlanNewItemIndex(refs.ItemMessage, input.Body, s.Deps.Origins, nil)
		if err != nil {
			return model.Message{}, nil, err
		}
		indexWrite = func(b *store.WriteBatch) error {
			plan.For(messageID, createdAt).Queue(b)
			return nil
		}
	} else {
		referenceChanges, indexWrite, err = s.PlanPendingItem(
			ctx, tx, actor, refs.ItemMessage, messageID, input.Body, refs.PendingSource{IssueKey: issueKey}, createdAt, cites, nil,
		)
		if err != nil {
			return model.Message{}, nil, err
		}
	}
	messageNode, err := PlanMessageNode(ctx, tx, messageID, issueKey, input.InReplyTo, actor, input.Target, createdAt)
	if err != nil {
		return model.Message{}, nil, err
	}
	var marksAgentRead bool
	var login string
	if chosenID == "" && input.InReplyTo != nil && issueKey == nil {
		login = DirectPersonLogin(actor)
		marksAgentRead = login != "" && slices.Contains(directLogins, login)
		if marksAgentRead {
			if err := LockPersonMarks(ctx, tx, login, MarksBesideTheInbox); err != nil {
				return model.Message{}, nil, err
			}
		}
	}
	quote, occurrence := ReplyQuote(message.ReplyBlock)
	var event model.Event
	mention := inbox.MentionWrite{ThreadID: root, Kind: "message", ItemKind: "message", IssueKey: issueKey, ID: messageID, At: createdAt, Author: actor}
	var mentionTargets []string
	if !input.NotifyAssignee && input.MentionPeople != nil {
		mentionTargets, err = VisiblePersonMentions(ctx, tx, mention, bodyPersonMentions(input.Body, s.Deps.Origins), nil)
		if err != nil {
			return model.Message{}, nil, err
		}
	}
	var attempt model.MessageDelivery
	var intentIDs []string
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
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
		if input.NotifyAssignee {
			queueIssueAssigneeInbox(b, *issueKey, messageID, createdAt)
		} else if len(mentionTargets) != 0 {
			inbox.RecordMentions(b, mention, mentionTargets, nil, mentionedPeople(input.MentionPeople))
		}
		if input.SendRequestKey != nil {
			b.Queue("", `
				insert into message_send_request_keys (message_id, send_request_key) values ($1, $2)
			`, messageID, *input.SendRequestKey)
		}
		if err := QueueRequestKeyRecovery(ctx, b, MessageRecovery{
			MessageID: messageID, Delivery: delivery, LiveView: input.LiveView,
			NotifyAssignee: input.NotifyAssignee,
		}); err != nil {
			return err
		}
		if marksAgentRead {
			b.Queue("mark the writer's Agent thread read", ownAgentReplyMarksRead, login, actor.ID, nil, root)
		}
		if err := indexWrite(b); err != nil {
			return err
		}
		payload := thread.Payload(message, referenceChanges)
		payload.ThreadLogins = directLogins
		stamped := ""
		if issueKey != nil {
			stamped = "message"
		}
		if err := s.QueueLoggedEventOn(b, MessageEvent(message, eventType, actor, payload), logins, stamped, message.ID, func(appended model.Event) {
			event = appended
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
				attempt, err = ScanMessageDelivery(row)
				return err
			})
			reason := model.IntentReasonDirect
			if input.SearchIntake {
				reason = model.IntentReasonSearchIntake
			}
			QueueLatestEventDeliveryIntent(b, DeliveryIntentInsert{
				PostKind:      model.IntentPostMessage,
				PostID:        messageID,
				Target:        *message.Target,
				Attempt:       1,
				EventOwner:    MessageEventOwnerKey(message, *message.Target),
				Addressee:     IntentAddressee(*message.Target),
				Reason:        reason,
				Delivery:      delivery,
				ConnectedOnly: connectedOnly,
				DedupeID:      model.MessageIdempotencyKey(messageID, delivery),
			}, &intentIDs)
		}
		if input.RecordWith != nil {
			input.RecordWith(b, messageID)
		}
		return nil
	}); err != nil {
		return model.Message{}, nil, err
	}
	if message.Target != nil && s.BeforeDeliveryCommit != nil {
		if err := s.BeforeDeliveryCommit(ctx, tx, DeliveryWrite{
			PostKind:  model.IntentPostMessage,
			PostID:    messageID,
			IntentIDs: intentIDs,
		}); err != nil {
			return model.Message{}, nil, err
		}
	}
	if input.BeforeCommit != nil {
		if err := input.BeforeCommit(ctx, tx, message); err != nil {
			return model.Message{}, nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return model.Message{}, nil, err
	}
	s.Publish(ctx, event)
	if event.Payload.(model.MessageEventPayload).BodyTruncated {
		s.StoreBodyDisplayTrees(ctx, message.ID, input.Body)
	}
	if message.Target != nil {
		message.Deliveries = []model.MessageDelivery{attempt}
		write := DeliveryWrite{PostKind: model.IntentPostMessage, PostID: messageID, IntentIDs: intentIDs}
		if input.ReturnPending {
			s.runAfterDeliveryCommit(ctx, write)
			return message, advice, nil
		}
		s.AwaitRelayOutcome(ctx, write, intentIDs,
			func(ctx context.Context) (bool, error) {
				settled, err := LoadMessageDeliveryAttempt(ctx, s.Deps.Store.Pool, messageID, attempt.Attempt)
				if err != nil {
					return false, err
				}
				message.Deliveries = []model.MessageDelivery{settled}
				return settled.State != model.DeliveryStatePending, nil
			})
	}
	return message, advice, nil
}

func MessageEvent(message model.Message, eventType string, actor model.Actor, payload any) model.Event {
	if message.IssueKey != nil {
		return IssueOwner(*message.IssueKey).Event(eventType, actor, payload)
	}
	return model.Event{Type: eventType, Actor: actor, Payload: payload}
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

func queueIssueAssigneeInbox(b *store.WriteBatch, issue, message string, at time.Time) {
	b.Queue("notify the issue assignee", `
		insert into user_threads (login, thread_id, kind, project_key, issue_key, read_through, replied_at,
		                          last_reply_id, assignee_enrollment_private)
		select person.email, $2::uuid, 'message', p.key, i.key, $3::timestamptz - interval '1 microsecond',
		       $3::timestamptz, $2::uuid, true
		from issues i join projects p on p.key = i.project_key
		cross join lateral (values (i.assignee, 1), (p.default_assignee, 2)) recipient(login, precedence)
		join people person on person.email = recipient.login
		where i.key = $1 and `+accessrule.PersonSeesProjectSQL("person.email", "person.member_kind", "p")+`
		order by recipient.precedence limit 1
	`, issue, message, at).Exec(func(inserted pgconn.CommandTag) error {
		if inserted.RowsAffected() == 0 {
			return Errorf(apicode.InvalidMessage, "neither the issue assignee nor the project default is reachable")
		}
		return nil
	})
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
	return value == "low" || value == "med" || value == "high" || value == "blocking"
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

func LoadMessageReplyParent(
	ctx context.Context, q Queryer, issueKey, target, inReplyTo *string,
) (MessageReplyParent, error) {
	if inReplyTo == nil {
		return MessageReplyParent{}, nil
	}
	invalid := Errorf(apicode.MessageInput, "in_reply_to must identify a message on this issue")
	if issueKey == nil {
		invalid = Errorf(apicode.MessageInput, "in_reply_to must identify a message of this session's conversation")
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
	ReplyBody       string
	ThreadTarget    string
	InheritedTarget bool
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
		InheritedTarget:         t.InheritedTarget,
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
	replies, scopes, err := s.LoadMessageReplyChains(ctx, q, rootIDs, &who)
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

func (s *Server) LoadMessageReplyChains(ctx context.Context, q Queryer, seedIDs []string, scopeFor *model.Actor) (map[string][]model.Message, map[string]commentScopes, error) {
	chains := make(map[string][]model.Message, len(seedIDs))
	for _, id := range seedIDs {
		chains[id] = []model.Message{}
	}
	if len(seedIDs) == 0 {
		return chains, nil, nil
	}
	query, arguments := messageReplyChainsQuery, []any{seedIDs}
	if scopeFor != nil {
		query, arguments = scopedMessageReplyChainsQuery, append(arguments, refs.VisibilityArg(*scopeFor))
	}
	rows, err := q.Query(ctx, query, arguments...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var replyIDs []string
	var scopes map[string]commentScopes
	if scopeFor != nil {
		scopes = make(map[string]commentScopes, len(seedIDs))
	}
	var seedID string
	var seed bool
	var body, block *string
	extra := []any{&seedID}
	if scopeFor != nil {
		extra = append(extra, &seed, &body, &block)
	}
	for rows.Next() {
		message, err := ScanMessage(rows, extra...)
		if err != nil {
			return nil, nil, err
		}
		if scopeFor != nil {
			scopes[message.ID] = commentScopes{body: model.ScopeNamed(body), block: model.ScopeNamed(block)}
			if seed {
				continue
			}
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

const messageReplyChainsRelation = `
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
		)`

const messageReplyChainsQuery = messageReplyChainsRelation + `
		select ` + MessageColumns + `, seed_id::text
		from replies
		order by created_at, id
	`

var scopedMessageReplyChainsQuery = messageReplyChainsRelation + `,
		listed as (
			select replies.*, false as seed from replies
			union all
			select id, issue_key, author, ''::text, target, in_reply_to, broadcast_id, created_at, replies_to_block, edited_at, deleted_at, deleted_by, id, true
			from messages where id = any($1::uuid[])
		)
		select ` + MessageColumns + `, seed_id::text, seed,
		       ` + refs.ScopeColumn("message", "listed.id", "$2") + `,
		       ` + refs.ReplyBlockScopeColumn("listed.replies_to_block", "$2") + `
		from listed
		order by created_at, id
	`
