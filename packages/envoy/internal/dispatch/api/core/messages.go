package core

import (
	"context"

	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/access"

<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// RefuseUnreadDirectMessage answers hidden where the admitted caller may not read the direct message id. A caller who sees every
// row may.
func RefuseUnreadDirectMessage(ctx context.Context, q Queryer, id string, hidden error) error {
	credential, err := CredentialArgumentIn(ctx)
=======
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
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
	if err != nil {
		return err
	}
	var reads bool
	var reader []byte
	if err := q.QueryRow(ctx, directMessageReadableQuery, id, credential).Scan(&reads, &reader); err != nil {
		return fmt.Errorf("read whether the caller may read direct message %s: %w", id, err)
	}
	if err := access.KeepArgument(ctx, reader); err != nil {
		return err
	}
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
	if !reads {
		return hidden
=======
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
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
	}
	return nil
}

const MessageThreadCTE = `
		with recursive thread as (
			select id, target, in_reply_to from messages where id = $1
			union all
			select m.id, m.target, m.in_reply_to from messages m join thread t on m.id = t.in_reply_to
		)`

func (s *Server) RefuseNamedConversationSession(ctx context.Context, q Queryer, caller model.Actor, session string) error {
	if CredentialProvesSession(caller) && caller.ID == session {
		return nil
	}
	return refuseSessionOfAnotherPerson(ctx, q, caller.Owner, session)
}

const ReplyVisibility = `(select arg from reply_visibility)`

var directMessageReadableQuery = `
	with reply_visibility as materialized (select ` + access.ResolveArgumentSQL("$2") + ` as arg)
	select ` + access.EveryRowSeen(ReplyVisibility) + ` or ` + access.MessageClause("m", ReplyVisibility) + `, ` + ReplyVisibility + `
	from messages m where m.id = $1`
