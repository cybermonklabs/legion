package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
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
	"github.com/sjawhar/envoy/internal/dispatch/webcaps"
)

const maxMessageReplyPreview16 = 160

type createMessageInput struct {
	Body           string       `json:"body" required:"true"`
	InReplyTo      *string      `json:"in_reply_to"`
	InReplyToBlock *string      `json:"in_reply_to_block"`
	Quote          *string      `json:"quote"`
	Occurrence     *int         `json:"occurrence"`
	Target         *string      `json:"target"`
	InheritTarget  bool         `json:"inherit_target,omitempty"`
	Delivery       *string      `json:"delivery"`
	Urgency        *string      `json:"urgency"`
	Actor          *model.Actor `json:"actor"`
	NotifyAssignee bool         `json:"notify_assignee,omitempty" description:"Notify the issue assignee who can read the issue, or the project default assignee. Only the issue project's daemon can request this on a new unaddressed message."`
	sendRequestKey *string
	liveView       bool
	returnPending  bool
	searchIntake   bool
	mentionPeople  *[]string
	recordWith     func(b *store.WriteBatch, messageID string)
}

type messageRead struct {
	Message         shapedMessage   `json:"message"`
	Replies         []shapedMessage `json:"replies"`
	ReplacedSession string          `json:"replaced_session,omitempty"`
}

type agentConversationMessage struct {
	shapedMessage
	SendRequestKey *string `json:"send_request_key,omitempty" description:"The request key of a direct Send, returned only to its author acting as themselves."`
}

type agentConversationRead struct {
	Message agentConversationMessage   `json:"message"`
	Replies []agentConversationMessage `json:"replies"`
	Unread  bool                       `json:"unread,omitempty"`
}

func (s *server) createMessage(w http.ResponseWriter, r *http.Request) {
	actor, human, ok := s.admittedCaller(w, r)
	if !ok {
		return
	}
	var input createMessageInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.postIssueMessage(w, r, actor, human, input)
}

func (s *server) postIssueMessage(w http.ResponseWriter, r *http.Request, actor model.Actor, human bool, input createMessageInput) {
	var err error
	if !human {
		if actor, err = s.bearerSessionActor(r, actor, input.Actor); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	delivery, err := validateCreateMessage(&input)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	issueKey := r.PathValue("key")
	if input.NotifyAssignee {
		if !s.authorizeAssigneeMessage(w, r, input.Actor) {
			return
		}
		if input.InReplyTo != nil || input.Target != nil || input.Delivery != nil {
			writeError(w, r, apicode.MessageInput, "notify_assignee requires a new message without a target or delivery")
			return
		}
	}
	if err := s.refuseMissingIssueOnPool(r.Context(), issueKey); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var people []string
	input.mentionPeople = &people
	message, advice, err := s.createStoredMessage(r.Context(), "", &issueKey, input, delivery, false, actor)
	if err != nil {
		var rejected *pgconn.PgError
		if input.searchIntake && errors.As(err, &rejected) && rejected.ConstraintName == "search_intake_relay_ready" {
			s.searchIntakeRelayRefusals.Inc()
			writeError(w, r, apicode.EnvoyUnavailable, "the search intake relay is not ready; retry the message")
			return
		}
		s.writeHandlerError(w, r, err)
		return
	}
	if input.NotifyAssignee {
		w = assigneeReceiptWriter(w)
	}
	WriteJSON(w, http.StatusCreated, withAdvice(issueMessageResponse{
		shapedMessage: newShapedMessage(message, wantsDisplayTrees(r)), People: people,
		NotifyAssignee: input.NotifyAssignee,
	}, advice))
}

func (s *server) authorizeAssigneeMessage(w http.ResponseWriter, r *http.Request, actor *model.Actor) bool {
	writer, err := s.requestWriter(r, actor)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	if !writer.provesProjectDaemon(legionProjectOf(r.PathValue("key"))) {
		writeError(w, r, apicode.MessageInput, "only the issue project's daemon can notify its assignee")
		return false
	}
	return true
}

func (s *server) issueMessageKeyLogin(w http.ResponseWriter, r *http.Request, limit routeBodyLimit, login string) (string, bool) {
	var input createMessageInput
	if decoded, ok := decodedV2(r); ok && decoded.bodyRead {
		input, _ = decoded.body.(createMessageInput)
	} else if r.Body != nil && r.Body != http.NoBody && jsonContentTypeRefusal(r) == nil {
		raw, err := readBounded(r, limit)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return "", false
		}
		r.Body = io.NopCloser(bytes.NewReader(raw))
		if json.Unmarshal(raw, &input) != nil {
			return login, true
		}
	}
	if !input.NotifyAssignee {
		return login, true
	}
	if !s.authorizeAssigneeMessage(w, r, input.Actor) {
		return "", false
	}
	return "assignee-message:" + legionProjectOf(r.PathValue("key")), true
}

func assigneeReceiptWriter(w http.ResponseWriter) http.ResponseWriter {
	if routing, ok := w.(*writeRecipientWriter); ok {
		return routing.Unwrap()
	}
	return w
}

var errMessageAssigneeUnreachable = errorf(apicode.InvalidMessage, "neither the issue assignee nor the project default is reachable")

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
			return errMessageAssigneeUnreachable
		}
		return nil
	})
}

