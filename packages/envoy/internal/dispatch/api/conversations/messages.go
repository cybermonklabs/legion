package conversations

import (
	"context"

	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"

	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/platform/threadpage"

	"github.com/sjawhar/envoy/internal/dispatch/store"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/webcaps"
)

type messageRead struct {
	Message         core.ShapedMessage   `json:"message"`
	Replies         []core.ShapedMessage `json:"replies"`
	ReplacedSession string               `json:"replaced_session,omitempty"`
}

type agentConversationMessage struct {
	core.ShapedMessage `dispatch:"private"`
	SendRequestKey     *string `json:"send_request_key,omitempty" description:"The request key of a direct Send, returned only to its author acting as themselves."`
}

type agentConversationRead struct {
	Message agentConversationMessage   `json:"message"`
	Replies []agentConversationMessage `json:"replies"`
	Unread  bool                       `json:"unread,omitempty"`
}

func (s *Server) createMessage(w http.ResponseWriter, r *http.Request, recovery core.RecoveryHandle[core.MessageRecovery]) {
	actor, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	var input core.CreateMessageInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.postIssueMessage(w, r, actor, human, input, recovery)
}

func (s *Server) postIssueMessage(w http.ResponseWriter, r *http.Request, actor model.Actor, human bool, input core.CreateMessageInput, recovery core.RecoveryHandle[core.MessageRecovery]) {
	if s.AnsweredUnderWriteSchema(w, r, func(w http.ResponseWriter, r *http.Request) {
		s.postIssueMessage(w, r, actor, human, input, recovery)
	}) {
		return
	}
	var err error
	if !human {
		if actor, err = s.BearerSessionActor(r, actor, input.Actor); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	delivery, err := conversationkit.ValidateCreateMessage(&input)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	issueKey := r.PathValue("key")
	if input.NotifyAssignee {
		if !s.authorizeAssigneeMessage(w, r, input.Actor) {
			return
		}
		if input.InReplyTo != nil || input.Target != nil || input.Delivery != nil {
			core.WriteError(w, r, apicode.MessageInput, "notify_assignee requires a new message without a target or delivery")
			return
		}
	}
	if err := s.RefuseMissingIssueOnPool(r.Context(), issueKey); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var people []string
	input.MentionPeople = &people
	if input.SearchIntake {
		input.BeforeCommit = s.confirmSearchIntakeDestination
	}
	message, advice, err := conversationkit.Of(s.Server).CreateStoredMessage(r.Context(), "", &issueKey, input, delivery, false, actor, &recovery)
	if err != nil {
		var rejected *pgconn.PgError
		if input.SearchIntake && errors.As(err, &rejected) && rejected.ConstraintName == "search_intake_relay_ready" {
			s.SearchIntakeRelayRefusals.Inc()
			core.WriteError(w, r, apicode.EnvoyUnavailable, "the search intake relay is not ready; retry the message")
			return
		}
		s.WriteHandlerError(w, r, err)
		return
	}
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760:packages/envoy/internal/dispatch/api/conversations/messages.go
	routing.WriteJSON(w, http.StatusCreated, displaymodel.WithAdvice(issueMessageResponse{
		ShapedMessage: NewShapedMessage(message, texttrees.Wanted(r)), People: people,
	}, advice))
=======
	answer := core.WithAdvice(issueMessageResponse{
		ShapedMessage: core.NewShapedMessage(message, core.WantsDisplayTrees(r)), People: people,
		NotifyAssignee: input.NotifyAssignee,
	}, advice)
	if input.NotifyAssignee {
		core.WritePrivateAssigneeReceipt(w, http.StatusCreated, answer)
		return
	}
	core.WriteJSON(w, http.StatusCreated, answer)
}

func (s *server) authorizeAssigneeMessage(w http.ResponseWriter, r *http.Request, actor *model.Actor) bool {
	writer, err := s.RequestWriter(r, actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	if !writer.ProvesProjectDaemon(core.LegionProjectOf(r.PathValue("key"))) {
		core.WriteError(w, r, apicode.MessageInput, "only the issue project's daemon can notify its assignee")
		return false
	}
	return true
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb:packages/envoy/internal/dispatch/api/messages.go
}

func (s *Server) confirmSearchIntakeDestination(ctx context.Context, tx pgx.Tx, message model.Message) error {
	if err := apiissues.LockNewIssueSettings(ctx, tx); err != nil {
		return err
	}
	set, err := (&apiissues.Server{Server: s.Server}).ConfiguredNewIssueIn(ctx, tx)
	if err != nil {
		return err
	}
	if set.Session == "" || conversationkit.MessageTarget(message.Target) != "session:"+set.Session {
		return core.Errorf(apicode.PreconditionFailed, searchIntakeChanged)
	}
	return nil
}

type CreateAgentMessageInput struct {
	Body           string  `json:"body" required:"true"`
	Delivery       string  `json:"delivery" required:"true"`
	InReplyTo      *string `json:"in_reply_to"`
	InReplyToBlock *string `json:"in_reply_to_block"`
	Quote          *string `json:"quote"`
	Occurrence     *int    `json:"occurrence"`
	ConnectedOnly  bool    `json:"connected_only"`
}

func (input CreateAgentMessageInput) MessageTo(sessionID string) core.CreateMessageInput {
	target := "session:" + sessionID
	return core.CreateMessageInput{
		Body: input.Body, InReplyTo: input.InReplyTo, InReplyToBlock: input.InReplyToBlock,
		Quote: input.Quote, Occurrence: input.Occurrence, Target: &target, Delivery: &input.Delivery,
	}
}

func (s *Server) createAgentMessage(w http.ResponseWriter, r *http.Request, recovery core.RecoveryHandle[core.MessageRecovery]) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	var input CreateAgentMessageInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.sendAgentMessage(w, r, actor, input, recovery)
}

func hasLiveViewMessageSource(r *http.Request) bool {
	return slices.Equal(r.Header.Values(contracts.DispatchMessageSourceHeader), []string{contracts.DispatchLiveViewMessageSource})
}

func (s *Server) sendAgentMessage(w http.ResponseWriter, r *http.Request, actor model.Actor, input CreateAgentMessageInput, recovery core.RecoveryHandle[core.MessageRecovery]) {
	if s.AnsweredUnderWriteSchema(w, r, func(w http.ResponseWriter, r *http.Request) {
		s.sendAgentMessage(w, r, actor, input, recovery)
	}) {
		return
	}
	session := r.PathValue("session_id")
	messageInput := input.MessageTo(session)
	messageInput.LiveView = hasLiveViewMessageSource(r)
	delivery, err := conversationkit.ValidateCreateMessage(&messageInput)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	seen, err := s.SeesAgent(r.Context(), w, session)
	if err == nil && messageInput.InReplyTo != nil {
		err = s.requireReadReplyParent(r.Context(), *messageInput.InReplyTo)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	messageInput.ReturnPending = !seen || actor.Act == nil && webcaps.RequestHasCapability(r, contracts.WebCapabilitySendAtCommit)
	if claim, ok := r.Context().Value(core.RequestKeyClaimKey{}).(core.RequestKeyClaim); ok &&
		ownsSendRequestKey(actor, model.Actor{Kind: "user", ID: claim.Login}) {
		messageInput.SendRequestKey = &claim.Logical
	}
	message, _, err := conversationkit.Of(s.Server).CreateStoredMessage(r.Context(), "", nil, messageInput, delivery, input.ConnectedOnly, actor, &recovery)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	noteAgentSend(r.Context(), &message)
	accesslog.NoteDirectMessage(r.Context(), message.ID, messageInput.LiveView)
	if !seen {
		core.WithholdWriteRecipients(r.Context())
	}
	routing.WriteJSON(w, http.StatusCreated, NewShapedMessage(message, texttrees.Wanted(r)))
}

func (s *Server) requireReadReplyParent(ctx context.Context, id string) error {
	reads, err := s.ReadsRow(ctx, routing.ProjectPathMessage, core.StepPath{"id": id})
	if err == nil && !reads {
		err = conversationkit.ErrReplyParentOutsideConversation
	}
	return err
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

func (s *Server) replayAgentMessage(w http.ResponseWriter, r *http.Request, point core.MessageRecovery, _ []byte) {
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	message, err := s.RecoveredMessage(r.Context(), who, point)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	withheld, err := core.AttemptsWithheld(r.Context(), s.Deps.Store.Pool, message.ID)
	if err == nil && message.ReplyBlock != nil {
		var reads bool
		if reads, err = s.ReadsRow(r.Context(), routing.ProjectPathMessage, core.StepPath{"id": message.ID}); !reads {
			message.ReplyBlock = nil
		}
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if withheld {
		core.WithholdWriteRecipients(r.Context())
	}
	accesslog.NoteDirectMessage(r.Context(), message.ID, point.LiveView && hasLiveViewMessageSource(r))
	routing.WriteJSON(w, http.StatusCreated, NewShapedMessage(message, texttrees.Wanted(r)))
}

func (s *Server) replayIssueMessage(w http.ResponseWriter, r *http.Request, point core.MessageRecovery, stored []byte) {
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	message, err := s.RecoveredMessage(r.Context(), who, point)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if point.NotifyAssignee {
		s.WriteRefreshedPrivateAssigneeReceipt(w, r, http.StatusCreated, stored, issueMessageResponse{
			ShapedMessage: core.NewShapedMessage(message, core.WantsDisplayTrees(r)), NotifyAssignee: true,
		})
		return
	}
	s.WriteRefreshed(w, r, http.StatusCreated, stored, message)
}

func (s *Server) freshMessage(ctx context.Context, who model.Actor, id string) (model.Message, error) {
	pool := s.Deps.Store.Pool
	message, err := conversationkit.Of(s.Server).LoadMessage(ctx, pool, "", id)
	if err != nil {
		return model.Message{}, err
	}
	if err := HydrateMessageReplyBlocks(ctx, pool, who, &message); err != nil {
		return model.Message{}, err
	}
	if err := s.HydrateWrittenMessage(ctx, pool, &message); err != nil {
		return model.Message{}, err
	}
	return message, nil
}

func (s *Server) rereadMessage(w http.ResponseWriter, r *http.Request, id string, status int, stored []byte) {
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	message, err := s.freshMessage(r.Context(), who, id)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.WriteRefreshed(w, r, status, stored, message)
}

func (s *Server) rereadMessageReply(w http.ResponseWriter, r *http.Request, id string, status int, stored []byte) {
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	reply, err := s.freshMessage(r.Context(), who, id)
	if errors.Is(err, pgx.ErrNoRows) {
		if !s.replayDefinitionAnswer(w, r, id, status, stored) {
			w.Header().Del(contracts.IdempotencyReplayedHeader)
			s.WriteMissingMessage(w, r, core.ErrLaterPost)
		}
		return
	}
	if err == nil && status == http.StatusOK && reply.IssueKey == nil {
		// A repeated report of a delivery gives out the answer that another agent can have written.
		err = core.RefuseUnreadDirectMessage(r.Context(), s.Deps.Store.Pool, reply.ID, conversationkit.ErrMessageMissing)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.WriteRefreshed(w, r, status, stored, NewShapedMessage(reply, texttrees.Wanted(r)))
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

func messageReplyParentOf(message model.Message) conversationkit.MessageReplyParent {
	return conversationkit.MessageReplyParent{
		ID:        message.ID,
		ReplyBody: conversationkit.MessageReplyPreview(message.Body),
		Target:    message.Target,
		InReplyTo: message.InReplyTo,
		Deleted:   message.DeletedAt != nil,
	}
}

func loadMessageReplyThread(ctx context.Context, tx pgx.Tx, message model.Message) (conversationkit.MessageReplyThread, error) {
	parent, err := conversationkit.LoadMessageReplyParent(ctx, tx, message.IssueKey, message.Target, message.InReplyTo)
	if err != nil {
		return conversationkit.MessageReplyThread{}, err
	}
	if message.InReplyTo == nil {
		return conversationkit.MessageReplyThread{}, nil
	}
	if message.ReplyBlock != nil {
		parent.ReplyBody = conversationkit.MessageReplyPreview(message.ReplyBlock.Text)
	}
	return parent.Thread(ctx, tx)
}

func MessageIssueKey(message model.Message) string {
	if message.IssueKey == nil {
		return ""
	}
	return *message.IssueKey
}

func (s *Server) getMessage(w http.ResponseWriter, r *http.Request) {
	if !core.RequireUUIDPath(w, r, "message", apicode.MessageIDInput) {
		return
	}
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	trees := texttrees.Wanted(r)
	read, err := s.readMessage(r.Context(), who, r.PathValue("key"), r.PathValue("id"), trees)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	messagesAtTheCut(r.Context(), []messageRead{read}, func(int) string { return "" }, trees)
	routing.WriteJSON(w, http.StatusOK, read)
}

func (s *Server) getMessageThread(w http.ResponseWriter, r *http.Request) {
	read, ok := s.readableMessageThread(w, r)
	if !ok {
		return
	}
	messagesAtTheCut(r.Context(), []messageRead{read}, func(int) string { return "" }, texttrees.Wanted(r))
	routing.WriteJSON(w, http.StatusOK, read)
}

func (s *Server) readableMessageThread(w http.ResponseWriter, r *http.Request) (messageRead, bool) {
	if !core.RequireUUIDPath(w, r, "message", apicode.MessageIDInput) {
		return messageRead{}, false
	}
	return s.readableThreadAs(w, r, r.PathValue("id"), core.RequestSession(r), core.Errorf(apicode.NotFound, "message not found"))
}

// readableThreadAs answers the thread of message id. Its opening message is another one where id is a reply, and a caller who
// may not read that one gets missing: the thread stands on it.
func (s *Server) readableThreadAs(w http.ResponseWriter, r *http.Request, id, session string, missing error) (messageRead, bool) {
	ctx := r.Context()
	rootID, err := conversationkit.MessageThreadRoot(ctx, s.Deps.Store.Pool, id, &id)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return messageRead{}, false
	}
	root, err := conversationkit.Of(s.Server).LoadMessage(ctx, s.Deps.Store.Pool, "", rootID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return messageRead{}, false
	}
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return messageRead{}, false
	}
	if root.IssueKey == nil && root.ID != id {
		if err := core.RefuseUnreadDirectMessage(ctx, s.Deps.Store.Pool, root.ID, missing); err != nil {
			s.WriteHandlerError(w, r, err)
			return messageRead{}, false
		}
	}
	needsParticipant := !caller.Credential.Holds(model.ScopePerson) && root.IssueKey == nil
	if needsParticipant {
		if session == "" {
			core.WriteError(w, r, apicode.SessionRequired,
				"a direct conversation is read as a session in it: name yours in ?session=")
			return messageRead{}, false
		}
		if err := s.RefuseNamedConversationSession(r.Context(), s.Deps.Store.Pool, caller, session); err != nil {
			s.WriteHandlerError(w, r, err)
			return messageRead{}, false
		}
	}
	reads, err := s.hydrateMessageThreads(ctx, s.RequestReader(r), []model.Message{root}, texttrees.Wanted(r))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return messageRead{}, false
	}
	read := reads[0]
	if needsParticipant {
		if !read.hasSession(session) {
			replaced, err := s.threadReplacedSession(r, read, session, caller)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return messageRead{}, false
			}
			if replaced == "" {
				core.WriteError(w, r, apicode.ThreadForbidden,
					"session "+session+" is not in this direct conversation and did not replace its original recipient")
				return messageRead{}, false
			}
			read.ReplacedSession = replaced
		}
		if err := s.ActThroughSession(r, session); err != nil {
			s.WriteHandlerError(w, r, err)
			return messageRead{}, false
		}
	} else if session != "" {
		if err := s.ReadThroughSession(r, session, nil); err != nil {
			s.WriteHandlerError(w, r, err)
			return messageRead{}, false
		}
	}
	return read, true
}

func (s *Server) threadReplacedSession(r *http.Request, read messageRead, session string, actor model.Actor) (string, error) {
	defer core.AuthTimeOf(r.Context()).Span()()
	route := conversationkit.MessageTarget(read.Message.Target)
	target, err := model.ParseRoute(route)
	if err != nil || target.Kind != "session" {
		return "", nil
	}
	if actor.Proven && (actor.Kind != "session" || actor.ID != session) {
		return "", nil
	}
	actor.Kind, actor.ID = "session", session
	principal, err := s.CallerPrincipal(r)
	if err != nil {
		return "", err
	}
	resolution, err := s.LookUpRoleHolderReply(r.Context(), route, &target.ID, actor, principal)
	if err != nil || !resolution.Allows(route) {
		return "", err
	}
	return target.ID, nil
}

func (read messageRead) hasSession(session string) bool {
	if conversationkit.MessageTarget(read.Message.Target) == "session:"+session {
		return true
	}
	for _, reply := range read.Replies {
		if reply.Author.Kind == "session" && reply.Author.ID == session {
			return true
		}
	}
	return false
}

func (s *Server) readMessage(ctx context.Context, who model.Actor, issueKey, id string, trees bool) (messageRead, error) {
	message, err := conversationkit.Of(s.Server).LoadMessage(ctx, s.Deps.Store.Pool, issueKey, id)
	if err != nil {
		return messageRead{}, err
	}
	reads, err := s.hydrateMessageThreads(ctx, who, []model.Message{message}, trees)
	if err != nil {
		return messageRead{}, err
	}
	return reads[0], nil
}

type messageThreadRows struct {
	roots      []model.Message
	deliveries map[string][]model.MessageDelivery
	replies    map[string][]model.Message
}

func (s *Server) readMessageThreadRows(ctx context.Context, q core.Queryer, who model.Actor, roots []model.Message) (messageThreadRows, error) {
	deliveries, replies, err := s.HydrateMessageThreadRows(ctx, q, who, roots)
	return messageThreadRows{roots: roots, deliveries: deliveries, replies: replies}, err
}

func (s *Server) shapeMessageThreads(ctx context.Context, rows messageThreadRows, trees bool) []messageRead {
	reader := s.ReadDisplayTrees(ctx, trees)
	reads := make([]messageRead, len(rows.roots))
	for index, root := range rows.roots {
		root.Deliveries = rows.deliveries[root.ID]
		reads[index].Message.Message = root
		reads[index].Message.Shape(reader)
		reads[index].Replies = ShapedMessages(rows.replies[root.ID], reader)
	}
	reader.Resolve()
	return reads
}

func (s *Server) hydrateMessageThreads(ctx context.Context, who model.Actor, roots []model.Message, trees bool) ([]messageRead, error) {
	rows, err := s.readMessageThreadRows(ctx, s.Deps.Store.Pool, who, roots)
	if err != nil {
		return nil, err
	}
	return s.shapeMessageThreads(ctx, rows, trees), nil
}

var listIssueRootMessagesQuery = `
		select ` + conversationkit.MessageColumns + `
		from messages
		where issue_key = $1 and in_reply_to is null
		order by created_at, id
	`

func (s *Server) listIssueMessages(w http.ResponseWriter, r *http.Request) {
	who, ok := s.ActingReader(w, r)
	if !ok || issuekit.RefuseThreadPageAtCut(w, r) {
		return
	}
	page, err := threadpage.Parse(r.URL.Query(), "in", "none")
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	trees := texttrees.Wanted(r)
	if page != nil {
		result, err := s.readMessageThreadPage(r.Context(), who, r.PathValue("key"), *page, trees)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		routing.WriteJSON(w, http.StatusOK, result)
		return
	}
	roots, err := s.issueRootMessages(r.Context(), r.PathValue("key"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	result, err := s.hydrateMessageThreads(r.Context(), who, roots, trees)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	messagesAtTheCut(r.Context(), result, asof.ElementsOf(""), trees)
	routing.WriteJSON(w, http.StatusOK, result)
}

func (s *Server) issueRootMessages(ctx context.Context, key string) ([]model.Message, error) {
	rows, err := s.Deps.Store.Pool.Query(ctx, listIssueRootMessagesQuery, key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	roots := []model.Message{}
	for rows.Next() {
		root, err := conversationkit.ScanMessage(rows)
		if err != nil {
			return nil, err
		}
		roots = append(roots, root)
	}
	return roots, rows.Err()
}

func agentConversationRoots(readable, viewer string) string {
	written, read := "", ""
	if viewer != "" {
		written, read = ", reply.issue_key, reply.author", `
			where reply.issue_key is not null or `+inboxsql.ReplyRead("reply", "$3::text", viewer)
	}
	return `
		with recursive` + core.UnreadDirectRepliesCTE(viewer) + `,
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
			where ` + readable + `
		),
		-- One walk down every candidate's replies, not one per candidate. A lateral per root
		-- estimates at the recursive walk's cost times the number of roots, which put the plan
		-- a million units over jit_above_cost: on production's own data the read spent 780 ms
		-- compiling and 3 ms running (LEGION-301).
		descendants as (
			select candidates.id as root_id, reply.id, reply.created_at` + written + `
			from messages reply join candidates on reply.in_reply_to = candidates.id
			union all
			select descendants.root_id, reply.id, reply.created_at` + written + `
			from messages reply join descendants on reply.in_reply_to = descendants.id
		),
		activity as (
			select root_id, max(created_at) as latest from descendants reply` + read + ` group by root_id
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
}

var (
	agentConversationRootsCTE = agentConversationRoots(core.AgentConversationRootClause(true, "m", "$3::text", "$4"), "")
	seenConversationRootsCTE  = agentConversationRoots(core.AgentConversationRootClause(false, "m", "$3::text", "$4"), "$4")

	everyAgentConversation = agentConversationStatementsOf(agentConversationRootsCTE)
	seenAgentConversations = agentConversationStatementsOf(seenConversationRootsCTE)
)

type agentConversationStatements struct{ window, page, count string }

func agentConversationStatementsOf(roots string) agentConversationStatements {
	return agentConversationStatements{
		window: roots + `,
		ranked as (
			select *, row_number() over (order by moved desc, id desc) as rank from roots
		)
		select ` + conversationkit.MessageColumns + `, unread
		from ranked
		where rank <= 50 or unread
		order by moved desc, id desc
	`,
		page: roots + `
	select ` + conversationkit.MessageColumns + `, unread
	from roots
	where not $5::boolean or unread
	order by moved desc, id desc
	limit $6 offset $7`,
		count: roots + `
			select count(*) from roots where not $5::boolean or unread
		`,
	}
}

func (s *Server) listAgentMessages(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	sessionID := strings.TrimSpace(r.PathValue("session_id"))
	if sessionID == "" {
		core.WriteError(w, r, apicode.MessageInput, "session id is required")
		return
	}
	result, _, err := s.agentConversations(r.Context(), actor, sessionID, nil, texttrees.Wanted(r))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, result)
}

func conversationViewer(ctx context.Context, q store.Queryer) (model.Viewer, error) {
	caller, _, ok := core.AdmittedCallerIn(ctx)
	if !ok {
		return model.Viewer{}, core.ErrNoAdmittedCaller
	}
	return access.Resolve(ctx, q, caller)
}

func (s *Server) agentConversations(ctx context.Context, actor model.Actor, session string, query *agentMessagesV2Query, trees bool) ([]agentConversationRead, int, error) {
	tx, err := s.Deps.Store.Pool.Snapshot(ctx)
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback(ctx)
	viewer, err := conversationViewer(ctx, tx)
	if err != nil {
		return nil, 0, err
	}
	access.KeepReader(ctx, viewer)
	statements := everyAgentConversation
	if !access.SeesEveryRow(viewer) {
		statements = seenAgentConversations
	}
	statement := statements.window
	args := append(core.UnreadDirectRepliesArgs(actor.ID, &session), access.VisibilityArgument(viewer))
	var total int
	if query != nil {
		statement = statements.page
		args = append(args, query.Unread, query.Limit, query.Offset)
		if err := tx.QueryRow(ctx, statements.count, args[:5]...).Scan(&total); err != nil {
			return nil, 0, fmt.Errorf("count the session's conversations: %w", err)
		}
	}
	reader := s.ReadDisplayTrees(ctx, trees)
	result, err := s.readAgentConversations(ctx, tx, actor, statement, args, reader)
	if err != nil {
		return nil, 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, 0, err
	}
	reader.Resolve()
	return result, total, nil
}

func (s *Server) readAgentConversations(ctx context.Context, q core.Queryer, who model.Actor, query string, args []any, reader *texttrees.Reader) ([]agentConversationRead, error) {
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	roots := []model.Message{}
	var unread []bool
	for rows.Next() {
		var holdsUnread bool
		message, err := conversationkit.ScanMessage(rows, &holdsUnread)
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
	deliveries, replies, err := s.HydrateMessageThreadRows(ctx, q, who, roots)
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

func sendRequestKeys(ctx context.Context, q core.Queryer, ids []string) (map[string]*string, error) {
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

func (result *agentConversationMessage) shapeFor(message model.Message, sendRequestKey *string, who model.Actor, reader *texttrees.Reader) {
	result.ShapedMessage.Message = message
	if sendRequestKey != nil && ownsSendRequestKey(who, message.Author) {
		result.SendRequestKey = sendRequestKey
	}
	result.ShapedMessage.Shape(reader)
}

func (s *Server) RecoveredMessage(ctx context.Context, who model.Actor, point core.MessageRecovery) (model.Message, error) {
	if point.MessageID == "" && point.CommentID != "" {
		return model.Message{}, LaterBuildRecovery()
	}
	message, err := conversationkit.Of(s.Server).LoadMessage(ctx, s.Deps.Store.Pool, "", point.MessageID)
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
	return core.Errorf(apicode.RecoveryUnreadable,
		"the write under this %s made a post this server does not read: send it again under the same key", contracts.IdempotencyKeyHeader)
}

func (s *Server) HydrateMessageThreadRows(ctx context.Context, q core.Queryer, who model.Actor, roots []model.Message) (map[string][]model.MessageDelivery, map[string][]model.Message, error) {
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

func NameMessageScopes(roots []model.Message, chains map[string][]model.Message, scopes map[string]conversationkit.CommentScopes) {
	name := func(message *model.Message) {
		scope := scopes[message.ID]
		message.Scope = scope.Body
		if message.ReplyBlock != nil {
			message.ReplyBlock.Scope = scope.Block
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

func (s *Server) LoadMessageReplyChains(ctx context.Context, q core.Queryer, seedIDs []string, who model.Actor) (map[string][]model.Message, map[string]conversationkit.CommentScopes, error) {
	chains := make(map[string][]model.Message, len(seedIDs))
	for _, id := range seedIDs {
		chains[id] = []model.Message{}
	}
	if len(seedIDs) == 0 {
		return chains, nil, nil
	}
	credential, err := core.CredentialArgumentIn(ctx)
	if err != nil {
		return nil, nil, err
	}
	rows, err := q.Query(ctx, messageReplyChainsQuery, seedIDs, refs.VisibilityArg(who), credential)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var replyIDs []string
	scopes := make(map[string]conversationkit.CommentScopes, len(seedIDs))
	var seedID string
	var seed bool
	var body, block *string
	var reader []byte
	for rows.Next() {
		message, err := conversationkit.ScanMessage(rows, &seedID, &seed, &body, &block, &reader)
		if err != nil {
			return nil, nil, err
		}
		scopes[message.ID] = conversationkit.CommentScopes{Body: model.ScopeNamed(body), Block: model.ScopeNamed(block)}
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
	if err := access.KeepArgument(ctx, reader); err != nil {
		return nil, nil, err
	}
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
		select ` + conversationkit.MessageColumns + `, seed_id::text, seed,
		       ` + refs.ScopeColumn("message", "listed.id", "$2") + `,
		       ` + refs.ReplyBlockScopeColumn("listed.replies_to_block", "$2") + `,
		       ` + core.ReplyVisibility + `
		from listed
		where seed or ` + access.EveryRowSeen(core.ReplyVisibility) + ` or ` + access.MessageClause("listed", core.ReplyVisibility) + `
		order by created_at, id
	`
