package conversations

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/posts"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/webcaps"
)

type directPostInput struct {
	Body         string  `json:"body" required:"true"`
	Delivery     *string `json:"delivery"`
	ReplyTo      *string `json:"reply_to"`
	ReplyToBlock *string `json:"reply_to_block"`
	Quote        *string `json:"quote"`
	Occurrence   *int    `json:"occurrence"`
	Mentions     []struct {
		Target string `json:"target" required:"true"`
	} `json:"mentions"`
	Urgency       *string `json:"urgency" closedset:"urgency"`
	ConnectedOnly bool    `json:"connected_only"`
}

func (s *Server) createDirectPost(w http.ResponseWriter, r *http.Request, recovery core.RecoveryHandle[core.CommentRecovery]) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	s.writeDirectPost(w, r, actor, core.V2Body[directPostInput](r), recovery)
}

func (s *Server) writeDirectPost(w http.ResponseWriter, r *http.Request, actor model.Actor, input directPostInput, recovery core.RecoveryHandle[core.CommentRecovery]) {
	session, err := core.RequestSessionID(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	ctx, direct, err := s.directPostOf(r.Context(), CommentReader{Headers: r.Header, Writer: w}, actor, session, input.Urgency, input.ConnectedOnly)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	conversationkit.Of(s.Server).ValidateAndWriteComment(w, r.WithContext(ctx), core.SessionOwner(session), input.Comment(), direct, recovery)
}

// CommentReader is the request that an answer goes to: its headers, and the writer of its answer.
type CommentReader struct {
	Headers http.Header
	Writer  http.ResponseWriter
}

func (s *Server) directPostOf(
	ctx context.Context, reader CommentReader, actor model.Actor, session string, urgency *string, connectedOnly bool,
) (context.Context, *conversationkit.DirectPost, error) {
	if urgency != nil && !conversationkit.ValidMessageUrgency(*urgency) {
		return ctx, nil, core.Errorf(apicode.InvalidComment, "urgency must be one of low, med, high, blocking")
	}
	ctx, known, err := s.MayWriteToAgent(ctx, reader.Writer, session)
	if err != nil {
		return ctx, nil, err
	}
	if !known {
		core.WithholdWriteRecipients(ctx)
	}
	direct := &conversationkit.DirectPost{
		Actor: actor, Session: session, Urgency: urgency, ConnectedOnly: connectedOnly,
		LiveView:      core.HasLiveViewMessageSource(reader.Headers),
		ReturnPending: !known || actor.Act == nil && webcaps.HeaderHasCapability(reader.Headers, contracts.WebCapabilitySendAtCommit),
	}
	if claim, ok := ctx.Value(core.RequestKeyClaimKey{}).(core.RequestKeyClaim); ok &&
		ownsSendRequestKey(actor, model.Actor{Kind: "user", ID: claim.Login}) {
		direct.SendRequestKey = &claim.Logical
	}
	return ctx, direct, nil
}

func (s *Server) replayDirectPost(w http.ResponseWriter, r *http.Request, point core.CommentRecovery, stored []byte) {
	comment, unseen, ok := s.repeatedDirectPost(w, r, core.MessageRecovery{CommentID: point.CommentID, LiveView: point.LiveView})
	if !ok {
		return
	}
	shaped := texttrees.NewShapedComment(comment, texttrees.Wanted(r))
	if unseen {
		core.WriteJSON(w, http.StatusCreated, shaped)
		return
	}
	s.WriteRefreshed(w, r, http.StatusCreated, stored, shaped)
}

func (s *Server) repeatedDirectPost(w http.ResponseWriter, r *http.Request, point core.MessageRecovery) (comment model.Comment, unseen, ok bool) {
	who, ok := s.ActingReader(w, r)
	if !ok {
		return model.Comment{}, false, false
	}
	comment, err := conversationkit.Of(s.Server).FreshComment(r.Context(), s.Deps.Store.Pool, who, point.Post())
	if err == nil {
		comment, unseen, err = s.directPostAsItsWriterSees(r.Context(), w, comment, r.PathValue("session_id"))
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Comment{}, false, false
	}
	if unseen {
		core.WithholdWriteRecipients(r.Context())
	}
	accesslog.NoteDirectMessage(r.Context(), comment.ID, point.LiveView && core.HasLiveViewMessageSource(r.Header))
	return comment, unseen, true
}

func (s *Server) directPostAsItsWriterSees(ctx context.Context, w http.ResponseWriter, comment model.Comment, session string) (shown model.Comment, unseen bool, err error) {
	ctx, known, err := s.MayWriteToAgent(ctx, w, session)
	if err != nil {
		return model.Comment{}, false, err
	}
	if comment.ReplyBlock != nil {
		viewer, err := s.RequestViewer(ctx)
		if err != nil {
			return model.Comment{}, false, err
		}
		reads, err := core.SeesDirectPost(ctx, s.Database(), comment.ID, viewer)
		if err != nil {
			return model.Comment{}, false, err
		}
		if !reads {
			comment.ReplyBlock = nil
		}
	}
	unseen = !known
	if known {
		if unseen, err = core.AttemptsWithheld(ctx, s.Database(), comment.ID); err != nil {
			return model.Comment{}, false, err
		}
	}
	if unseen {
		comment.Deliveries = core.AttemptsAsCommitted(comment.Deliveries)
	}
	return comment, unseen, nil
}

func (input directPostInput) Comment() core.CommentInput {
	return core.CommentInput{CommentCreate: posts.CommentCreate{
		Body: input.Body, ReplyTo: input.ReplyTo, ReplyToBlock: input.ReplyToBlock, Quote: input.Quote, Occurrence: input.Occurrence,
		Mentions: input.Mentions, Delivery: input.Delivery,
	}}
}

func (s *Server) AdmitsDirectPostRead(w http.ResponseWriter, r *http.Request) bool {
	_, ok := s.admitsDirectPostReadAs(w, r)
	return ok
}

func (s *Server) admitsDirectPostReadAs(w http.ResponseWriter, r *http.Request) (string, bool) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return "", false
	}
	id := r.PathValue("id")
	direct, owner, head, _, err := core.DirectPostOwner(r.Context(), s.Database(), id)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return "", false
	}
	if person, _ := refs.DirectPostReader(caller); person || !direct {
		if session := core.RequestSession(r); session != "" {
			if err := s.ReadThroughSession(r, session, nil); err != nil {
				s.WriteHandlerError(w, r, err)
				return "", false
			}
		}
		return "", true
	}
	session, ok := s.DirectReader(w, r, caller)
	if !ok {
		return "", false
	}
	if session == "" {
		core.WriteError(w, r, apicode.SessionRequired, "a direct conversation is read as a session in it: name yours in ?session=")
		return "", false
	}
	if err := s.RefuseNamedConversationSession(r.Context(), s.Database(), caller, session); err != nil {
		s.WriteHandlerError(w, r, err)
		return "", false
	}
	in, successor, err := s.SeenInDirectConversation(r, owner, head, session, id, 0)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return "", false
	}
	if !in {
		core.WriteError(w, r, apicode.ThreadForbidden,
			"session "+session+" is not in this direct conversation and did not replace its session")
		return "", false
	}
	if named := core.RequestSession(r); named != "" {
		if err := s.ActThroughSession(r, named); err != nil {
			s.WriteHandlerError(w, r, err)
			return "", false
		}
	}
	if successor {
		return owner, true
	}
	return "", true
}