type createAgentMessageInput struct {
	Body           string  `json:"body" required:"true"`
	Delivery       string  `json:"delivery" required:"true"`
	InReplyTo      *string `json:"in_reply_to"`
	InReplyToBlock *string `json:"in_reply_to_block"`
	Quote          *string `json:"quote"`
	Occurrence     *int    `json:"occurrence"`
	ConnectedOnly  bool    `json:"connected_only"`
}

func (s *server) createAgentMessage(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	var input createAgentMessageInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.sendAgentMessage(w, r, actor, input)
}

func hasLiveViewMessageSource(r *http.Request) bool {
	return slices.Equal(r.Header.Values(contracts.DispatchMessageSourceHeader), []string{contracts.DispatchLiveViewMessageSource})
}

func (s *server) sendAgentMessage(w http.ResponseWriter, r *http.Request, actor model.Actor, input createAgentMessageInput) {
	target := "session:" + r.PathValue("session_id")
	messageInput := createMessageInput{
		Body: input.Body, InReplyTo: input.InReplyTo, InReplyToBlock: input.InReplyToBlock,
		Quote: input.Quote, Occurrence: input.Occurrence, Target: &target, Delivery: &input.Delivery,
		liveView:      hasLiveViewMessageSource(r),
		returnPending: actor.Act == nil && webcaps.RequestHasCapability(r, contracts.WebCapabilitySendAtCommit),
	}
	delivery, err := validateCreateMessage(&messageInput)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if claim, ok := r.Context().Value(requestKeyClaimKey{}).(requestKeyClaim); ok &&
		ownsSendRequestKey(actor, model.Actor{Kind: "user", ID: claim.login}) {
		messageInput.sendRequestKey = &claim.key
	}
	message, _, err := s.createStoredMessage(r.Context(), "", nil, messageInput, delivery, input.ConnectedOnly, actor)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	noteAgentSend(r.Context(), &message)
	accesslog.NoteDirectMessage(r.Context(), message.ID, messageInput.liveView)
	WriteJSON(w, http.StatusCreated, newShapedMessage(message, wantsDisplayTrees(r)))
}

func noteAgentSend(ctx context.Context, message *model.Message) {
	if len(message.Deliveries) != 0 {
		attempt := &message.Deliveries[0]
		if attempt.Attempt == 1 && model.DeliveryTaken(attempt.State) && attempt.EnvelopeID != nil {
			accesslog.NoteDirectSend(ctx, message.ID, *attempt.EnvelopeID)
			return
		}
	}
	accesslog.NoteDirectSend(ctx, message.ID, "")
}

type messageRecovery struct {
	MessageID      string `json:"message_id"`
	CommentID      string `json:"comment_id,omitempty"`
	Delivery       string `json:"delivery"`
	LiveView       bool   `json:"live_view,omitempty"`
	NotifyAssignee bool   `json:"notify_assignee,omitempty"`
}

func (s *server) recoveredMessage(ctx context.Context, who model.Actor, point messageRecovery) (model.Message, error) {
	if point.MessageID == "" && point.CommentID != "" {
		return model.Message{}, laterBuildRecovery()
	}
	message, err := s.loadMessage(ctx, s.deps.Store.Pool, "", point.MessageID)
	if errors.Is(err, pgx.ErrNoRows) && point.MessageID != "" {
		return model.Message{}, laterBuildRecovery()
	}
	if err != nil {
		return model.Message{}, err
	}
	if err := hydrateMessageReplyBlocks(ctx, s.deps.Store.Pool, who, &message); err != nil {
		return model.Message{}, err
	}
	if err := s.hydrateWrittenMessage(ctx, s.deps.Store.Pool, &message); err != nil {
		return model.Message{}, err
	}
	return message, nil
}

func laterBuildRecovery() error {
	return errorf(apicode.RecoveryUnreadable,
		"the write under this %s made a post this server does not read: send it again under the same key", contracts.IdempotencyKeyHeader)
}

func (s *server) replayAgentMessage(w http.ResponseWriter, r *http.Request, point messageRecovery, _ []byte) {
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	message, err := s.recoveredMessage(r.Context(), who, point)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	accesslog.NoteDirectMessage(r.Context(), message.ID, point.LiveView && hasLiveViewMessageSource(r))
	WriteJSON(w, http.StatusCreated, newShapedMessage(message, wantsDisplayTrees(r)))
}

func (s *server) replayIssueMessage(w http.ResponseWriter, r *http.Request, point messageRecovery, stored []byte) {
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	message, err := s.recoveredMessage(r.Context(), who, point)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if point.NotifyAssignee {
		s.writeRefreshed(w, r, http.StatusCreated, stored, issueMessageResponse{
			shapedMessage: newShapedMessage(message, wantsDisplayTrees(r)), NotifyAssignee: true,
		})
		return
	}
	s.writeRefreshed(w, r, http.StatusCreated, stored, message)
}

func (s *server) freshMessage(ctx context.Context, who model.Actor, id string) (model.Message, error) {
	pool := s.deps.Store.Pool
	message, err := s.loadMessage(ctx, pool, "", id)
	if err != nil {
		return model.Message{}, err
	}
	if err := hydrateMessageReplyBlocks(ctx, pool, who, &message); err != nil {
		return model.Message{}, err
	}
	if err := s.hydrateWrittenMessage(ctx, pool, &message); err != nil {
		return model.Message{}, err
	}
	return message, nil
}

func (s *server) rereadMessage(w http.ResponseWriter, r *http.Request, id string, status int, stored []byte) {
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	message, err := s.freshMessage(r.Context(), who, id)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.writeRefreshed(w, r, status, stored, message)
}

