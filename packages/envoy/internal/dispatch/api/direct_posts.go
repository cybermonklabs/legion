package api

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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
	Urgency       *string `json:"urgency"`
	ConnectedOnly bool    `json:"connected_only"`
}

func (s *server) createDirectPost(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	s.writeDirectPost(w, r, actor, core.V2Body[directPostInput](r))
}

func (s *server) writeDirectPost(w http.ResponseWriter, r *http.Request, actor model.Actor, input directPostInput) {
	session, err := core.RequestSessionID(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := input.urgencyRefusal(); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	direct := &core.DirectPost{
		Actor: actor, Session: session, Urgency: input.Urgency, ConnectedOnly: input.ConnectedOnly,
		LiveView:      core.HasLiveViewMessageSource(r),
		ReturnPending: actor.Act == nil && webcaps.RequestHasCapability(r, contracts.WebCapabilitySendAtCommit),
	}
	if claim, ok := r.Context().Value(core.RequestKeyClaimKey{}).(core.RequestKeyClaim); ok &&
		ownsSendRequestKey(actor, model.Actor{Kind: "user", ID: claim.Login}) {
		direct.SendRequestKey = &claim.Logical
	}
	s.ValidateAndWriteComment(w, r, core.SessionOwner(session), input.comment(), direct)
}

func (input directPostInput) urgencyRefusal() error {
	if input.Urgency == nil || core.ValidMessageUrgency(*input.Urgency) {
		return nil
	}
	return core.Errorf(apicode.InvalidComment, "urgency must be one of low, med, high, blocking")
}

func (input directPostInput) comment() core.CommentInput {
	return core.CommentInput{
		Body: input.Body, ReplyTo: input.ReplyTo, ReplyToBlock: input.ReplyToBlock, Quote: input.Quote, Occurrence: input.Occurrence,
		Mentions: input.Mentions, Delivery: input.Delivery,
	}
}

func (s *server) admitsDirectPostRead(w http.ResponseWriter, r *http.Request) bool {
	_, ok := s.admitsDirectPostReadAs(w, r)
	return ok
}

func (s *server) admitsDirectPostReadAs(w http.ResponseWriter, r *http.Request) (string, bool) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return "", false
	}
	direct, owner, head, _, err := core.DirectPostOwner(r.Context(), s.Database(), r.PathValue("id"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return "", false
	}
	if person, _ := refs.DirectPostReader(caller); person || !direct {
		return "", true
	}
	session, ok := s.directReader(w, r, caller)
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
	in, successor, err := s.InDirectConversation(r, owner, head, session)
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
		accesslog.NoteActingSession(r.Context(), named)
	}
	if successor {
		return owner, true
	}
	return "", true
}

func (s *server) admitsStoredTake(w http.ResponseWriter, r *http.Request, stored []byte) bool {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return false
	}
	var attempt struct {
		SessionID string `json:"session_id"`
	}
	if !core.CredentialProvesSession(caller) || json.Unmarshal(stored, &attempt) == nil && attempt.SessionID == caller.ID {
		return true
	}
	core.WriteError(w, r, apicode.AcceptForbidden, acceptForbiddenSession)
	return false
}

func (s *server) directReader(w http.ResponseWriter, r *http.Request, caller model.Actor) (string, bool) {
	person, proven := refs.DirectPostReader(caller)
	session := core.RequestSession(r)
	if !person && proven != "" && session != "" && session != proven {
		core.WriteError(w, r, apicode.ActorSessionMismatch,
			"this request's credential acts for a session of its own, and its session parameter names another session; GET /api/v1/whoami names the credential's session")
		return "", false
	}
	return cmp.Or(session, proven), true
}

func (s *server) confirmedSuccessorOwner(r *http.Request, caller model.Actor, id string) (string, error) {
	person, session := refs.DirectPostReader(caller)
	if person || session == "" {
		return "", nil
	}
	direct, owner, head, _, err := core.DirectPostOwner(r.Context(), s.Database(), id)
	if err != nil || !direct {
		return "", err
	}
	_, successor, err := s.InDirectConversation(r, owner, head, session)
	if err != nil || !successor {
		return "", err
	}
	return owner, nil
}

func dropDirectRefusal(ctx context.Context, post model.Comment) {
	if post.DirectSessionID != nil {
		core.DropKeyedAnswer(ctx)
	}
}

func answersSideQuestion(route core.ApiRoute) bool {
	return route.Caller.Refusal == apicode.ReplyForbidden
}

func answersDelivery(route core.ApiRoute) bool {
	return answersSideQuestion(route) || route.Caller.Refusal == apicode.AcceptForbidden
}

func answeredBySession(ctx context.Context, q core.Queryer, id string, viewer model.Viewer) (bool, error) {
	direct, _, _, found, err := core.DirectPostOwner(ctx, q, id)
	switch {
	case err != nil:
		return false, err
	case direct:
		return core.SeesDirectPost(ctx, q, id, viewer)
	case found:
		return false, nil
	}
	_, asked, err := sideQuestionWriter(ctx, q, id, viewer)
	return asked, err
}

