package conversations

import (
	"context"

	"errors"

	"net/http"

	"strings"

	"unicode"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type messageRead struct {
	Message         core.ShapedMessage   `json:"message"`
	Replies         []core.ShapedMessage `json:"replies"`
	ReplacedSession string               `json:"replaced_session,omitempty"`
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
	delivery, err := core.ValidateCreateMessage(&input)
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
	message, advice, err := s.CreateStoredMessage(r.Context(), "", &issueKey, input, delivery, false, actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusCreated, core.WithAdvice(issueMessageResponse{
		ShapedMessage: core.NewShapedMessage(message, core.WantsDisplayTrees(r)), People: people,
	}, advice))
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
	message, err := s.LoadMessage(ctx, pool, "", id)
	if err != nil {
		return model.Message{}, err
	}
	if err := core.HydrateMessageReplyBlocks(ctx, pool, who, &message); err != nil {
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
	s.WriteRefreshed(w, r, status, stored, core.NewShapedMessage(reply, core.WantsDisplayTrees(r)))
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

func messageReplyParentOf(message model.Message) core.MessageReplyParent {
	return core.MessageReplyParent{
		ID:        message.ID,
		ReplyBody: core.MessageReplyPreview(message.Body),
		Target:    message.Target,
		InReplyTo: message.InReplyTo,
		Deleted:   message.DeletedAt != nil,
	}
}

func loadMessageReplyThread(ctx context.Context, tx pgx.Tx, message model.Message) (core.MessageReplyThread, error) {
	parent, err := core.LoadMessageReplyParent(ctx, tx, message.IssueKey, message.Target, message.InReplyTo)
	if err != nil {
		return core.MessageReplyThread{}, err
	}
	if message.InReplyTo == nil {
		return core.MessageReplyThread{}, nil
	}
	if message.ReplyBlock != nil {
		parent.ReplyBody = core.MessageReplyPreview(message.ReplyBlock.Text)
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
	trees := core.WantsDisplayTrees(r)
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
	messagesAtTheCut(r.Context(), []messageRead{read}, func(int) string { return "" }, core.WantsDisplayTrees(r))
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
	root, err := s.LoadMessage(ctx, s.Deps.Store.Pool, "", rootID)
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
	reads, err := s.hydrateMessageThreads(ctx, s.RequestReader(r), []model.Message{root}, core.WantsDisplayTrees(r))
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
	}
	return read, true
}

func (s *Server) threadReplacedSession(r *http.Request, read messageRead, session string, actor model.Actor) (string, error) {
	route := core.MessageTarget(read.Message.Target)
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
	if core.MessageTarget(read.Message.Target) == "session:"+session {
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
	message, err := s.LoadMessage(ctx, s.Deps.Store.Pool, issueKey, id)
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
		reads[index].Replies = core.ShapedMessages(replies[root.ID], reader)
	}
	reader.Resolve()
	return reads, nil
}

var listIssueRootMessagesQuery = `
		select ` + core.MessageColumns + `
		from messages
		where issue_key = $1 and in_reply_to is null
		order by created_at, id
	`

func (s *Server) listIssueMessages(w http.ResponseWriter, r *http.Request) {
	who, ok := s.ActingReader(w, r)
	if !ok || core.RefuseThreadPageAtCut(w, r) {
		return
	}
	page, err := core.ParseThreadPage(r.URL.Query(), "in", "none")
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	trees := core.WantsDisplayTrees(r)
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
	messagesAtTheCut(r.Context(), result, core.ElementsOf(""), trees)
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
		root, err := core.ScanMessage(rows)
		if err != nil {
			return nil, err
		}
		roots = append(roots, root)
	}
	return roots, rows.Err()
}