func (s *Server) admitsStoredTake(w http.ResponseWriter, r *http.Request, stored []byte) ([]byte, bool) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return nil, false
	}
	var attempt struct {
		SessionID string `json:"session_id"`
	}
	if !core.CredentialProvesSession(caller) || json.Unmarshal(stored, &attempt) == nil && attempt.SessionID == caller.ID {
		return stored, true
	}
	core.WriteError(w, r, apicode.AcceptForbidden, acceptForbiddenSession)
	return nil, false
}

func (s *Server) DirectReader(w http.ResponseWriter, r *http.Request, caller model.Actor) (string, bool) {
	person, proven := refs.DirectPostReader(caller)
	session := core.RequestSession(r)
	if !person && proven != "" && session != "" && session != proven {
		core.WriteError(w, r, apicode.ActorSessionMismatch,
			"this request's credential acts for a session of its own, and its session parameter names another session; GET /api/v1/whoami names the credential's session")
		return "", false
	}
	return cmp.Or(session, proven), true
}

func dropDirectRefusal(ctx context.Context, post model.Comment) {
	if post.DirectSessionID != nil {
		core.DropKeyedAnswer(ctx)
	}
}

func AnswersDelivery(route core.ApiRoute) bool {
	return core.AnswersSideQuestion(route) || route.Caller.Refusal == apicode.AcceptForbidden
}

func AnsweredBySession(ctx context.Context, q core.Queryer, id string, viewer model.Viewer) (bool, error) {
	direct, _, _, found, err := core.DirectPostOwner(ctx, q, id)
	switch {
	case err != nil:
		return false, err
	case direct:
		return core.SeesDirectPost(ctx, q, id, viewer)
	case found:
		return false, nil
	}
	_, asked, err := core.SideQuestionWriter(ctx, q, id, viewer)
	return asked, err
}