type deliveryAnswer struct {
	Actor          *model.Actor     `json:"actor"`
	Mentions       json.RawMessage  `json:"mentions"`
	CommandOutcome *json.RawMessage `json:"command_outcome"`
}

const outcomeOfAnotherSession = "command_outcome requires the original session of an accepted direct command Send or Aside"

func readDeliveryAnswer(r *http.Request) (deliveryAnswer, error) {
	var answer deliveryAnswer
	body, err := core.ReadJSONBody(r, &answer, core.MaxJSONRequestBytes, core.ErrJSONTooLarge)
	if err != nil {
		return deliveryAnswer{}, err
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	return answer, nil
}

func (answer deliveryAnswer) namesMentions() bool {
	var mentions []json.RawMessage
	return len(answer.Mentions) > 0 && (json.Unmarshal(answer.Mentions, &mentions) != nil || len(mentions) > 0)
}

func (s *server) gateDeliveryAnswer(route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	answers, outside := answersSideQuestion(route), replyForbiddenSession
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
			if writer, asked, err = sideQuestionWriter(r.Context(), s.Database(), id, viewer); err != nil {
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
		caller, human, ok := s.AdmittedCaller(w, r)
		if !ok {
			return
		}
		actor, _, err := s.ResolveRecordedActor(r, caller, human, answer.Actor)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if asked {
			if actor.ID != writer {
				core.WriteError(w, r, apicode.ReplyForbidden, notTheSideQuestionsWriter)
				return
			}
			next(w, r)
			return
		}
		in, _, err := s.InDirectConversation(r, owner, head, actor.ID)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if !in {
			core.WriteError(w, r, route.Caller.Refusal, outside)
			return
		}
		if err := answer.refusal(route, actor.ID == owner); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		next(w, r)
	}
}

func (answer deliveryAnswer) refusal(route core.ApiRoute, original bool) error {
	if !answersSideQuestion(route) {
		return nil
	}
	if answer.CommandOutcome != nil && !original {
		return core.Errorf(apicode.ReplyForbidden, outcomeOfAnotherSession)
	}
	if !answer.namesMentions() {
		return nil
	}
	refusal := core.Errorf(apicode.MentionInput,
		"an answer to a direct post goes to its conversation alone and takes no mentions: leave mentions out, or post on an issue to reach another party")
	if route.ProjectOf == core.ProjectPathMessageForAPI {
		return core.MessageRouteRefusal(refusal)
	}
	return refusal
}

// judgeDeliveryAnswer judges gateDeliveryAnswer. A session that neither owns the conversation nor
// wrote in it answers there only as the owner's successor, which the listener alone knows.
func (s *server) judgeDeliveryAnswer(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, body []byte) (layerJudgement, error) {
	id := step.Path.PathValue("id")
	direct, owner, head, found, err := core.DirectPostOwner(ctx, q, id)
	if err != nil {
		return layerJudgement{}, err
	}
	var asker string
	var asked bool
	if !found && answersSideQuestion(*step.Route) {
		if asker, asked, err = sideQuestionWriter(ctx, q, id, caller.Viewer); err != nil {
			return layerJudgement{}, err
		}
	}
	if !direct && !asked {
		return layerJudgement{}, nil
	}
	var answer deliveryAnswer
	if err := json.Unmarshal(body, &answer); err != nil {
		return layerJudgement{}, fmt.Errorf("read the answer to a direct post: %w", err)
	}
	writer, err := core.IssueWriterOf(ctx, q, caller, answer.Actor)
	if err != nil {
		return layerJudgement{refusal: err}, nil
	}
	if asked {
		if writer.Actor.ID != asker {
			return layerJudgement{refusal: core.Errorf(apicode.ReplyForbidden, notTheSideQuestionsWriter)}, nil
		}
		return layerJudgement{}, nil
	}
	spoke, err := core.SpokeInDirectConversation(ctx, q, owner, head, writer.Actor.ID)
	if err != nil {
		return layerJudgement{}, err
	}
	if !spoke {
		return layerJudgement{atCall: core.RuleAtCallOf(step.Route.Caller.Refusal,
			"the direct post is of another session's conversation, and only the Envoy listener says whether this session replaced that one")}, nil
	}
	return layerJudgement{refusal: answer.refusal(*step.Route, writer.Actor.ID == owner)}, nil
}

func retriesDelivery(route core.ApiRoute) bool {
	return route.Method == http.MethodPost && strings.HasSuffix(route.Pattern, "/{id}/deliveries")
}

func directRetryRefusal(actor model.Actor, owner string) error {
	if actor.Kind != "session" || actor.ID == owner {
		return nil
	}
	return core.Errorf(apicode.ThreadForbidden, "session %s is not the session of this direct conversation", actor.ID)
}

// gateDeliveryRetry leaves the Retry of a direct post to a person and to the session the post went
// to. It stands outside the request keys, so one session's key neither answers another session nor
// holds that session's refusal for it.
func (s *server) gateDeliveryRetry(_ core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		direct, owner, _, _, err := core.DirectPostOwner(r.Context(), s.Deps.Store.Pool, r.PathValue("id"))
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if !direct {
			next(w, r)
			return
		}
		retry, err := readDeliveryAnswer(r)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		caller, human, ok := s.AdmittedCaller(w, r)
		if !ok {
			return
		}
		actor, _, err := s.ResolveRecordedActor(r, caller, human, retry.Actor)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if err := directRetryRefusal(actor, owner); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		next(w, r)
	}
}

