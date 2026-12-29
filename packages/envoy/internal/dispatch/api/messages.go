package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"unicode"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type createMessageInput struct {
	Body           string       `json:"body" required:"true"`
	InReplyTo      *string      `json:"in_reply_to"`
	InReplyToBlock *string      `json:"in_reply_to_block"`
	Quote          *string      `json:"quote"`
	Occurrence     *int         `json:"occurrence"`
	Target         *string      `json:"target"`
	Delivery       *string      `json:"delivery"`
	Urgency        *string      `json:"urgency"`
	Actor          *model.Actor `json:"actor"`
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
	var input createMessageInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.postIssueMessage(w, r, input)
}

func (s *server) postIssueMessage(w http.ResponseWriter, r *http.Request, input createMessageInput) {
	r = asMessageRoute(r, true)
	target, delivery, err := validateMessageDelivery(input.Target, input.Delivery)
	if err != nil {
		writeError(w, r, apicode.MessageInput, err.Error())
		return
	}
	if input.Urgency != nil && !validMessageUrgency(*input.Urgency) {
		writeError(w, r, apicode.MessageInput, "urgency must be one of low, med, high, blocking")
		return
	}
	key := r.PathValue("key")
	if err := messageReplyInputRefusal(input.InReplyTo, input.InReplyToBlock, input.Quote, input.Occurrence); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := s.messageReplyParentRefusal(r.Context(), input.InReplyTo, key, ""); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if target == nil && input.InReplyTo != nil {
		caller, human, ok := s.admittedCaller(w, r)
		if !ok {
			return
		}
		if actor, err := recordedActor(r, caller, human, input.Actor); err == nil && actor.Kind == "user" {
			if target, delivery, err = s.threadDelivery(r.Context(), key, *input.InReplyTo); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
		}
	}
	comment := commentInput{
		Body: input.Body, ReplyTo: input.InReplyTo, ReplyToBlock: input.InReplyToBlock, Quote: input.Quote,
		Occurrence: input.Occurrence, Actor: input.Actor, urgency: input.Urgency,
	}
	if target != nil {
		comment.Mentions = []struct {
			Target string `json:"target" required:"true"`
		}{{Target: *target}}
		comment.Delivery = &delivery
	}
	s.validateAndWriteComment(w, r, issueOwner(key), comment, nil)
}

func messageReplyInputRefusal(inReplyTo, block, quote *string, occurrence *int) error {
	if block != nil && inReplyTo == nil {
		return errorf(apicode.InvalidMessage, "in_reply_to_block requires in_reply_to, the message whose block it names")
	}
	return replyQuoteRefusal(apicode.InvalidMessage, "in_reply_to_block", block, quote, occurrence)
}

func (s *server) messageReplyParentRefusal(ctx context.Context, inReplyTo *string, key, session string) error {
	if inReplyTo == nil {
		return nil
	}
	refusal := errorf(apicode.MessageInput, "in_reply_to must identify a message on this issue")
	if key == "" {
		refusal = errorf(apicode.MessageInput, "in_reply_to must identify a message of this session's conversation")
	}
	if _, err := uuid.Parse(*inReplyTo); err != nil {
		return refusal
	}
	var found bool
	var err error
	if key == "" {
		err = s.deps.Store.Pool.QueryRow(ctx, `select exists (select 1 from comments where id = $1 and direct_session_id = $2)`,
			*inReplyTo, session).Scan(&found)
	} else {
		err = s.deps.Store.Pool.QueryRow(ctx, `select exists (select 1 from comments where id = $1 and issue_key = $2)`,
			*inReplyTo, key).Scan(&found)
	}
	if err != nil {
		return fmt.Errorf("read the post in_reply_to names: %w", err)
	}
	if !found {
		return refusal
	}
	return nil
}