func (s *server) rereadMessageReply(w http.ResponseWriter, r *http.Request, id string, status int, stored []byte) {
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	reply, err := s.freshMessage(r.Context(), who, id)
	if errors.Is(err, pgx.ErrNoRows) {
		if !s.replayDefinitionAnswer(w, r, id, status, stored) {
			w.Header().Del(contracts.IdempotencyReplayedHeader)
			s.sendOnToTheLaterBuild(w, r)
		}
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.writeRefreshed(w, r, status, stored, newShapedMessage(reply, wantsDisplayTrees(r)))
}

func planMessageNode(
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
		if err := tx.QueryRow(ctx, messageThreadCTE+`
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

func (s *server) createStoredMessage(
	ctx context.Context,
	chosenID string,
	issueKey *string,
	input createMessageInput,
	delivery string,
	connectedOnly bool,
	actor model.Actor,
) (model.Message, *writeAdvice, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return model.Message{}, nil, err
	}
	defer tx.Rollback(ctx)
	var status string
	if issueKey != nil {
		status, err = s.lockIssue(ctx, tx, *issueKey)
		if err != nil {
			return model.Message{}, nil, err
		}
	}
	parent, err := loadMessageReplyParent(ctx, tx, issueKey, input.Target, input.InReplyTo)
	if err != nil {
		return model.Message{}, nil, err
	}
	if parent.Deleted {
		return model.Message{}, nil, deletedPostError(refs.ItemMessage)
	}
	var block *namedBlock
	var parentRepair refs.ItemRepair
	if input.InReplyToBlock != nil {
		if parentRepair, block, err = s.planReplyBlock(ctx, tx, actor, refs.ItemMessage, parent.ID, *input.InReplyToBlock, "in_reply_to_block", apicode.InvalidMessage, input.Quote, input.Occurrence); err != nil {
			return model.Message{}, nil, err
		}
		parent.ReplyBody = messageReplyPreview(block.excerpt)
	}
	thread := messageReplyThread{ReplyBody: parent.ReplyBody}
	if input.InReplyTo != nil {
		if input.Target == nil && actor.Kind == "user" {
			rootTarget, inheritedDelivery, err := threadRootDelivery(ctx, tx, *input.InReplyTo)
			if err != nil {
				return model.Message{}, nil, err
			}
			delivery = inheritedDelivery
			input.Target = rootTarget
			thread = messageReplyThread{
				ReplyBody:       parent.ReplyBody,
				ThreadTarget:    messageTarget(rootTarget),
				InheritedTarget: rootTarget != nil,
			}
		} else {
			thread, err = parent.thread(ctx, tx)
			if err != nil {
				return model.Message{}, nil, err
			}
			thread.InheritedTarget = input.InheritTarget && thread.ThreadTarget != "" && thread.ThreadTarget == messageTarget(input.Target)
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
	var advice *writeAdvice
	root := parent.RootID
	if issueKey != nil {
		root, err = messageThreadRoot(ctx, tx, messageID, input.InReplyTo)
		if err != nil {
			return model.Message{}, nil, err
		}
		if !input.NotifyAssignee {
			logins = events.ThreadLoginsOf(root)
		}
		advice = s.writeAdvice(
			ctx, tx, routeName(ctx), *issueKey, actor, adviceAsks{}, status, eventType, false,
		)
	}
	message, err := insertedMessage(messageID, issueKey, author, input, createdAt)
	if err != nil {
		return model.Message{}, nil, err
	}
	message.RepliesToBlock = block.nodeID()
	message.ReplyBlock = block.replyBlock(issueKey, "", "")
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
		plan, err := refs.PlanNewItemIndex(refs.ItemMessage, input.Body, s.deps.Origins, nil)
		if err != nil {
			return model.Message{}, nil, err
		}
		indexWrite = func(b *store.WriteBatch) error {
			plan.For(messageID, createdAt).Queue(b)
			return nil
		}
	} else {
		referenceChanges, indexWrite, err = s.planPendingItem(
			ctx, tx, actor, refs.ItemMessage, messageID, input.Body, refs.PendingSource{IssueKey: issueKey}, createdAt, cites, nil,
		)
		if err != nil {
			return model.Message{}, nil, err
		}
	}
	messageNode, err := planMessageNode(ctx, tx, messageID, issueKey, input.InReplyTo, actor, input.Target, createdAt)
	if err != nil {
		return model.Message{}, nil, err
	}
	var marksAgentRead bool
	var login string
	if chosenID == "" && input.InReplyTo != nil && issueKey == nil {
		login = directPersonLogin(actor)
		marksAgentRead = login != "" && slices.Contains(directLogins, login)
		if marksAgentRead {
			if err := lockPersonMarks(ctx, tx, login, marksBesideTheInbox); err != nil {
				return model.Message{}, nil, err
			}
		}
	}
	quote, occurrence := replyQuote(message.ReplyBlock)
	var event model.Event
	mention := inbox.MentionWrite{ThreadID: root, Kind: "message", ItemKind: "message", IssueKey: issueKey, ID: messageID, At: createdAt, Author: actor}
	var mentionTargets []string
	if !input.NotifyAssignee && input.mentionPeople != nil {
		mentionTargets, err = visiblePersonMentions(ctx, tx, mention, bodyPersonMentions(input.Body, s.deps.Origins), nil)
		if err != nil {
			return model.Message{}, nil, err
		}
	}
	var attempt model.MessageDelivery
	var intentIDs []string
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		if block != nil && (!marksAgentRead || parent.ID != root) {
			queueReplyParentMessageLock(b, parent.ID)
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
			inbox.RecordMentions(b, mention, mentionTargets, nil, mentionedPeople(input.mentionPeople))
		}
		if input.sendRequestKey != nil {
			b.Queue("", `
				insert into message_send_request_keys (message_id, send_request_key) values ($1, $2)
			`, messageID, *input.sendRequestKey)
		}
		if err := queueRequestKeyRecovery(ctx, b, messageRecovery{
			MessageID: messageID, Delivery: delivery, LiveView: input.liveView,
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
		payload := thread.payload(message, referenceChanges)
		payload.ThreadLogins = directLogins
		stamped := ""
		if issueKey != nil {
			stamped = "message"
		}
		if err := s.queueLoggedEventOn(b, messageEvent(message, eventType, actor, payload), logins, stamped, message.ID, func(appended model.Event) {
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
				returning `+messageDeliveryColumns,
				messageID, delivery, author, input.Urgency, model.ConnectedOnlyColumn(connectedOnly),
			).QueryRow(func(row pgx.Row) error {
				var err error
				attempt, err = scanMessageDelivery(row)
				return err
			})
			reason := model.IntentReasonDirect
			if input.searchIntake {
				reason = model.IntentReasonSearchIntake
			}
			queueLatestEventDeliveryIntent(b, deliveryIntentInsert{
				postKind:      model.IntentPostMessage,
				postID:        messageID,
				target:        *message.Target,
				attempt:       1,
				eventOwner:    messageEventOwnerKey(message, *message.Target),
				addressee:     intentAddressee(*message.Target),
				reason:        reason,
				delivery:      delivery,
				connectedOnly: connectedOnly,
				dedupeID:      model.MessageIdempotencyKey(messageID, delivery),
			}, &intentIDs)
		}
		if input.recordWith != nil {
			input.recordWith(b, messageID)
		}
		return nil
	}); err != nil {
		return model.Message{}, nil, err
	}
	if message.Target != nil && s.beforeDeliveryCommit != nil {
		if err := s.beforeDeliveryCommit(ctx, tx, deliveryWrite{
			PostKind:  model.IntentPostMessage,
			PostID:    messageID,
			IntentIDs: intentIDs,
		}); err != nil {
			return model.Message{}, nil, err
		}
	}
	if input.searchIntake {
		if err := lockNewIssueSettings(ctx, tx); err != nil {
			return model.Message{}, nil, err
		}
		set, err := s.configuredNewIssue(ctx, tx)
		if err != nil {
			return model.Message{}, nil, err
		}
		if set.Session == "" || messageTarget(input.Target) != "session:"+set.Session {
			return model.Message{}, nil, errorf(apicode.PreconditionFailed, searchIntakeChanged)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return model.Message{}, nil, err
	}
	s.publish(ctx, event)
	if event.Payload.(model.MessageEventPayload).BodyTruncated {
		s.storeBodyDisplayTrees(ctx, message.ID, input.Body)
	}
	if message.Target != nil {
		message.Deliveries = []model.MessageDelivery{attempt}
		write := deliveryWrite{PostKind: model.IntentPostMessage, PostID: messageID, IntentIDs: intentIDs}
		if input.returnPending {
			s.runAfterDeliveryCommit(ctx, write)
			return message, advice, nil
		}
		s.awaitRelayOutcome(ctx, write, intentIDs,
			func(ctx context.Context) (bool, error) {
				settled, err := loadMessageDeliveryAttempt(ctx, s.deps.Store.Pool, messageID, attempt.Attempt)
				if err != nil {
					return false, err
				}
				message.Deliveries = []model.MessageDelivery{settled}
				return settled.State != model.DeliveryStatePending, nil
			})
	}
	return message, advice, nil
}

