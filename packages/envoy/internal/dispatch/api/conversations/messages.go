package conversations

import (
	"context"
	"errors"

	"net/http"

	"strings"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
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

func (s *Server) createMessage(w http.ResponseWriter, r *http.Request, _ core.RecoveryHandle[core.MessageRecovery]) {
	var input core.CreateMessageInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.postIssueMessage(w, r, input)
}

func (s *Server) postIssueMessage(w http.ResponseWriter, r *http.Request, input core.CreateMessageInput) {
	r = conversationkit.AsMessageRoute(r, true)
	caller, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	key := r.PathValue("key")
	comment, err := conversationkit.Of(s.Server).IssueMessageComment(r.Context(), s.Database(), key, input, func() bool {
		actor, err := s.RecordedActor(r, caller, human, input.Actor)
		return err == nil && actor.Kind == "user"
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
<<<<<<< HEAD
	issueKey := r.PathValue("key")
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
	routing.WriteJSON(w, http.StatusCreated, displaymodel.WithAdvice(issueMessageResponse{
		ShapedMessage: NewShapedMessage(message, texttrees.Wanted(r)), People: people,
	}, advice))
=======
	conversationkit.Of(s.Server).ValidateAndWriteComment(w, r, core.IssueOwner(key), comment, nil, core.RecoveryHandle[core.CommentRecovery]{})
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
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

func (s *Server) createAgentMessage(w http.ResponseWriter, r *http.Request, _ core.RecoveryHandle[core.MessageRecovery]) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	var input CreateAgentMessageInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.SendAgentMessage(w, r, actor, input)
}

// agentMessageRefusal is what refuses a message to session before the comment it is stored as is read.
func (s *Server) AgentMessageRefusal(ctx context.Context, q core.Queryer, session string, input CreateAgentMessageInput) error {
	if _, _, err := conversationkit.ValidateMessageDelivery(new("session:"+session), &input.Delivery); err != nil {
		return err
	}
	if err := conversationkit.MessageReplyInputRefusal(input.InReplyTo, input.InReplyToBlock, input.Quote, input.Occurrence); err != nil {
		return err
	}
	return conversationkit.Of(s.Server).MessageReplyParentRefusal(ctx, q, input.InReplyTo, "", session)
}

func (input CreateAgentMessageInput) DirectPost() directPostInput {
	return directPostInput{
		Body: input.Body, Delivery: &input.Delivery, ReplyTo: input.InReplyTo, ReplyToBlock: input.InReplyToBlock,
		Quote: input.Quote, Occurrence: input.Occurrence, ConnectedOnly: input.ConnectedOnly,
	}
}

func (s *Server) SendAgentMessage(w http.ResponseWriter, r *http.Request, actor model.Actor, input CreateAgentMessageInput) {
	r = conversationkit.AsMessageRoute(r, true)
	if err := s.AgentMessageRefusal(r.Context(), s.Database(), r.PathValue("session_id"), input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.writeDirectPost(w, r, actor, input.DirectPost(), core.RecoveryHandle[core.CommentRecovery]{})
}

func (s *Server) replayAgentMessage(w http.ResponseWriter, r *http.Request, point core.MessageRecovery, _ []byte) {
	comment, _, ok := s.repeatedDirectPost(w, r, point)
	if !ok {
		return
	}
	core.WriteJSON(w, http.StatusCreated, core.NewShapedMessage(core.MessageOfComment(comment), texttrees.Wanted(r)))
}

func (s *Server) replayIssueMessage(w http.ResponseWriter, r *http.Request, point core.MessageRecovery, stored []byte) {
	r = conversationkit.AsMessageRoute(r, true)
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	comment, err := conversationkit.Of(s.Server).FreshComment(r.Context(), s.Deps.Store.Pool, who, point.Post())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.WriteRefreshed(w, r, http.StatusCreated, stored, core.NewShapedMessage(core.MessageOfComment(comment), texttrees.Wanted(r)))
}

func (s *Server) rereadMessage(w http.ResponseWriter, r *http.Request, id string, status int, stored []byte) {
	r = conversationkit.AsMessageRoute(r, false)
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	comment, err := conversationkit.Of(s.Server).FreshComment(r.Context(), s.Deps.Store.Pool, who, id)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.WriteRefreshed(w, r, status, stored, core.MessageOfComment(comment))
}

func (s *Server) rereadMessageReply(w http.ResponseWriter, r *http.Request, id string, status int, stored []byte) {
	r = conversationkit.AsMessageRoute(r, true)
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	reply, err := conversationkit.Of(s.Server).FreshComment(r.Context(), s.Deps.Store.Pool, who, id)
	if errors.Is(err, pgx.ErrNoRows) && s.replayDefinitionAnswer(w, r, id, status, stored) {
		return
	}
	if err == nil && status == http.StatusOK && reply.DirectSessionID != nil {
		// A repeated report of a delivery gives out the answer that another agent can have written.
		err = s.RefuseUnreadDirectPost(r.Context(), s.Deps.Store.Pool, reply.ID, core.ErrMessageMissing)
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

func (s *Server) getMessage(w http.ResponseWriter, r *http.Request) {
	r = conversationkit.AsMessageRoute(r, true)
	if !core.RequireUUIDPath(w, r, "message", apicode.MessageIDInput) {
		return
	}
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	comment, err := conversationkit.Of(s.Server).LoadComment(r.Context(), s.Deps.Store.Pool, id)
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

func (s *Server) getMessageThread(w http.ResponseWriter, r *http.Request) {
	r = conversationkit.AsMessageRoute(r, true)
	replaced, ok := s.admitsDirectPostReadAs(w, r)
	if !ok || !core.RequireUUIDPath(w, r, "message", apicode.MessageIDInput) {
		return
	}
	read, err := s.readMessageConversation(r.Context(), s.RequestReader(r), r.PathValue("id"), core.Errorf(apicode.NotFound, "message not found"), texttrees.Wanted(r))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	read.ReplacedSession = replaced
	core.WriteJSON(w, http.StatusOK, read)
}

// readMessageConversation answers the thread of message id. Its opening message is another one where id is a reply, and a caller who may
// not read that one gets missing: the thread stands on it.
func (s *Server) readMessageConversation(ctx context.Context, who model.Actor, id string, missing error, trees bool) (messageRead, error) {
	comment, err := conversationkit.Of(s.Server).LoadComment(ctx, s.Deps.Store.Pool, id)
	if err != nil {
		return messageRead{}, err
	}
	if comment.ReplyTo != nil {
		id = *comment.ReplyTo
		if comment.DirectSessionID != nil {
			if err := s.RefuseUnreadDirectPost(ctx, s.Deps.Store.Pool, id, missing); err != nil {
				return messageRead{}, err
			}
		}
	}
	return s.readMessageThread(ctx, who, id, trees)
}

func (s *Server) readMessageThread(ctx context.Context, who model.Actor, id string, trees bool) (messageRead, error) {
	comments, err := s.readCommentThreadRows(ctx, who, id)
	if err != nil {
		return messageRead{}, err
	}
	if err := core.LoadAnswerTargets(ctx, s.Deps.Store.Pool, comments); err != nil {
		return messageRead{}, err
	}
	rows := messageThreadRows{roots: comments[:1], replies: map[string][]model.Comment{comments[0].ID: comments[1:]}}
	reads := s.shapeMessageThreads(ctx, rows, trees)
	messagesAtTheCut(ctx, reads, func(int) string { return "" }, trees)
	return reads[0], nil
}

type messageThreadRows struct {
	roots   []model.Comment
	replies map[string][]model.Comment
}

func (s *Server) shapeMessageThreads(ctx context.Context, rows messageThreadRows, trees bool) []messageRead {
	reader := s.ReadDisplayTrees(ctx, trees)
	reads := make([]messageRead, len(rows.roots))
	for index, root := range rows.roots {
		read := &reads[index]
		read.Message.Message = core.MessageOfComment(root)
		read.Message.Shape(reader)
		chain := rows.replies[root.ID]
		read.Replies = make([]core.ShapedMessage, len(chain))
		for reply, comment := range chain {
			read.Replies[reply].Message = core.MessageOfComment(comment)
			read.Replies[reply].Shape(reader)
		}
	}
	reader.Resolve()
	return reads
}

func (s *Server) messageThreadsOf(ctx context.Context, who model.Actor, roots []model.Comment, trees bool) ([]messageRead, error) {
	rows, err := s.readMessageThreadRows(ctx, s.Deps.Store.Pool, who, roots)
	if err != nil {
		return nil, err
	}
	return s.shapeMessageThreads(ctx, rows, trees), nil
}

func (s *Server) readMessageThreadRows(ctx context.Context, q core.Queryer, who model.Actor, roots []model.Comment) (messageThreadRows, error) {
	if len(roots) == 0 {
		return messageThreadRows{}, nil
	}
	ids := make([]string, len(roots))
	for index, root := range roots {
		ids[index] = root.ID
	}
	rows, err := q.Query(ctx, `select `+inboxsql.CommentColumns+` from comments where reply_to = any($1::uuid[]) order by created_at, id`, ids)
	if err != nil {
		return messageThreadRows{}, err
	}
	chained, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Comment, error) { return conversationkit.ScanComment(row) })
	if err != nil {
		return messageThreadRows{}, err
	}
	every, err := conversationkit.Of(s.Server).HydrateCommentReads(ctx, q, who, who, append(append([]model.Comment{}, roots...), chained...))
	if err != nil {
		return messageThreadRows{}, err
	}
	read := messageThreadRows{roots: every[:len(roots)], replies: make(map[string][]model.Comment, len(roots))}
	for _, reply := range every[len(roots):] {
		read.replies[*reply.ReplyTo] = append(read.replies[*reply.ReplyTo], reply)
	}
	return read, nil
}

var listIssueMessageRootsQuery = `
		select ` + inboxsql.CommentColumns + `
		from comments
		where issue_key = $1 and reply_to is null and ask_id is null and anchor is null
		  and ` + core.MessageListedSQL("comments") + `
		order by created_at, id
	`

func (s *Server) listIssueMessages(w http.ResponseWriter, r *http.Request) {
	r = conversationkit.AsMessageRoute(r, true)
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
	routing.WriteJSON(w, http.StatusOK, result)
}

func (s *Server) issueMessageRoots(ctx context.Context, key string) ([]model.Comment, error) {
	rows, err := s.Deps.Store.Pool.Query(ctx, listIssueMessageRootsQuery, key)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Comment, error) { return conversationkit.ScanComment(row) })
}

func (s *Server) ListAgentMessages(w http.ResponseWriter, r *http.Request) {
	r = conversationkit.AsMessageRoute(r, true)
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
		where (c.issue_key is null and c.artifact_id is null) or ` + core.MessageListedSQL("c") + `
	)`

func (s *Server) agentMessageRoots(w http.ResponseWriter, r *http.Request, unread bool) (model.Actor, model.Actor, []any, bool) {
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

func (s *Server) agentConversations(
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
