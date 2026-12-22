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
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The message routes read and write comments: an issue message is an issue comment, its target
// its one mention and its in_reply_to its reply_to, and an agent message is a direct post
// (message_shape.go). Each answers in a message's read shape.

type createMessageInput struct {
	Body      string  `json:"body" required:"true"`
	InReplyTo *string `json:"in_reply_to"`
	// InReplyToBlock is the id of the block of message InReplyTo the reply answers ("b2"). Quote
	// and Occurrence are the words of that block the reply quotes, in its plain text, and which
	// of their matches in the block they are, counted from 0, as model.AnchorInput holds them for
	// a document's text.
	InReplyToBlock *string      `json:"in_reply_to_block"`
	Quote          *string      `json:"quote"`
	Occurrence     *int         `json:"occurrence"`
	Target         *string      `json:"target"`
	Delivery       *string      `json:"delivery"`
	Urgency        *string      `json:"urgency"`
	Actor          *model.Actor `json:"actor"`
}

// messageRead is one conversation as a route answers it: its root message and every message
// replying to it, each shaped for the dashboard (shapedMessage) so a caller that asked for the
// display trees is given them beside every body.
type messageRead struct {
	Message shapedMessage   `json:"message"`
	Replies []shapedMessage `json:"replies"`
	// ReplacedSession is set only when the listener confirmed this reader replaced the root
	// message's original recipient. Its deliveries still name that original session.
	ReplacedSession string `json:"replaced_session,omitempty"`
}

// agentConversationMessage is a stored message with its optional correlation for its author.
type agentConversationMessage struct {
	shapedMessage
	SendRequestKey *string `json:"send_request_key,omitempty" description:"The request key of a direct Send, returned only to its author acting as themselves."`
}

type agentConversationRead struct {
	Message agentConversationMessage   `json:"message"`
	Replies []agentConversationMessage `json:"replies"`
	// Unread is this conversation's own unread verdict for the caller, the one the agent list of
	// comments reads (agentCommentRootsCTE), so a client never re-derives it from timestamps.
	Unread bool `json:"unread,omitempty"`
}

func (s *server) createMessage(w http.ResponseWriter, r *http.Request) {
	if _, _, err := s.optionalActor(r); err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	var input createMessageInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.postIssueMessage(w, r, input)
}

// postIssueMessage writes the message input asks on the issue the path's {key} names, once the
// route has read its body, as the comment POST /issues/{key}/comments writes (writeComment): its
// target is its one mention, its in_reply_to its reply_to, and its urgency its attempt's. A
// person's reply that names no target is delivered as its thread was, to the one mention of the
// thread's head in the mode the thread was last sent in (threadDelivery). It is the work of POST
// /api/v1/issues/{key}/messages and POST /api/v2/issues/{key}/messages, and answers 201 the
// message with the write's advice, or the refusal.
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
		if actor, err := s.actorFrom(r, input.Actor); err == nil && actor.Kind == "user" {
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
	s.writeComment(w, r, issueOwner(key), comment, nil)
}

// messageReplyInputRefusal refuses, in a message route's words, the reply fields the comment write
// would refuse in its own: in_reply_to_block with no in_reply_to, and a quote or occurrence the
// block field does not carry (replyQuoteRefusal).
func messageReplyInputRefusal(inReplyTo, block, quote *string, occurrence *int) error {
	if block != nil && inReplyTo == nil {
		return errorf(apicode.InvalidMessage, "in_reply_to_block requires in_reply_to, the message whose block it names")
	}
	return replyQuoteRefusal(apicode.InvalidMessage, "in_reply_to_block", block, quote, occurrence)
}

// messageReplyParentRefusal refuses 400 MESSAGE_INPUT an in_reply_to that names no post of the
// conversation the write goes to, as the message routes did: a post of issue key, or, where key is
// empty, of session's direct conversation. It takes no lock; the write reads the parent again under
// its own and refuses one deleted since.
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
	// Each statement is a constant at its call, so the keyed-write rule reads it as the read it is.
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