func messageEvent(message model.Message, eventType string, actor model.Actor, payload any) model.Event {
	if message.IssueKey != nil {
		return issueOwner(*message.IssueKey).event(eventType, actor, payload)
	}
	return model.Event{Type: eventType, Actor: actor, Payload: payload}
}

func validateCreateMessage(input *createMessageInput) (string, error) {
	input.Body = pmdoc.LineFeeds(input.Body)
	if strings.TrimSpace(input.Body) == "" {
		return "", errorf(apicode.InvalidMessage, "message body is required")
	}
	if err := blockBoundError(itemblocks.Check("body", input.Body)); err != nil {
		return "", err
	}
	target, delivery, err := validateMessageDelivery(input.Target, input.Delivery)
	if err != nil {
		return "", errorf(apicode.MessageInput, "%s", err)
	}
	input.Target = target
	if input.InReplyToBlock != nil && input.InReplyTo == nil {
		return "", errorf(apicode.InvalidMessage, "in_reply_to_block requires in_reply_to, the message whose block it names")
	}
	if err := replyQuoteRefusal(apicode.InvalidMessage, "in_reply_to_block", input.InReplyToBlock, input.Quote, input.Occurrence); err != nil {
		return "", err
	}
	if input.Urgency != nil && !validMessageUrgency(*input.Urgency) {
		return "", errorf(apicode.MessageInput, "urgency must be one of low, med, high, blocking")
	}
	return delivery, nil
}

func isSessionSwitchCommand(body string) bool {
	command := strings.TrimSpace(body)
	value, found := strings.CutPrefix(command, "/model ")
	if !found {
		value, found = strings.CutPrefix(command, "/effort ")
	}
	return found && value != "" && !strings.ContainsFunc(value, unicode.IsSpace)
}