type deliveryAnswer struct {
	Actor    *model.Actor    `json:"actor"`
	Attempt  json.RawMessage `json:"attempt"`
	Mentions json.RawMessage `json:"mentions"`
}

func readDeliveryAnswer(r *http.Request) (deliveryAnswer, error) {
	var answer deliveryAnswer
	body, err := core.ReadJSONBody(r, &answer, core.MaxJSONRequestBytes, core.ErrJSONTooLarge)
	if err != nil {
		return deliveryAnswer{}, err
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	return answer, nil
}

func (answer deliveryAnswer) namedAttempt(route core.ApiRoute, inPath string) int {
	named := inPath
	if core.AnswersSideQuestion(route) {
		named = string(answer.Attempt)
	}
	number, err := strconv.Atoi(named)
	if err != nil || number < 1 || !core.FitsIntegerColumn(number) {
		return 0
	}
	return number
}

func (answer deliveryAnswer) namesMentions() bool {
	var mentions []json.RawMessage
	return len(answer.Mentions) > 0 && (json.Unmarshal(answer.Mentions, &mentions) != nil || len(mentions) > 0)
}

func (s *Server) GateDeliveryAnswer(route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	answers, outside := core.AnswersSideQuestion(route), replyForbiddenSession
	if !answers {
		outside = acceptForbiddenSession
	}
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		direct, owner, head, found, err := core.DirectPostOwner(r.Context(), s.Database(), id)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		var writer string
		var asked bool
		if !found && answers {
			carried, viewer, _, err := s.RequestViewerOf(r)
			if err != nil {
				s.WriteAuthenticationError(w, r, err)
				return
			}
			r = carried
			if writer, asked, err = core.SideQuestionWriter(r.Context(), s.Database(), id, viewer); err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
		}
		if !direct && !asked {
			next(w, r)
			return
		}
		answer, err := readDeliveryAnswer(r)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if asked {
			if s.requireAskedSession(w, r, route, writer, answer.Actor) {
				next(w, r)
			}
			return
		}
		actor, ok := s.RequireActor(w, r, answer.Actor)
		if !ok {
			return
		}
		in, _, err := s.SeenInDirectConversation(r, owner, head, actor.ID, id, answer.namedAttempt(route, r.PathValue("attempt")))
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if !in {
			core.WriteError(w, r, route.Caller.Refusal, outside)
			return
		}
		if err := answer.mentionsRefusal(route); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		next(w, r)
	}
}

func (answer deliveryAnswer) mentionsRefusal(route core.ApiRoute) error {
	if !core.AnswersSideQuestion(route) || !answer.namesMentions() {
		return nil
	}
	refusal := core.Errorf(apicode.MentionInput,
		"an answer to a direct post goes to its conversation alone and takes no mentions: leave mentions out, or post on an issue to reach another party")
	if route.ProjectOf == core.ProjectPathMessageForAPI {
		return core.MessageRouteRefusal(refusal)
	}
	return refusal
}

// JudgeDeliveryAnswer judges GateDeliveryAnswer. A session that does not own the conversation, and that
// SeenToSpeakInDirectConversation does not pass, answers there only as the owner's successor, which the
// listener alone knows.
func (s *Server) JudgeDeliveryAnswer(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, body []byte) (requestkit.LayerJudgement, error) {
	id := step.Path.PathValue("id")
	direct, owner, head, _, err := core.DirectPostOwner(ctx, q, id)
	if err != nil || !direct {
		return requestkit.LayerJudgement{}, err
	}
	var answer deliveryAnswer
	if err := json.Unmarshal(body, &answer); err != nil {
		return requestkit.LayerJudgement{}, fmt.Errorf("read the answer to a direct post: %w", err)
	}
	writer := caller.Actor
	if !caller.Human {
		if writer, err = core.SessionActorOf(ctx, q, caller.Actor, answer.Actor); err != nil {
			return requestkit.LayerJudgement{Refusal: err}, nil
		}
	}
	spoke, err := core.SeenToSpeakInDirectConversation(ctx, q, owner, head, writer.ID,
		id, answer.namedAttempt(*step.Route, step.Path.PathValue("attempt")), caller.Viewer)
	if err != nil {
		return requestkit.LayerJudgement{}, err
	}
	if !spoke {
		return requestkit.LayerJudgement{Undecided: true}, nil
	}
	return requestkit.LayerJudgement{Refusal: answer.mentionsRefusal(*step.Route)}, nil
}