// threadDelivery is how the thread of comment id on issue key was delivered: the one mention of
// its head and the mode of its latest attempt, steer where none was sent; nil for a thread whose
// head names no one mention, and for an id that is no comment of the issue, which the write then
// refuses itself.
func (s *server) threadDelivery(ctx context.Context, key, id string) (*string, string, error) {
	if _, err := uuid.Parse(id); err != nil {
		return nil, "", nil
	}
	var target, delivery *string
	err := s.deps.Store.Pool.QueryRow(ctx, `
		with head as (select coalesce(c.reply_to, c.id) as id from comments c where c.id = $1 and c.issue_key = $2)
		select (select min(m.target) from comment_mentions m where m.comment_id = head.id having count(*) = 1),
		       (select d.delivery from comment_deliveries d join comments t on t.id = d.comment_id
		        where t.id = head.id or t.reply_to = head.id
		        order by d.created_at desc, d.attempt desc limit 1)
		from head`, id, key).Scan(&target, &delivery)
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

// createAgentMessageInput is the body of POST /api/v1/agents/{session_id}/messages and of POST
// /api/v2/agents/{session_id}/messages.
type createAgentMessageInput struct {
	Body           string  `json:"body" required:"true"`
	Delivery       string  `json:"delivery" required:"true"`
	InReplyTo      *string `json:"in_reply_to"`
	InReplyToBlock *string `json:"in_reply_to_block"`
	// Quote and Occurrence are the words of block InReplyToBlock the reply quotes, as
	// createMessageInput's.
	Quote      *string `json:"quote"`
	Occurrence *int    `json:"occurrence"`
	// ConnectedOnly asks that this message reach a session that is running now or not at all:
	// the send is made with the listener's connected_only, which refuses a session the listener
	// knows and that is not running rather than storing the message for it, and the attempt
	// records that refusal as its failure, as it does on every later attempt of the message. The
	// live view's model and thinking switch sets it; a switch sent without it, from a tab loaded
	// before the field existed, is held to a running session all the same
	// (isSessionSwitchComment), as a person's own Send or Aside (not one an agent wrote for them)
	// whose body is one switch line. Every other send that leaves it out is queued for a stopped
	// session, and the listener hands it the message when it runs again. An issue message takes
	// no such field: a stopped session's is queued whatever its body says.
	ConnectedOnly bool `json:"connected_only"`
}

// createAgentMessage is POST /api/v1/agents/{session_id}/messages: a person's send to one session.
// A send under an Idempotency-Key commits its post as the key's recovery point, and a repeat is
// answered from it (replayAgentMessage).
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

// sendAgentMessage sends the message input asks to the session the path's {session_id} names, as
// the person actor, once the route has read its body: a direct post to that session, a reply in
// its conversation where in_reply_to names one of its posts (writeDirectPost). It is the work of
// POST /api/v1/agents/{session_id}/messages and POST /api/v2/agents/{session_id}/messages, and
// answers 201 the message with its first attempt as the relay settled it within a second of the
// commit, or pending, or the refusal.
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

// messageRecovery is the recovery point a keyed message write commits with its post
// (bindRequestKeyRecovery): the post, as the comment it is, its delivery mode, and whether the
// original send carried the live-view marker. A point a process of the release before committed
// names the post as the message it wrote, the id of the comment the copy or the mirror made of it.
type messageRecovery struct {
	CommentID string `json:"comment_id,omitempty"`
	MessageID string `json:"message_id,omitempty"`
	Delivery  string `json:"delivery"`
	LiveView  bool   `json:"live_view,omitempty"`
}

// post is the id of the post point names.
func (point messageRecovery) post() string {
	if point.CommentID != "" {
		return point.CommentID
	}
	return point.MessageID
}

// replayAgentMessage answers a repeat of a keyed single-session send whose post committed: the
// post as it stands (freshComment), as a message under the send's own 201. It is read from the
// database alone and sends nothing: the write committed its delivery intent, which the outbox
// relays, so a repeat never fails because the listener is down.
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
	// Replay notes no direct send, so this request line has no timing message_id; it still
	// records the separate dispatch_message_id for source attribution.
	accesslog.NoteDirectMessage(r.Context(), comment.ID, point.LiveView && hasLiveViewMessageSource(r))
	WriteJSON(w, http.StatusCreated, newShapedMessage(messageOfComment(comment), wantsDisplayTrees(r)))
}