func isSessionSwitch(message model.Message, delivery string) bool {
	return message.IssueKey == nil && message.BroadcastID == nil &&
		message.Author.Kind == "user" && message.Author.Act == nil &&
		(delivery == "aside" || delivery == "steer") && isSessionSwitchCommand(message.Body)
}

func validMessageUrgency(value string) bool {
	return value == "low" || value == "med" || value == "high" || value == "blocking"
}

func validDelivery(value string) bool {
	return value == "btw" || value == "aside" || value == "steer"
}

func validateMessageDelivery(target *string, delivery *string) (*string, string, error) {
	if target == nil && delivery == nil {
		return nil, "", nil
	}
	if target == nil || strings.TrimSpace(*target) == "" {
		return nil, "", errors.New("delivery requires target")
	}
	if delivery == nil || !validDelivery(*delivery) {
		return nil, "", errors.New("delivery must be one of btw, aside, steer")
	}
	parsed, err := model.ParseRoute(*target)
	if err != nil || (parsed.Kind != "role" && parsed.Kind != "session") {
		return nil, "", errors.New("target must be role:<name> or session:<id>")
	}
	canonical := parsed.Kind + ":" + parsed.ID
	return &canonical, *delivery, nil
}

type messageReplyParent struct {
	ID        string
	ReplyBody string
	Target    *string
	InReplyTo *string
	RootID    string
	Deleted   bool
}

func messageReplyPreview(body string) string {
	return text.HeadRunes(body, maxMessageReplyPreview16)
}

func (p messageReplyParent) thread(ctx context.Context, tx pgx.Tx) (messageReplyThread, error) {
	threadTarget, err := replyThreadTarget(ctx, tx, p)
	if err != nil {
		return messageReplyThread{}, err
	}
	return messageReplyThread{ReplyBody: p.ReplyBody, ThreadTarget: threadTarget}, nil
}

func messageReplyParentOf(message model.Message) messageReplyParent {
	return messageReplyParent{
		ID:        message.ID,
		ReplyBody: messageReplyPreview(message.Body),
		Target:    message.Target,
		InReplyTo: message.InReplyTo,
		Deleted:   message.DeletedAt != nil,
	}
}