func (s *Server) RefusedDirectPostWrite(w http.ResponseWriter, r *http.Request) bool {
	err := DirectPostWriteRefusal(r.Context(), s.Database(), r.PathValue("id"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
	}
	return err != nil
}

func DirectPostWriteRefusal(ctx context.Context, q core.Queryer, id string) error {
	direct, _, _, _, err := core.DirectPostOwner(ctx, q, id)
	if err != nil {
		return err
	}
	if direct {
		return core.Errorf(apicode.NotAnIssueMessage,
			"a post of a direct conversation is answered, retried or taken, and nothing else changes it through a comment route")
	}
	return nil
}

type DirectReplyInput CommentReplyInput

func (s *Server) answerDirectReply(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	direct, _, _, found, err := core.DirectPostOwner(r.Context(), s.Database(), id)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if found && !direct {
		route := "POST /api/v2/comments/{id}/replies"
		if strings.HasPrefix(r.URL.Path, "/api/v1/") {
			route = "POST /api/v1/comments/{id}/reply"
		}
		core.WriteError(w, r, apicode.CommentNotDirect, "comment "+id+" belongs to an issue or a document: answer it at "+route)
		return
	}
	s.answerCommentDelivery(w, r, CommentReplyInput(core.V2Body[DirectReplyInput](r)), core.V2Query[commentRepliesV2Query](r).FollowUp, nil)
}

type agentCommentsQuery struct {
	core.PageQuery `dispatch:"private"`
	Unread         bool `query:"unread"`
}

type agentComment struct {
	displaymodel.ShapedComment `dispatch:"private"`
	SendRequestKey             *string `json:"send_request_key,omitempty" description:"The request key of a direct Send, returned only to its author acting as themselves."`
}

type agentCommentRow struct {
	agentComment
	Replies []agentComment `json:"replies"`
	Unread  bool           `json:"unread"`
}

var agentCommentRootsCTE = `
	with direct_roots as (
		select c.id as root_id, c.direct_session_id as session_id
		from comments c
		where c.reply_to is null and c.direct_session_id = $3::text
		  and c.issue_key is null and c.artifact_id is null
		  and c.author->>'kind' = 'user' and lower(c.author->>'id') = $1
	),
	direct_marks as (
		select coalesce(marked.session_id, cleared.session_id) as session_id,
		       greatest(marked.read_through, cleared.cleared_before) as at
		from (select session_id, read_through from user_agent_read where login = $1 and session_id = $3::text) marked
		full join (select session_id, cleared_before from user_agent_state where login = $2 and session_id = $3::text) cleared
		  on cleared.session_id = marked.session_id
	),
	unread_roots as (
		select distinct direct_roots.root_id
		from direct_roots
		join comments reply on reply.reply_to = direct_roots.root_id
		left join direct_marks on direct_marks.session_id = direct_roots.session_id
		where reply.author->>'kind' = 'session'
		  and reply.created_at > coalesce(direct_marks.at, '-infinity'::timestamptz)
		  and not exists (
			select 1 from user_agent_reply_read read
			where read.login = $1 and read.reply_id = reply.id
		  )` + inboxsql.AndReplyRead("reply", "direct_roots.session_id", "$4") + `
	),
	candidates as (
		select c.id from comments c where c.reply_to is null and c.direct_session_id = $3::text
		union
		select m.comment_id from comment_mentions m join comments c on c.id = m.comment_id
		where c.reply_to is null and m.target = 'session:' || $3::text
		union
		select d.comment_id from comment_deliveries d join comments c on c.id = d.comment_id
		where c.reply_to is null and d.session_id = $3::text
		  and ` + access.DeliveryClause("d.target", "d.session_id", "$4") + `
	),
	roots as (
		select c.id,
		       greatest(c.created_at, (
			select max(reply.created_at) from comments reply
			where reply.reply_to = c.id
			  and (reply.direct_session_id is null or ` + inboxsql.ReplyRead("reply", "$3::text", "$4") + `)
		       )) as last_moved,
		       c.id in (select root_id from unread_roots) as unread
		from candidates
		join comments c on c.id = candidates.id
		where ` + "`READABLE`" + `
	)`

var agentCommentRoots = strings.Replace(agentCommentRootsCTE, "`READABLE`", core.AgentConversationRootClause("c", "$3::text", "$4"), 1)

func (s *Server) ListAgentComments(w http.ResponseWriter, r *http.Request) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	session, err := core.RequestSessionID(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	who, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	query := core.V2Query[agentCommentsQuery](r)
	args := []any{model.CanonicalLogin(who.ID), who.ID, session, nil, query.Unread}
	items, total, err := s.agentCommentReads(r.Context(), who, caller, args, agentCommentRoots+`
		select count(*) from roots where not $5::boolean or unread`, agentCommentRoots+`
		select `+inboxsql.CommentColumns+`, unread
		from comments join roots using (id)
		where not $5::boolean or unread
		order by last_moved desc, id desc
		limit $6 offset $7`, []any{query.Limit, query.Offset}, texttrees.Wanted(r))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, core.NewPage(items, total, query.PageQuery))
}