func (s *server) judgeDeliveryRetry(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, body []byte) (layerJudgement, error) {
	direct, owner, _, _, err := core.DirectPostOwner(ctx, q, step.Path.PathValue("id"))
	if err != nil || !direct {
		return layerJudgement{}, err
	}
	var retry deliveryAnswer
	if err := json.Unmarshal(body, &retry); err != nil {
		return layerJudgement{}, fmt.Errorf("read the Retry of a direct post: %w", err)
	}
	writer, err := core.IssueWriterOf(ctx, q, caller, retry.Actor)
	if err != nil {
		return layerJudgement{refusal: err}, nil
	}
	return layerJudgement{refusal: directRetryRefusal(writer.Actor, owner)}, nil
}

func (s *server) refusedDirectPostWrite(w http.ResponseWriter, r *http.Request) bool {
	err := directPostWriteRefusal(r.Context(), s.Database(), r.PathValue("id"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
	}
	return err != nil
}

func directPostWriteRefusal(ctx context.Context, q core.Queryer, id string) error {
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

type directReplyInput struct {
	Actor          *model.Actor                       `json:"actor"`
	Attempt        int                                `json:"attempt" required:"true"`
	Body           *string                            `json:"body"`
	Error          *string                            `json:"error"`
	Target         *string                            `json:"target"`
	CommandOutcome *model.SessionAnswerCommandOutcome `json:"command_outcome,omitempty" enum:"ran,refused,not_sent" description:"Terminal outcome reported by the original session of an accepted direct command Send or Aside. Omit while the command is still running."`
	ReplyToBlock   *string                            `json:"reply_to_block"`
	Quote          *string                            `json:"quote"`
	Occurrence     *int                               `json:"occurrence"`
}

func (s *server) answerDirectReply(w http.ResponseWriter, r *http.Request) {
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
	input := core.V2Body[directReplyInput](r)
	reply := commentReplyInput{
		Actor: input.Actor, Target: input.Target, Attempt: input.Attempt, Body: input.Body, Error: input.Error,
		CommandOutcome: input.CommandOutcome, ReplyToBlock: input.ReplyToBlock, Quote: input.Quote, Occurrence: input.Occurrence,
	}
	s.answerCommentDelivery(w, r, reply, core.V2Query[commentRepliesV2Query](r).FollowUp, nil)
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

const agentCommentRootsCTE = `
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
		  )
	),
	candidates as (
		select c.id from comments c where c.reply_to is null and c.direct_session_id = $3::text
		union
		select m.comment_id from comment_mentions m join comments c on c.id = m.comment_id
		where c.reply_to is null and m.target = 'session:' || $3::text
		union
		select d.comment_id from comment_deliveries d join comments c on c.id = d.comment_id
		where c.reply_to is null and d.session_id = $3::text
	),
	roots as (
		select c.id,
		       greatest(c.created_at, (select max(reply.created_at) from comments reply where reply.reply_to = c.id)) as last_moved,
		       c.id in (select root_id from unread_roots) as unread
		from candidates
		join comments c on c.id = candidates.id
		where (c.issue_key is null and c.artifact_id is null) or ` + "`ITEM_OWNER`" + `
	)`

var agentCommentRoots = strings.Replace(agentCommentRootsCTE, "`ITEM_OWNER`", access.ItemOwnerClause("c.issue_key", "c.artifact_id", "$4"), 1)

func (s *server) listAgentComments(w http.ResponseWriter, r *http.Request) {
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

func (s *server) agentCommentReads(
	ctx context.Context, who, caller model.Actor, args []any, count, roots string, more []any, trees bool,
) ([]agentCommentRow, int, error) {
	tx, err := s.Deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	viewer, err := access.Resolve(ctx, tx, caller)
	if err != nil {
		return nil, 0, err
	}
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
		root, err := core.ScanComment(rows, &held)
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

func (s *server) agentCommentRows(ctx context.Context, q core.Queryer, who model.Actor, roots []model.Comment, unread []bool, reader *texttrees.Reader) ([]agentCommentRow, error) {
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
	replies, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Comment, error) { return core.ScanComment(row) })
	if err != nil {
		return nil, err
	}
	every, err := s.HydrateCommentReads(ctx, q, who, who, append(append([]model.Comment{}, roots...), replies...))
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