// replayIssueMessage answers a repeat of a keyed issue message whose post committed: the post as
// it stands (freshComment), as a message in the first answer's shape - its advice kept - under
// the post's own 201.
func (s *server) replayIssueMessage(w http.ResponseWriter, r *http.Request, point messageRecovery, stored []byte) {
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

// rereadMessage is the keyedReread of PATCH /api/v1/messages/{id} and of PATCH and DELETE
// /api/v2/messages/{id}: the post as it stands now, read for the caller the repeat answers
// (freshComment), as the bare message the edit and the delete answer.
func (s *server) rereadMessage(w http.ResponseWriter, r *http.Request, id string, status int, stored []byte) {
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

// rereadMessageReply is the keyedReread of POST /api/v1/messages/{id}/reply and POST
// /api/v2/messages/{id}/replies, whose answer is the reply, not the post the path names: the reply
// as it stands now, read for the caller the repeat answers (freshComment), shaped as the route
// answers it (replyRead), its duplicate mark kept from the first answer. A reply to a definition's
// side question is kept with the definition and no comment row: its kept answer names the
// definition, and is replayed as the key kept it (replayDefinitionAnswer).
func (s *server) rereadMessageReply(w http.ResponseWriter, r *http.Request, id string, status int, stored []byte) {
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

// isSessionSwitchCommand reports whether body is a model or thinking switch line, the line the
// live view's switch writes: the whole body, trimmed, is one `/model <value>` or `/effort <value>`
// line, its value not empty and holding no whitespace (switchMessageInput in
// packages/dispatch/web/src/features/agent-view/use-session-switch.ts, and switchCommand there
// in the release before it). A body that only mentions /model in its prose is not one. The body
// alone decides nothing: isSessionSwitchComment judges whether a send of it would switch the
// session.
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

// getMessage is GET /api/v1/issues/{key}/messages/{id}: the comment of the issue the id names and
// every comment replying to it, as a message route answers a conversation (readMessageThread). An
// id no comment of the issue holds, a direct post's among them, is 404.
func (s *server) getMessage(w http.ResponseWriter, r *http.Request) {
	r = asMessageRoute(r, true)
	if !s.requireAuthenticated(w, r) || !requireUUIDPath(w, r, "message", apicode.MessageIDInput) {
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

// getMessageThread is GET /api/v1/messages/{id}: the conversation the id's comment belongs to,
// read by the id of any post in it: its head and every reply, oldest first. It is read under the
// comment's own read rule (admitsDirectPostRead), so a post of a direct conversation is read by
// the person scope, by its session, a session that wrote in it, or one the listener confirms as
// its session's successor, which the answer names in replaced_session.
func (s *server) getMessageThread(w http.ResponseWriter, r *http.Request) {
	r = asMessageRoute(r, true)
	replaced, ok := s.admitsDirectPostReadAs(w, r)
	if !ok || !s.requireAuthenticated(w, r) || !requireUUIDPath(w, r, "message", apicode.MessageIDInput) {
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

// readMessageConversation is the conversation comment id belongs to, read from the head of its
// thread (readMessageThread); a comment that does not exist is pgx.ErrNoRows.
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

// readMessageThread is comment id and every comment replying to it, read for who as the comment
// routes read them (readCommentThreadRows), as a message route answers a conversation: each post a
// message, shaped for the dashboard, and at a cut what the cut leaves out of each at its place in
// that answer (messagesAtTheCut).
func (s *server) readMessageThread(ctx context.Context, who model.Actor, id string, trees bool) (messageRead, error) {
	comment, replies, err := s.readCommentThreadRows(ctx, s.deps.Store.Pool, who, id)
	if err != nil {
		return messageRead{}, err
	}
	reads := s.shapeMessageThreads(ctx, []model.Comment{comment}, map[string][]model.Comment{comment.ID: replies}, trees)
	messagesAtTheCut(ctx, reads, func(int) string { return "" }, trees)
	return reads[0], nil
}

// shapeMessageThreads is each of roots with its replies, oldest first, as a message route answers
// a conversation, shaped in one display-tree reader.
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

// messageThreadsOf is each of roots, comments of one issue, with every comment replying to it,
// read for who, as a message route lists them (shapeMessageThreads).
func (s *server) messageThreadsOf(ctx context.Context, who model.Actor, roots []model.Comment, trees bool) ([]messageRead, error) {
	if len(roots) == 0 {
		return []messageRead{}, nil
	}
	ids := make([]string, len(roots))
	for index, root := range roots {
		ids[index] = root.ID
	}
	pool := s.deps.Store.Pool
	rows, err := pool.Query(ctx, `select `+commentColumns+` from comments where reply_to = any($1::uuid[]) order by created_at, id`, ids)
	if err != nil {
		return nil, err
	}
	chained, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Comment, error) { return scanComment(row) })
	if err != nil {
		return nil, err
	}
	every, err := s.hydrateCommentSideTables(ctx, pool, who, append(append([]model.Comment{}, roots...), chained...))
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

// listIssueMessageRootsQuery is every comment of one issue that a message list holds as a thread's
// root, oldest first: a root of the issue's own comments, neither anchored in a document nor in an
// ask's thread. It is named rather than written into its handler so that a test reads the
// statement the route runs, not a copy of it.
const listIssueMessageRootsQuery = `
		select ` + commentColumns + `
		from comments
		where issue_key = $1 and reply_to is null and ask_id is null and anchor is null
		order by created_at, id
	`

// listIssueMessages answers every message thread of one issue, oldest first, each with its
// deliveries and every post replying to it: one row per thread. Without order the list is
// unpaged, as the issue's comment list is. An activity page limits the roots before building their
// threads (readMessageThreadPage). At a cut the list answers no page (refuseThreadPageAtCut), and
// its threads leave out what messagesAtTheCut names.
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

// issueMessageRoots is every root of the issue key's message threads, oldest first
// (listIssueMessageRootsQuery), unhydrated: the rows both versions' lists of an issue's threads
// read.
func (s *server) issueMessageRoots(ctx context.Context, key string) ([]model.Comment, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, listIssueMessageRootsQuery, key)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Comment, error) { return scanComment(row) })
}

// listAgentMessages is GET /api/v1/agents/{session_id}/messages: the session's conversations as
// the person scope reads GET /agents/{session_id}/comments (agentCommentRoots), the one that moved
// last first, in a message's shape. The window is the 50 that moved last, plus every conversation
// holding a reply this viewer has not read, in one activity order. The unread term has no ceiling:
// a reply counted and never shown, and then marked read by a watermark that only moves forward,
// would be lost.
func (s *server) listAgentMessages(w http.ResponseWriter, r *http.Request) {
	r = asMessageRoute(r, true)
	who, args, ok := s.agentMessageRoots(w, r, false)
	if !ok {
		return
	}
	reads, err := s.agentConversations(r.Context(), who, agentCommentRoots+`,
		ranked as (
			select id, unread, last_moved, row_number() over (order by last_moved desc, id desc) as rank from roots
		)
		select `+commentColumns+`, unread
		from comments join ranked using (id)
		where rank <= 50 or unread
		order by last_moved desc, id desc`, args[:6], wantsDisplayTrees(r))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, reads)
}

// agentMessageRoots is who reads the path's session's conversations at an agent message route, the
// person the route's scope holds the caller to, and the arguments of agentCommentRoots for them,
// unread alone where unread holds; ok is false once it has written the refusal.
func (s *server) agentMessageRoots(w http.ResponseWriter, r *http.Request, unread bool) (model.Actor, []any, bool) {
	caller, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return model.Actor{}, nil, false
	}
	who, ok := s.actingPerson(w, r)
	if !ok {
		return model.Actor{}, nil, false
	}
	session := strings.TrimSpace(r.PathValue("session_id"))
	if session == "" {
		writeError(w, r, apicode.MessageInput, "session id is required")
		return model.Actor{}, nil, false
	}
	viewer, err := s.requestViewer(requestWithViewer(r, caller).Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.Actor{}, nil, false
	}
	return who, []any{model.CanonicalLogin(who.ID), who.ID, session, access.VisibilityArgument(viewer), true, "", unread}, true
}

// agentConversations reads the roots query answers, each with its unread verdict, and shapes each
// as an agent message list's row for who (agentCommentRows).
func (s *server) agentConversations(ctx context.Context, who model.Actor, query string, args []any, trees bool) ([]agentConversationRead, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	var roots []model.Comment
	var unread []bool
	for rows.Next() {
		var held bool
		root, err := scanComment(rows, &held)
		if err != nil {
			rows.Close()
			return nil, err
		}
		roots, unread = append(roots, root), append(unread, held)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	listed, err := s.agentCommentRows(ctx, who, roots, unread, trees)
	if err != nil {
		return nil, err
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
	return reads, nil
}

// agentConversationMessageOf is post, an agent list's comment, as an agent message list's message.
func agentConversationMessageOf(post agentComment) agentConversationMessage {
	return agentConversationMessage{shapedMessage: shapedMessageOf(post.shapedComment), SendRequestKey: post.SendRequestKey}
}

// ownsSendRequestKey allows only a person acting as themselves to use their own correlation.
func ownsSendRequestKey(who, author model.Actor) bool {
	return who.Kind == "user" && who.Act == nil && who.SameAs(author)
}
