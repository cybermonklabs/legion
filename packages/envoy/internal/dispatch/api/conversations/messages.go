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

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"

	"github.com/sjawhar/envoy/internal/dispatch/model"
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

func (s *Server) createMessage(w http.ResponseWriter, r *http.Request) {
	actor, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	var input core.CreateMessageInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.postIssueMessage(w, r, actor, human, input)
}

func (s *Server) postIssueMessage(w http.ResponseWriter, r *http.Request, actor model.Actor, human bool, input core.CreateMessageInput) {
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
	if err := s.RefuseMissingIssueOnPool(r.Context(), issueKey); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var people []string
	input.MentionPeople = &people
	message, advice, err := conversationkit.Of(s.Server).CreateStoredMessage(r.Context(), "", &issueKey, input, delivery, false, actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusCreated, displaymodel.WithAdvice(issueMessageResponse{
		ShapedMessage: NewShapedMessage(message, texttrees.Wanted(r)), People: people,
	}, advice))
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

func (s *Server) createAgentMessage(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	var input CreateAgentMessageInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.sendAgentMessage(w, r, actor, input)
}

func hasLiveViewMessageSource(r *http.Request) bool {
	return slices.Equal(r.Header.Values(contracts.DispatchMessageSourceHeader), []string{contracts.DispatchLiveViewMessageSource})
}

func (s *Server) sendAgentMessage(w http.ResponseWriter, r *http.Request, actor model.Actor, input CreateAgentMessageInput) {
	messageInput := input.MessageTo(r.PathValue("session_id"))
	messageInput.LiveView = hasLiveViewMessageSource(r)
	messageInput.ReturnPending = actor.Act == nil && webcaps.RequestHasCapability(r, contracts.WebCapabilitySendAtCommit)
	delivery, err := conversationkit.ValidateCreateMessage(&messageInput)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if claim, ok := r.Context().Value(core.RequestKeyClaimKey{}).(core.RequestKeyClaim); ok &&
		ownsSendRequestKey(actor, model.Actor{Kind: "user", ID: claim.Login}) {
		messageInput.SendRequestKey = &claim.Logical
	}
	message, _, err := conversationkit.Of(s.Server).CreateStoredMessage(r.Context(), "", nil, messageInput, delivery, input.ConnectedOnly, actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	noteAgentSend(r.Context(), &message)
	accesslog.NoteDirectMessage(r.Context(), message.ID, messageInput.LiveView)
	core.WriteJSON(w, http.StatusCreated, NewShapedMessage(message, texttrees.Wanted(r)))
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
	accesslog.NoteDirectMessage(r.Context(), message.ID, point.LiveView && hasLiveViewMessageSource(r))
	core.WriteJSON(w, http.StatusCreated, NewShapedMessage(message, texttrees.Wanted(r)))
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
	core.WriteJSON(w, http.StatusOK, read)
}

func (s *Server) getMessageThread(w http.ResponseWriter, r *http.Request) {
	read, ok := s.readableMessageThread(w, r)
	if !ok {
		return
	}
	messagesAtTheCut(r.Context(), []messageRead{read}, func(int) string { return "" }, texttrees.Wanted(r))
	core.WriteJSON(w, http.StatusOK, read)
}

func (s *Server) readableMessageThread(w http.ResponseWriter, r *http.Request) (messageRead, bool) {
	if !core.RequireUUIDPath(w, r, "message", apicode.MessageIDInput) {
		return messageRead{}, false
	}
	return s.readableThreadAs(w, r, r.PathValue("id"), core.RequestSession(r))
}

func (s *Server) readableThreadAs(w http.ResponseWriter, r *http.Request, id, session string) (messageRead, bool) {
	ctx := r.Context()
	var rootID string
	if err := s.Deps.Store.Pool.QueryRow(ctx, core.MessageThreadCTE+`
		select id::text from thread where in_reply_to is null
	`, id).Scan(&rootID); err != nil {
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
		accesslog.NoteActingSession(r.Context(), session)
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

func (s *Server) hydrateMessageThreads(ctx context.Context, who model.Actor, roots []model.Message, trees bool) ([]messageRead, error) {
	deliveries, replies, err := s.HydrateMessageThreadRows(ctx, s.Deps.Store.Pool, who, roots)
	if err != nil {
		return nil, err
	}
	reader := s.ReadDisplayTrees(ctx, trees)
	reads := make([]messageRead, len(roots))
	for index, root := range roots {
		root.Deliveries = deliveries[root.ID]
		reads[index].Message.Message = root
		reads[index].Message.Shape(reader)
		reads[index].Replies = ShapedMessages(replies[root.ID], reader)
	}
	reader.Resolve()
	return reads, nil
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
		core.WriteJSON(w, http.StatusOK, result)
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
	core.WriteJSON(w, http.StatusOK, result)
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

var agentConversationRootsCTE = `
		with recursive` + core.UnreadDirectRepliesCTE + `,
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
	core.WriteJSON(w, http.StatusOK, result)
}

var agentConversationWindow = agentConversationRootsCTE + `,
		ranked as (
			select *, row_number() over (order by moved desc, id desc) as rank from roots
		)
		select ` + conversationkit.MessageColumns + `, unread
		from ranked
		where rank <= 50 or unread
		order by moved desc, id desc
	`

var agentConversationPage = agentConversationRootsCTE + `
	select ` + conversationkit.MessageColumns + `, unread
	from roots
	where not $5::boolean or unread
	order by moved desc, id desc
	limit $6 offset $7`

func conversationVisibility(ctx context.Context, q store.Queryer) ([]byte, error) {
	caller, _, ok := core.AdmittedCallerIn(ctx)
	if !ok {
		return nil, core.ErrNoAdmittedCaller
	}
	viewer, err := access.Resolve(ctx, q, caller)
	if err != nil {
		return nil, err
	}
	return access.VisibilityArgument(viewer), nil
}

func (s *Server) agentConversations(ctx context.Context, actor model.Actor, session string, query *agentMessagesV2Query, trees bool) ([]agentConversationRead, int, error) {
	tx, err := s.Deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback(ctx)
	visibility, err := conversationVisibility(ctx, tx)
	if err != nil {
		return nil, 0, err
	}
	statement := agentConversationWindow
	args := append(core.UnreadDirectRepliesArgs(actor.ID, &session), visibility)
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

func (s *Server) LoadMessageReplyChains(ctx context.Context, q core.Queryer, seedIDs []string, scopeFor *model.Actor) (map[string][]model.Message, map[string]conversationkit.CommentScopes, error) {
	chains := make(map[string][]model.Message, len(seedIDs))
	for _, id := range seedIDs {
		chains[id] = []model.Message{}
	}
	if len(seedIDs) == 0 {
		return chains, nil, nil
	}
	var rows pgx.Rows
	var err error
	if scopeFor == nil {
		rows, err = q.Query(ctx, messageReplyChainsQuery, seedIDs)
	} else {
		rows, err = q.Query(ctx, scopedMessageReplyChainsQuery, seedIDs, refs.VisibilityArg(*scopeFor))
	}
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var replyIDs []string
	var scopes map[string]conversationkit.CommentScopes
	if scopeFor != nil {
		scopes = make(map[string]conversationkit.CommentScopes, len(seedIDs))
	}
	var seedID string
	var seed bool
	var body, block *string
	extra := []any{&seedID}
	if scopeFor != nil {
		extra = append(extra, &seed, &body, &block)
	}
	for rows.Next() {
		message, err := conversationkit.ScanMessage(rows, extra...)
		if err != nil {
			return nil, nil, err
		}
		if scopeFor != nil {
			scopes[message.ID] = conversationkit.CommentScopes{Body: model.ScopeNamed(body), Block: model.ScopeNamed(block)}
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
		select ` + conversationkit.MessageColumns + `, seed_id::text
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
		select ` + conversationkit.MessageColumns + `, seed_id::text, seed,
		       ` + refs.ScopeColumn("message", "listed.id", "$2") + `,
		       ` + refs.ReplyBlockScopeColumn("listed.replies_to_block", "$2") + `
		from listed
		order by created_at, id
	`