func (s *server) threadDelivery(ctx context.Context, key, id string) (*string, string, error) {
	if _, err := uuid.Parse(id); err != nil {
		return nil, "", nil
	}
	var target, delivery *string
	err := s.deps.Store.Pool.QueryRow(ctx, `
		with head as (select coalesce(c.reply_to, c.id) as id from comments c where c.id = $1 and c.issue_key = $2),
		thread as (
			select head.id,
			       (select min(m.target) from comment_mentions m where m.comment_id = head.id and m.added_at is null having count(*) = 1) as target
			from head)
		select thread.target,
		       (select d.delivery from comment_deliveries d join comments t on t.id = d.comment_id
		        where (t.id = thread.id or t.reply_to = thread.id)
		          and (d.target = thread.target or 'session:' || d.session_id = thread.target)
		        order by d.created_at desc, t.created_at desc, t.id desc, d.target desc, d.attempt desc limit 1)
		from thread`, id, key).Scan(&target, &delivery)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && target == nil {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	if delivery == nil {
		return target, "steer", nil
	}
	return target, *delivery, nil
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
	r = asMessageRoute(r, true)
	if !validDelivery(input.Delivery) {
		writeError(w, r, apicode.MessageInput, "delivery must be one of btw, aside, steer")
		return
	}
	if err := messageReplyInputRefusal(input.InReplyTo, input.InReplyToBlock, input.Quote, input.Occurrence); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := s.messageReplyParentRefusal(r.Context(), input.InReplyTo, "", r.PathValue("session_id")); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.writeDirectPost(w, r, actor, directPostInput{
		Body: input.Body, Delivery: &input.Delivery, ReplyTo: input.InReplyTo, ReplyToBlock: input.InReplyToBlock,
		Quote: input.Quote, Occurrence: input.Occurrence, ConnectedOnly: input.ConnectedOnly,
	})
}

type messageRecovery struct {
	CommentID string `json:"comment_id,omitempty"`
	MessageID string `json:"message_id,omitempty"`
	Delivery  string `json:"delivery"`
	LiveView  bool   `json:"live_view,omitempty"`
}

func (point messageRecovery) post() string {
	if point.CommentID != "" {
		return point.CommentID
	}
	return point.MessageID
}

func (s *server) replayAgentMessage(w http.ResponseWriter, r *http.Request, point messageRecovery, _ []byte) {
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	comment, err := s.freshComment(r.Context(), who, point.post())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	accesslog.NoteDirectMessage(r.Context(), comment.ID, point.LiveView && hasLiveViewMessageSource(r))
	WriteJSON(w, http.StatusCreated, newShapedMessage(messageOfComment(comment), wantsDisplayTrees(r)))
}

func (s *server) replayIssueMessage(w http.ResponseWriter, r *http.Request, point messageRecovery, stored []byte) {
	r = asMessageRoute(r, true)
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	comment, err := s.freshComment(r.Context(), who, point.post())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.writeRefreshed(w, r, http.StatusCreated, stored, messageOfComment(comment))
}

func (s *server) rereadMessage(w http.ResponseWriter, r *http.Request, id string, status int, stored []byte) {
	r = asMessageRoute(r, false)
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	comment, err := s.freshComment(r.Context(), who, id)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.writeRefreshed(w, r, status, stored, messageOfComment(comment))
}

func (s *server) rereadMessageReply(w http.ResponseWriter, r *http.Request, id string, status int, stored []byte) {
	r = asMessageRoute(r, true)
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	reply, err := s.freshComment(r.Context(), who, id)
	if errors.Is(err, pgx.ErrNoRows) && s.replayDefinitionAnswer(w, r, id, status, stored) {
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.writeRefreshed(w, r, status, stored, newShapedMessage(messageOfComment(reply), wantsDisplayTrees(r)))
}

func isSessionSwitchCommand(body string) bool {
	command := strings.TrimSpace(body)
	value, found := strings.CutPrefix(command, "/model ")
	if !found {
		value, found = strings.CutPrefix(command, "/effort ")
	}
	return found && value != "" && !strings.ContainsFunc(value, unicode.IsSpace)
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

func (s *server) getMessage(w http.ResponseWriter, r *http.Request) {
	r = asMessageRoute(r, true)
	if !requireUUIDPath(w, r, "message", apicode.MessageIDInput) {
		return
	}
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	comment, err := s.loadComment(r.Context(), s.deps.Store.Pool, id)
	if err == nil && (comment.IssueKey == nil || *comment.IssueKey != r.PathValue("key")) {
		err = pgx.ErrNoRows
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	read, err := s.readMessageThread(r.Context(), who, id, wantsDisplayTrees(r))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, read)
}

func (s *server) getMessageThread(w http.ResponseWriter, r *http.Request) {
	r = asMessageRoute(r, true)
	replaced, ok := s.admitsDirectPostReadAs(w, r)
	if !ok || !requireUUIDPath(w, r, "message", apicode.MessageIDInput) {
		return
	}
	read, err := s.readMessageConversation(r.Context(), s.requestReader(r), r.PathValue("id"), wantsDisplayTrees(r))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	read.ReplacedSession = replaced
	WriteJSON(w, http.StatusOK, read)
}

func (s *server) readMessageConversation(ctx context.Context, who model.Actor, id string, trees bool) (messageRead, error) {
	comment, err := s.loadComment(ctx, s.deps.Store.Pool, id)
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
	if err := loadAnswerTargets(ctx, s.deps.Store.Pool, comments); err != nil {
		return messageRead{}, err
	}
	reads := s.shapeMessageThreads(ctx, comments[:1], map[string][]model.Comment{comments[0].ID: comments[1:]}, trees)
	messagesAtTheCut(ctx, reads, func(int) string { return "" }, trees)
	return reads[0], nil
}

func (s *server) shapeMessageThreads(ctx context.Context, roots []model.Comment, replies map[string][]model.Comment, trees bool) []messageRead {
	reader := s.readDisplayTrees(ctx, trees)
	reads := make([]messageRead, len(roots))
	for index, root := range roots {
		read := &reads[index]
		read.Message.Message = messageOfComment(root)
		read.Message.shape(reader)
		chain := replies[root.ID]
		read.Replies = make([]shapedMessage, len(chain))
		for reply, comment := range chain {
			read.Replies[reply].Message = messageOfComment(comment)
			read.Replies[reply].shape(reader)
		}
	}
	reader.resolve()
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
	pool := s.deps.Store.Pool
	rows, err := pool.Query(ctx, `select `+inboxsql.CommentColumns+` from comments where reply_to = any($1::uuid[]) order by created_at, id`, ids)
	if err != nil {
		return nil, err
	}
	chained, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Comment, error) { return scanComment(row) })
	if err != nil {
		return nil, err
	}
	every, err := s.hydrateCommentReads(ctx, pool, who, who, append(append([]model.Comment{}, roots...), chained...))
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

// messageListedSQL is whether a message list holds the comments row named row, a post of an issue or
// a document: one that was a message, or a post to a recipient that came through a message route,
// whose attempts are marked queues_unknown_session. A page of the release before draws the comments
// beside its message lists, so any other comment here would show twice there.
func messageListedSQL(row string) string {
	return `(` + row + `.moved or exists (
		    select 1 from comment_deliveries sent where sent.comment_id = ` + row + `.id and sent.queues_unknown_session))`
}

var listIssueMessageRootsQuery = `
		select ` + inboxsql.CommentColumns + `
		from comments
		where issue_key = $1 and reply_to is null and ask_id is null and anchor is null
		  and ` + messageListedSQL("comments") + `
		order by created_at, id
	`

func (s *server) listIssueMessages(w http.ResponseWriter, r *http.Request) {
	r = asMessageRoute(r, true)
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
	roots, err := s.issueMessageRoots(r.Context(), r.PathValue("key"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	result, err := s.messageThreadsOf(r.Context(), who, roots, trees)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	messagesAtTheCut(r.Context(), result, elementsOf(""), trees)
	WriteJSON(w, http.StatusOK, result)
}

func (s *server) issueMessageRoots(ctx context.Context, key string) ([]model.Comment, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, listIssueMessageRootsQuery, key)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Comment, error) { return scanComment(row) })
}

func (s *server) listAgentMessages(w http.ResponseWriter, r *http.Request) {
	r = asMessageRoute(r, true)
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
		order by last_moved desc, id desc`, nil, wantsDisplayTrees(r))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, reads)
}

// agentMessageRootsQuery is agentCommentRoots and, as message_roots, those of its roots that a
// message list holds: the session's direct posts, and what messageListedSQL holds of the others.
var agentMessageRootsQuery = agentCommentRoots + `,
	message_roots as (
		select roots.* from roots join comments c using (id)
		where (c.issue_key is null and c.artifact_id is null) or ` + messageListedSQL("c") + `
	)`

func (s *server) agentMessageRoots(w http.ResponseWriter, r *http.Request, unread bool) (model.Actor, model.Actor, []any, bool) {
	caller, _, ok := s.admittedCaller(w, r)
	if !ok {
		return model.Actor{}, model.Actor{}, nil, false
	}
	who, ok := s.actingPerson(w, r)
	if !ok {
		return model.Actor{}, model.Actor{}, nil, false
	}
	session := strings.TrimSpace(r.PathValue("session_id"))
	if session == "" {
		writeError(w, r, apicode.MessageInput, "session id is required")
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
	return agentConversationMessage{shapedMessage: shapedMessageOf(post.shapedComment), SendRequestKey: post.SendRequestKey}
}

func ownsSendRequestKey(who, author model.Actor) bool {
	return who.Kind == "user" && who.Act == nil && who.SameAs(author)
}