func (s *Server) agentCommentReads(
	ctx context.Context, who, caller model.Actor, args []any, count, roots string, more []any, trees bool,
) ([]agentCommentRow, int, error) {
	tx, err := s.Deps.Store.Pool.Snapshot(ctx)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	viewer, err := access.Resolve(ctx, tx, caller)
	if err != nil {
		return nil, 0, err
	}
	access.KeepReader(ctx, viewer)
	args[3] = access.VisibilityArgument(viewer)
	var total int
	if count != "" {
		if err := tx.QueryRow(ctx, count, args...).Scan(&total); err != nil {
			return nil, 0, fmt.Errorf("count the session's conversations: %w", err)
		}
	}
	rows, err := tx.Query(ctx, roots, append(args, more...)...)
	if err != nil {
		return nil, 0, err
	}
	var read []model.Comment
	var unread []bool
	for rows.Next() {
		var held bool
		root, err := conversationkit.ScanComment(rows, &held)
		if err != nil {
			rows.Close()
			return nil, 0, err
		}
		read, unread = append(read, root), append(unread, held)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	reader := s.ReadDisplayTrees(ctx, trees)
	items, err := s.agentCommentRows(ctx, tx, who, read, unread, reader)
	if err != nil {
		return nil, 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, 0, err
	}
	reader.Resolve()
	return items, total, nil
}

func (s *Server) agentCommentRows(ctx context.Context, q core.Queryer, who model.Actor, roots []model.Comment, unread []bool, reader *texttrees.Reader) ([]agentCommentRow, error) {
	if len(roots) == 0 {
		return []agentCommentRow{}, nil
	}
	ids := make([]string, len(roots))
	for index, root := range roots {
		ids[index] = root.ID
	}
	rows, err := q.Query(ctx, `select `+inboxsql.CommentColumns+` from comments where reply_to = any($1::uuid[]) order by created_at, id`, ids)
	if err != nil {
		return nil, err
	}
	replies, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Comment, error) { return conversationkit.ScanComment(row) })
	if err != nil {
		return nil, err
	}
	if replies, err = core.ReadableReplies(ctx, q, replies); err != nil {
		return nil, err
	}
	every, err := conversationkit.Of(s.Server).HydrateCommentReads(ctx, q, who, who, append(append([]model.Comment{}, roots...), replies...))
	if err != nil {
		return nil, err
	}
	roots, replies = every[:len(roots)], every[len(roots):]
	var owned []string
	for _, post := range every {
		if ownsSendRequestKey(who, post.Author) {
			owned = append(owned, post.ID)
		}
	}
	keys, err := commentSendRequestKeys(ctx, q, owned)
	if err != nil {
		return nil, err
	}
	keyed := func(post model.Comment) agentComment {
		shaped := agentComment{ShapedComment: displaymodel.ShapedComment{Comment: post}}
		if key := keys[post.ID]; key != nil && ownsSendRequestKey(who, post.Author) {
			shaped.SendRequestKey = key
		}
		return shaped
	}
	byRoot := make(map[string][]agentComment, len(roots))
	for _, reply := range replies {
		byRoot[*reply.ReplyTo] = append(byRoot[*reply.ReplyTo], keyed(reply))
	}
	items := make([]agentCommentRow, len(roots))
	for index, root := range roots {
		item := &items[index]
		item.agentComment, item.Unread = keyed(root), unread[index]
		item.Replies = byRoot[root.ID]
		if item.Replies == nil {
			item.Replies = []agentComment{}
		}
		texttrees.ShapeComment(&item.ShapedComment, reader)
		for reply := range item.Replies {
			texttrees.ShapeComment(&item.Replies[reply].ShapedComment, reader)
		}
	}
	return items, nil
}

func commentSendRequestKeys(ctx context.Context, q core.Queryer, ids []string) (map[string]*string, error) {
	keys := map[string]*string{}
	if len(ids) == 0 {
		return keys, nil
	}
	rows, err := q.Query(ctx, `
		select comment_id::text, send_request_key from comment_send_request_keys where comment_id = any($1::uuid[])`, ids)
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
