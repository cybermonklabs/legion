package api

import (
	"context"
	"errors"

	"net/http"

	"strings"
	"unicode"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/threadpage"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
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

func (s *server) createMessage(w http.ResponseWriter, r *http.Request) {
	var input core.CreateMessageInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.postIssueMessage(w, r, input)
}

func (s *server) postIssueMessage(w http.ResponseWriter, r *http.Request, input core.CreateMessageInput) {
	r = core.AsMessageRoute(r, true)
	caller, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	key := r.PathValue("key")
	comment, err := s.IssueMessageComment(r.Context(), s.Database(), key, input, func() bool {
		actor, err := s.RecordedActor(r, caller, human, input.Actor)
		return err == nil && actor.Kind == "user"
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.ValidateAndWriteComment(w, r, core.IssueOwner(key), comment, nil)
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
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	var input createAgentMessageInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.sendAgentMessage(w, r, actor, input)
}

// agentMessageRefusal is what refuses a message to session before the comment it is stored as is read.
func (s *server) agentMessageRefusal(ctx context.Context, q core.Queryer, session string, input createAgentMessageInput) error {
	if !core.ValidDelivery(input.Delivery) {
		return core.InputErrorf("delivery", apicode.MessageInput, "delivery must be one of btw, aside, steer")
	}
	if err := core.MessageReplyInputRefusal(input.InReplyTo, input.InReplyToBlock, input.Quote, input.Occurrence); err != nil {
		return err
	}
	return s.MessageReplyParentRefusal(ctx, q, input.InReplyTo, "", session)
}

func (input createAgentMessageInput) directPost() directPostInput {
	return directPostInput{
		Body: input.Body, Delivery: &input.Delivery, ReplyTo: input.InReplyTo, ReplyToBlock: input.InReplyToBlock,
		Quote: input.Quote, Occurrence: input.Occurrence, ConnectedOnly: input.ConnectedOnly,
	}
}

func (s *server) sendAgentMessage(w http.ResponseWriter, r *http.Request, actor model.Actor, input createAgentMessageInput) {
	r = core.AsMessageRoute(r, true)
	if err := s.agentMessageRefusal(r.Context(), s.Database(), r.PathValue("session_id"), input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.writeDirectPost(w, r, actor, input.directPost())
}

func (s *server) replayAgentMessage(w http.ResponseWriter, r *http.Request, point core.MessageRecovery, _ []byte) {
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	comment, err := s.FreshComment(r.Context(), who, point.Post())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	accesslog.NoteDirectMessage(r.Context(), comment.ID, point.LiveView && core.HasLiveViewMessageSource(r))
	core.WriteJSON(w, http.StatusCreated, core.NewShapedMessage(core.MessageOfComment(comment), texttrees.Wanted(r)))
}

func (s *server) replayIssueMessage(w http.ResponseWriter, r *http.Request, point core.MessageRecovery, stored []byte) {
	r = core.AsMessageRoute(r, true)
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	comment, err := s.FreshComment(r.Context(), who, point.Post())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.WriteRefreshed(w, r, http.StatusCreated, stored, core.NewShapedMessage(core.MessageOfComment(comment), texttrees.Wanted(r)))
}

func (s *server) rereadMessage(w http.ResponseWriter, r *http.Request, id string, status int, stored []byte) {
	r = core.AsMessageRoute(r, false)
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	comment, err := s.FreshComment(r.Context(), who, id)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.WriteRefreshed(w, r, status, stored, core.MessageOfComment(comment))
}

func (s *server) rereadMessageReply(w http.ResponseWriter, r *http.Request, id string, status int, stored []byte) {
	r = core.AsMessageRoute(r, true)
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	reply, err := s.FreshComment(r.Context(), who, id)
	if errors.Is(err, pgx.ErrNoRows) && s.replayDefinitionAnswer(w, r, id, status, stored) {
		return
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.WriteRefreshed(w, r, status, stored, core.NewShapedMessage(core.MessageOfComment(reply), texttrees.Wanted(r)))
}

func isSessionSwitchCommand(body string) bool {
	command := strings.TrimSpace(body)
	value, found := strings.CutPrefix(command, "/model ")
	if !found {
		value, found = strings.CutPrefix(command, "/effort ")
	}
	return found && value != "" && !strings.ContainsFunc(value, unicode.IsSpace)
}

func (s *server) getMessage(w http.ResponseWriter, r *http.Request) {
	r = core.AsMessageRoute(r, true)
	if !core.RequireUUIDPath(w, r, "message", apicode.MessageIDInput) {
		return
	}
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	comment, err := s.LoadComment(r.Context(), s.Deps.Store.Pool, id)
	if err == nil && (comment.IssueKey == nil || *comment.IssueKey != r.PathValue("key")) {
		err = pgx.ErrNoRows
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	read, err := s.readMessageThread(r.Context(), who, id, texttrees.Wanted(r))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, read)
}

func (s *server) getMessageThread(w http.ResponseWriter, r *http.Request) {
	r = core.AsMessageRoute(r, true)
	replaced, ok := s.admitsDirectPostReadAs(w, r)
	if !ok || !core.RequireUUIDPath(w, r, "message", apicode.MessageIDInput) {
		return
	}
	read, err := s.readMessageConversation(r.Context(), s.RequestReader(r), r.PathValue("id"), texttrees.Wanted(r))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	read.ReplacedSession = replaced
	core.WriteJSON(w, http.StatusOK, read)
}

func (s *server) readMessageConversation(ctx context.Context, who model.Actor, id string, trees bool) (messageRead, error) {
	comment, err := s.LoadComment(ctx, s.Deps.Store.Pool, id)
	if err != nil {
		return messageRead{}, err
	}
	if comment.ReplyTo != nil {
		id = *comment.ReplyTo
	}
	return s.readMessageThread(ctx, who, id, trees)
}

func (s *server) readMessageThread(ctx context.Context, who model.Actor, id string, trees bool) (messageRead, error) {
	comments, err := s.readCommentThreadRows(ctx, who, id)
	if err != nil {
		return messageRead{}, err
	}
	if err := core.LoadAnswerTargets(ctx, s.Deps.Store.Pool, comments); err != nil {
		return messageRead{}, err
	}
	reads := s.shapeMessageThreads(ctx, comments[:1], map[string][]model.Comment{comments[0].ID: comments[1:]}, trees)
	messagesAtTheCut(ctx, reads, func(int) string { return "" }, trees)
	return reads[0], nil
}

func (s *server) shapeMessageThreads(ctx context.Context, roots []model.Comment, replies map[string][]model.Comment, trees bool) []messageRead {
	reader := s.ReadDisplayTrees(ctx, trees)
	reads := make([]messageRead, len(roots))
	for index, root := range roots {
		read := &reads[index]
		read.Message.Message = core.MessageOfComment(root)
		read.Message.Shape(reader)
		chain := replies[root.ID]
		read.Replies = make([]core.ShapedMessage, len(chain))
		for reply, comment := range chain {
			read.Replies[reply].Message = core.MessageOfComment(comment)
			read.Replies[reply].Shape(reader)
		}
	}
	reader.Resolve()
	return reads
}

func (s *server) messageThreadsOf(ctx context.Context, who model.Actor, roots []model.Comment, trees bool) ([]messageRead, error) {
	if len(roots) == 0 {
		return []messageRead{}, nil
	}
	ids := make([]string, len(roots))
	for index, root := range roots {
		ids[index] = root.ID
	}
	pool := s.Deps.Store.Pool
	rows, err := pool.Query(ctx, `select `+inboxsql.CommentColumns+` from comments where reply_to = any($1::uuid[]) order by created_at, id`, ids)
	if err != nil {
		return nil, err
	}
	chained, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Comment, error) { return core.ScanComment(row) })
	if err != nil {
		return nil, err
	}
	every, err := s.HydrateCommentReads(ctx, pool, who, who, append(append([]model.Comment{}, roots...), chained...))
	if err != nil {
		return nil, err
	}
	roots, chained = every[:len(roots)], every[len(roots):]
	replies := make(map[string][]model.Comment, len(roots))
	for _, reply := range chained {
		replies[*reply.ReplyTo] = append(replies[*reply.ReplyTo], reply)
	}
	return s.shapeMessageThreads(ctx, roots, replies, trees), nil
}

var listIssueMessageRootsQuery = `
		select ` + inboxsql.CommentColumns + `
		from comments
		where issue_key = $1 and reply_to is null and ask_id is null and anchor is null
		  and ` + messageListedSQL("comments") + `
		order by created_at, id
	`

func messageListedSQL(row string) string {
	return `(` + row + `.moved or exists (
		    select 1 from comment_deliveries sent where sent.comment_id = ` + row + `.id and sent.queues_unknown_session))`
}

func (s *server) listIssueMessages(w http.ResponseWriter, r *http.Request) {
	r = core.AsMessageRoute(r, true)
	who, ok := s.ActingReader(w, r)
	if !ok || core.RefuseThreadPageAtCut(w, r) {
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
	roots, err := s.issueMessageRoots(r.Context(), r.PathValue("key"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	result, err := s.messageThreadsOf(r.Context(), who, roots, trees)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	messagesAtTheCut(r.Context(), result, asof.ElementsOf(""), trees)
	core.WriteJSON(w, http.StatusOK, result)
}

func (s *server) issueMessageRoots(ctx context.Context, key string) ([]model.Comment, error) {
	rows, err := s.Deps.Store.Pool.Query(ctx, listIssueMessageRootsQuery, key)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Comment, error) { return core.ScanComment(row) })
}

func (s *server) listAgentMessages(w http.ResponseWriter, r *http.Request) {
	r = core.AsMessageRoute(r, true)
	who, caller, args, ok := s.agentMessageRoots(w, r, false)
	if !ok {
		return
	}
	reads, _, err := s.agentConversations(r.Context(), who, caller, args[:4], "", agentMessageRootsQuery+`,
		ranked as (
			select id, unread, last_moved, row_number() over (order by last_moved desc, id desc) as rank from message_roots
		)
		select `+inboxsql.CommentColumns+`, unread
		from comments join ranked using (id)
		where rank <= 50 or unread
		order by last_moved desc, id desc`, nil, texttrees.Wanted(r))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, reads)
}

var agentMessageRootsQuery = agentCommentRoots + `,
	message_roots as (
		select roots.* from roots join comments c using (id)
		where (c.issue_key is null and c.artifact_id is null) or ` + messageListedSQL("c") + `
	)`

func (s *server) agentMessageRoots(w http.ResponseWriter, r *http.Request, unread bool) (model.Actor, model.Actor, []any, bool) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return model.Actor{}, model.Actor{}, nil, false
	}
	who, ok := s.ActingPerson(w, r)
	if !ok {
		return model.Actor{}, model.Actor{}, nil, false
	}
	session := strings.TrimSpace(r.PathValue("session_id"))
	if session == "" {
		core.WriteError(w, r, apicode.MessageInput, "session id is required")
		return model.Actor{}, model.Actor{}, nil, false
	}
	return who, caller, []any{model.CanonicalLogin(who.ID), who.ID, session, nil, unread}, true
}

func (s *server) agentConversations(
	ctx context.Context, who, caller model.Actor, args []any, count, roots string, more []any, trees bool,
) ([]agentConversationRead, int, error) {
	listed, total, err := s.agentCommentReads(ctx, who, caller, args, count, roots, more, trees)
	if err != nil {
		return nil, 0, err
	}
	reads := make([]agentConversationRead, len(listed))
	for index, row := range listed {
		reads[index] = agentConversationRead{
			Message: agentConversationMessageOf(row.agentComment), Replies: make([]agentConversationMessage, len(row.Replies)), Unread: row.Unread,
		}
		for reply, comment := range row.Replies {
			reads[index].Replies[reply] = agentConversationMessageOf(comment)
		}
	}
	return reads, total, nil
}

func agentConversationMessageOf(post agentComment) agentConversationMessage {
	return agentConversationMessage{ShapedMessage: core.ShapedMessageOf(post.ShapedComment), SendRequestKey: post.SendRequestKey}
}

func ownsSendRequestKey(who, author model.Actor) bool {
	return who.Kind == "user" && who.Act == nil && who.SameAs(author)
}