func loadMessageReplyParent(
	ctx context.Context, tx pgx.Tx, issueKey, target, inReplyTo *string,
) (messageReplyParent, error) {
	if inReplyTo == nil {
		return messageReplyParent{}, nil
	}
	invalid := errorf(apicode.MessageInput, "in_reply_to must identify a message on this issue")
	if issueKey == nil {
		invalid = errorf(apicode.MessageInput, "in_reply_to must identify a message of this session's conversation")
	}
	if strings.TrimSpace(*inReplyTo) == "" {
		return messageReplyParent{}, invalid
	}
	if _, err := uuid.Parse(*inReplyTo); err != nil {
		return messageReplyParent{}, invalid
	}
	var parent messageReplyParent
	var parentBody string
	var err error
	if issueKey != nil {
		err = tx.QueryRow(ctx, `
			select body, target, in_reply_to::text, deleted_at is not null from messages where id = $1 and issue_key = $2
		`, *inReplyTo, *issueKey).Scan(&parentBody, &parent.Target, &parent.InReplyTo, &parent.Deleted)
	} else {
		if target == nil {
			return messageReplyParent{}, invalid
		}
		err = tx.QueryRow(ctx, `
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
			return messageReplyParent{}, invalid
		}
		return messageReplyParent{}, err
	}
	parent.ID = *inReplyTo
	parent.ReplyBody = messageReplyPreview(parentBody)
	return parent, nil
}

type messageReplyThread struct {
	ReplyBody       string
	ThreadTarget    string
	InheritedTarget bool
}

func (t messageReplyThread) payload(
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

func loadMessageReplyThread(ctx context.Context, tx pgx.Tx, message model.Message) (messageReplyThread, error) {
	parent, err := loadMessageReplyParent(ctx, tx, message.IssueKey, message.Target, message.InReplyTo)
	if err != nil {
		return messageReplyThread{}, err
	}
	if message.InReplyTo == nil {
		return messageReplyThread{}, nil
	}
	if message.ReplyBlock != nil {
		parent.ReplyBody = messageReplyPreview(message.ReplyBlock.Text)
	}
	return parent.thread(ctx, tx)
}

const messageThreadCTE = `
		with recursive thread as (
			select id, target, in_reply_to from messages where id = $1
			union all
			select m.id, m.target, m.in_reply_to from messages m join thread t on m.id = t.in_reply_to
		)`

func threadRootDelivery(ctx context.Context, tx pgx.Tx, inReplyTo string) (*string, string, error) {
	var target *string
	var delivery *string
	err := tx.QueryRow(ctx, messageThreadCTE+`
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

func replyThreadTarget(ctx context.Context, tx pgx.Tx, parent messageReplyParent) (string, error) {
	if parent.InReplyTo == nil {
		return messageTarget(parent.Target), nil
	}
	var rootTarget *string
	if err := tx.QueryRow(ctx, messageThreadCTE+`
		select (select target from thread where in_reply_to is null)
	`, parent.ID).Scan(&rootTarget); err != nil {
		return "", err
	}
	return messageTarget(rootTarget), nil
}

func messageIssueKey(message model.Message) string {
	if message.IssueKey == nil {
		return ""
	}
	return *message.IssueKey
}

func messageTarget(target *string) string {
	if target == nil {
		return ""
	}
	return *target
}

func (s *server) getMessage(w http.ResponseWriter, r *http.Request) {
	if !requireUUIDPath(w, r, "message", apicode.MessageIDInput) {
		return
	}
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	trees := wantsDisplayTrees(r)
	read, err := s.readMessage(r.Context(), who, r.PathValue("key"), r.PathValue("id"), trees)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	messagesAtTheCut(r.Context(), []messageRead{read}, func(int) string { return "" }, trees)
	WriteJSON(w, http.StatusOK, read)
}

func (s *server) getMessageThread(w http.ResponseWriter, r *http.Request) {
	read, ok := s.readableMessageThread(w, r)
	if !ok {
		return
	}
	messagesAtTheCut(r.Context(), []messageRead{read}, func(int) string { return "" }, wantsDisplayTrees(r))
	WriteJSON(w, http.StatusOK, read)
}

func (s *server) readableMessageThread(w http.ResponseWriter, r *http.Request) (messageRead, bool) {
	if !requireUUIDPath(w, r, "message", apicode.MessageIDInput) {
		return messageRead{}, false
	}
	return s.readableThreadAs(w, r, r.PathValue("id"), requestSession(r))
}

func (s *server) refuseNamedConversationSession(ctx context.Context, caller model.Actor, session string) error {
	if credentialProvesSession(caller) && caller.ID == session {
		return nil
	}
	return s.refuseSessionOfAnotherPerson(ctx, caller.Owner, session)
}

func (s *server) readableThreadAs(w http.ResponseWriter, r *http.Request, id, session string) (messageRead, bool) {
	ctx := r.Context()
	var rootID string
	if err := s.deps.Store.Pool.QueryRow(ctx, messageThreadCTE+`
		select id::text from thread where in_reply_to is null
	`, id).Scan(&rootID); err != nil {
		s.writeHandlerError(w, r, err)
		return messageRead{}, false
	}
	root, err := s.loadMessage(ctx, s.deps.Store.Pool, "", rootID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return messageRead{}, false
	}
	caller, _, ok := s.admittedCaller(w, r)
	if !ok {
		return messageRead{}, false
	}
	needsParticipant := !caller.Credential.Holds(model.ScopePerson) && root.IssueKey == nil
	if needsParticipant {
		if session == "" {
			writeError(w, r, apicode.SessionRequired,
				"a direct conversation is read as a session in it: name yours in ?session=")
			return messageRead{}, false
		}
		if err := s.refuseNamedConversationSession(r.Context(), caller, session); err != nil {
			s.writeHandlerError(w, r, err)
			return messageRead{}, false
		}
	}
	reads, err := s.hydrateMessageThreads(ctx, s.requestReader(r), []model.Message{root}, wantsDisplayTrees(r))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return messageRead{}, false
	}
	read := reads[0]
	if needsParticipant {
		if !read.hasSession(session) {
			replaced, err := s.threadReplacedSession(r, read, session, caller)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return messageRead{}, false
			}
			if replaced == "" {
				writeError(w, r, apicode.ThreadForbidden,
					"session "+session+" is not in this direct conversation and did not replace its original recipient")
				return messageRead{}, false
			}
			read.ReplacedSession = replaced
		}
	}
	return read, true
}

func (s *server) threadReplacedSession(r *http.Request, read messageRead, session string, actor model.Actor) (string, error) {
	route := messageTarget(read.Message.Target)
	target, err := model.ParseRoute(route)
	if err != nil || target.Kind != "session" {
		return "", nil
	}
	if actor.Proven && (actor.Kind != "session" || actor.ID != session) {
		return "", nil
	}
	actor.Kind, actor.ID = "session", session
	principal, err := s.callerPrincipal(r)
	if err != nil {
		return "", err
	}
	resolution, err := s.lookUpRoleHolderReply(r.Context(), route, &target.ID, actor, principal)
	if err != nil || !resolution.allows(route) {
		return "", err
	}
	return target.ID, nil
}

func (read messageRead) hasSession(session string) bool {
	if messageTarget(read.Message.Target) == "session:"+session {
		return true
	}
	for _, reply := range read.Replies {
		if reply.Author.Kind == "session" && reply.Author.ID == session {
			return true
		}
	}
	return false
}

func (s *server) readMessage(ctx context.Context, who model.Actor, issueKey, id string, trees bool) (messageRead, error) {
	message, err := s.loadMessage(ctx, s.deps.Store.Pool, issueKey, id)
	if err != nil {
		return messageRead{}, err
	}
	reads, err := s.hydrateMessageThreads(ctx, who, []model.Message{message}, trees)
	if err != nil {
		return messageRead{}, err
	}
	return reads[0], nil
}

func (s *server) hydrateMessageThreadRows(ctx context.Context, q queryer, who model.Actor, roots []model.Message) (map[string][]model.MessageDelivery, map[string][]model.Message, error) {
	rootIDs := make([]string, len(roots))
	for index, root := range roots {
		rootIDs[index] = root.ID
	}
	deliveries, err := s.loadMessageDeliveries(ctx, q, rootIDs)
	if err != nil {
		return nil, nil, err
	}
	replies, scopes, err := s.loadMessageReplyChains(ctx, q, rootIDs, &who)
	if err != nil {
		return nil, nil, err
	}
	if err := hydrateThreadReplyBlocks(ctx, q, who, roots, replies); err != nil {
		return nil, nil, err
	}
	nameMessageScopes(roots, replies, scopes)
	return deliveries, replies, nil
}

func (s *server) hydrateMessageThreads(ctx context.Context, who model.Actor, roots []model.Message, trees bool) ([]messageRead, error) {
	deliveries, replies, err := s.hydrateMessageThreadRows(ctx, s.deps.Store.Pool, who, roots)
	if err != nil {
		return nil, err
	}
	reader := s.readDisplayTrees(ctx, trees)
	reads := make([]messageRead, len(roots))
	for index, root := range roots {
		root.Deliveries = deliveries[root.ID]
		reads[index].Message.Message = root
		reads[index].Message.shape(reader)
		reads[index].Replies = shapedMessages(replies[root.ID], reader)
	}
	reader.resolve()
	return reads, nil
}

func nameMessageScopes(roots []model.Message, chains map[string][]model.Message, scopes map[string]commentScopes) {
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

var listIssueRootMessagesQuery = `
		select ` + messageColumns + `
		from messages
		where issue_key = $1 and in_reply_to is null
		order by created_at, id
	`

func (s *server) listIssueMessages(w http.ResponseWriter, r *http.Request) {
	who, ok := s.actingReader(w, r)
	if !ok || refuseThreadPageAtCut(w, r) {
		return
	}
	page, err := parseThreadPage(r.URL.Query(), "in", "none")
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	trees := wantsDisplayTrees(r)
	if page != nil {
		result, err := s.readMessageThreadPage(r.Context(), who, r.PathValue("key"), *page, trees)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, result)
		return
	}
	roots, err := s.issueRootMessages(r.Context(), r.PathValue("key"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	result, err := s.hydrateMessageThreads(r.Context(), who, roots, trees)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	messagesAtTheCut(r.Context(), result, elementsOf(""), trees)
	WriteJSON(w, http.StatusOK, result)
}

func (s *server) issueRootMessages(ctx context.Context, key string) ([]model.Message, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, listIssueRootMessagesQuery, key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	roots := []model.Message{}
	for rows.Next() {
		root, err := scanMessage(rows)
		if err != nil {
			return nil, err
		}
		roots = append(roots, root)
	}
	return roots, rows.Err()
}

var agentConversationRootsCTE = `
		with recursive` + unreadDirectRepliesCTE + `,
		-- Two indexed branches rather than one scan with an OR across two tables: the roots
		-- targeted at this session (messages_session_roots) and the roots one of its deliveries
		-- names (message_deliveries_session). An OR spanning messages and message_deliveries can
		-- use neither index, and Postgres reads every root there is.
		targeted as (
			select m.id, m.issue_key, m.author, m.body, m.target, m.in_reply_to, m.broadcast_id, m.created_at, m.replies_to_block, m.edited_at, m.deleted_at, m.deleted_by
			from messages m
			where m.in_reply_to is null and m.target = 'session:' || $3::text
			union
			select m.id, m.issue_key, m.author, m.body, m.target, m.in_reply_to, m.broadcast_id, m.created_at, m.replies_to_block, m.edited_at, m.deleted_at, m.deleted_by
			from messages m
			join message_deliveries d on d.message_id = m.id
			where m.in_reply_to is null and d.session_id = $3::text
		),
		candidates as (
			select m.* from targeted m
			where m.issue_key is null or ` + access.IssueProjectClause("m.issue_key", "$4") + `
		),
		-- One walk down every candidate's replies, not one per candidate. A lateral per root
		-- estimates at the recursive walk's cost times the number of roots, which put the plan
		-- a million units over jit_above_cost: on production's own data the read spent 780 ms
		-- compiling and 3 ms running (LEGION-301).
		descendants as (
			select candidates.id as root_id, reply.id, reply.created_at
			from messages reply join candidates on reply.in_reply_to = candidates.id
			union all
			select descendants.root_id, reply.id, reply.created_at
			from messages reply join descendants on reply.in_reply_to = descendants.id
		),
		activity as (
			select root_id, max(created_at) as latest from descendants group by root_id
		),
		roots as (
			select c.id::text as id, c.issue_key, c.author, c.body, c.target,
			       c.in_reply_to::text as in_reply_to, c.broadcast_id, c.created_at, c.replies_to_block,
			       c.edited_at, c.deleted_at, c.deleted_by,
			       greatest(c.created_at, activity.latest) as moved,
			       unread.root_id is not null as unread
			from candidates c
			left join activity on activity.root_id = c.id
			left join (select distinct root_id from unread_direct_replies) unread
			  on unread.root_id = c.id
		)`

func (s *server) listAgentMessages(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	sessionID := strings.TrimSpace(r.PathValue("session_id"))
	if sessionID == "" {
		writeError(w, r, apicode.MessageInput, "session id is required")
		return
	}
	result, _, err := s.agentConversations(r.Context(), actor, sessionID, nil, wantsDisplayTrees(r))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, result)
}

var agentConversationWindow = agentConversationRootsCTE + `,
		ranked as (
			select *, row_number() over (order by moved desc, id desc) as rank from roots
		)
		select ` + messageColumns + `, unread
		from ranked
		where rank <= 50 or unread
		order by moved desc, id desc
	`

var agentConversationPage = agentConversationRootsCTE + `
	select ` + messageColumns + `, unread
	from roots
	where not $5::boolean or unread
	order by moved desc, id desc
	limit $6 offset $7`

func conversationVisibility(ctx context.Context, q store.Queryer) ([]byte, error) {
	caller, _, ok := admittedCallerIn(ctx)
	if !ok {
		return nil, errNoAdmittedCaller
	}
	viewer, err := access.Resolve(ctx, q, caller)
	if err != nil {
		return nil, err
	}
	return access.VisibilityArgument(viewer), nil
}

func (s *server) agentConversations(ctx context.Context, actor model.Actor, session string, query *agentMessagesV2Query, trees bool) ([]agentConversationRead, int, error) {
	tx, err := s.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback(ctx)
	visibility, err := conversationVisibility(ctx, tx)
	if err != nil {
		return nil, 0, err
	}
	statement := agentConversationWindow
	args := append(unreadDirectRepliesArgs(actor.ID, &session), visibility)
	var total int
	if query != nil {
		statement = agentConversationPage
		args = append(args, query.Unread, query.Limit, query.Offset)
		if err := tx.QueryRow(ctx, agentConversationRootsCTE+`
			select count(*) from roots where not $5::boolean or unread
		`, args[:5]...).Scan(&total); err != nil {
			return nil, 0, fmt.Errorf("count the session's conversations: %w", err)
		}
	}
	reader := s.readDisplayTrees(ctx, trees)
	result, err := s.readAgentConversations(ctx, tx, actor, statement, args, reader)
	if err != nil {
		return nil, 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, 0, err
	}
	reader.resolve()
	return result, total, nil
}

func (s *server) readAgentConversations(ctx context.Context, q queryer, who model.Actor, query string, args []any, reader *displayTreeReader) ([]agentConversationRead, error) {
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	roots := []model.Message{}
	var unread []bool
	for rows.Next() {
		var holdsUnread bool
		message, err := scanMessage(rows, &holdsUnread)
		if err != nil {
			return nil, err
		}
		roots = append(roots, message)
		unread = append(unread, holdsUnread)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	deliveries, replies, err := s.hydrateMessageThreadRows(ctx, q, who, roots)
	if err != nil {
		return nil, err
	}
	var owned []string
	for _, root := range roots {
		if ownsSendRequestKey(who, root.Author) {
			owned = append(owned, root.ID)
		}
		for _, reply := range replies[root.ID] {
			if ownsSendRequestKey(who, reply.Author) {
				owned = append(owned, reply.ID)
			}
		}
	}
	keys, err := sendRequestKeys(ctx, q, owned)
	if err != nil {
		return nil, err
	}
	result := make([]agentConversationRead, len(roots))
	for index, root := range roots {
		row := &result[index]
		row.Unread = unread[index]
		root.Deliveries = deliveries[root.ID]
		row.Message.shapeFor(root, keys[root.ID], who, reader)
		chain := replies[root.ID]
		row.Replies = make([]agentConversationMessage, len(chain))
		for i, reply := range chain {
			row.Replies[i].shapeFor(reply, keys[reply.ID], who, reader)
		}
	}
	return result, nil
}

func sendRequestKeys(ctx context.Context, q queryer, ids []string) (map[string]*string, error) {
	keys := map[string]*string{}
	if len(ids) == 0 {
		return keys, nil
	}
	rows, err := q.Query(ctx, `
		select message_id::text, send_request_key from message_send_request_keys where message_id = any($1::uuid[])
	`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, key string
		if err := rows.Scan(&id, &key); err != nil {
			return nil, err
		}
		keys[id] = &key
	}
	return keys, rows.Err()
}

func ownsSendRequestKey(who, author model.Actor) bool {
	return who.Kind == "user" && who.Act == nil && who.SameAs(author)
}

func (result *agentConversationMessage) shapeFor(message model.Message, sendRequestKey *string, who model.Actor, reader *displayTreeReader) {
	result.shapedMessage.Message = message
	if sendRequestKey != nil && ownsSendRequestKey(who, message.Author) {
		result.SendRequestKey = sendRequestKey
	}
	result.shapedMessage.shape(reader)
}

const (
	messageByIDSQL = `
		select ` + messageColumns + `
		from messages where id = $1`
	issueMessageByIDSQL = messageByIDSQL + " and issue_key = $2"
)

func (s *server) loadMessage(ctx context.Context, q queryer, issueKey, id string) (model.Message, error) {
	if issueKey != "" {
		return scanMessage(q.QueryRow(ctx, issueMessageByIDSQL, id, issueKey))
	}
	return scanMessage(q.QueryRow(ctx, messageByIDSQL, id))
}

func insertedMessage(id string, issueKey *string, author []byte, input createMessageInput, createdAt time.Time) (model.Message, error) {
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

const messageColumns = `id::text, issue_key, author, body, target, in_reply_to::text, broadcast_id::text, created_at, replies_to_block, edited_at, deleted_at, deleted_by`

func scanMessage(row pgx.Row, extra ...any) (model.Message, error) {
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

func (s *server) loadMessageReplyChains(ctx context.Context, q queryer, seedIDs []string, scopeFor *model.Actor) (map[string][]model.Message, map[string]commentScopes, error) {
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
		message, err := scanMessage(rows, extra...)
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
	deliveries, err := s.loadMessageDeliveries(ctx, q, replyIDs)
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
		select ` + messageColumns + `, seed_id::text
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
		select ` + messageColumns + `, seed_id::text, seed,
		       ` + refs.ScopeColumn("message", "listed.id", "$2") + `,
		       ` + refs.ReplyBlockScopeColumn("listed.replies_to_block", "$2") + `
		from listed
		order by created_at, id
	`
