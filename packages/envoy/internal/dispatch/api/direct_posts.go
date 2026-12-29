package api

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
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

type directPost struct {
	actor          model.Actor
	session        string
	sendRequestKey *string
	urgency        *string
	connectedOnly  bool
	liveView       bool
	returnPending  bool
}

func (direct *directPost) mentions(input commentInput) (string, commentParties, error) {
	target := "session:" + direct.session
	if len(input.Mentions) > 0 {
		return "", commentParties{}, errorf(apicode.MentionInput,
			"a direct post goes to its session alone (%s) and takes no mentions, and this one names %s: leave mentions out, or post on an issue to reach another party",
			target, input.Mentions[0].Target)
	}
	delivery := "steer"
	if input.Delivery != nil {
		delivery = *input.Delivery
		if !validDelivery(delivery) {
			return "", commentParties{}, errorf(apicode.MentionInput, "delivery must be one of btw, aside, steer")
		}
	}
	return delivery, commentParties{targets: []string{target}, named: true}, nil
}

func (direct *directPost) author() model.Actor {
	if direct == nil {
		return model.Actor{}
	}
	return direct.actor
}

func (direct *directPost) attempt() attemptDelivery {
	if direct == nil {
		return attemptDelivery{}
	}
	return attemptDelivery{urgency: direct.urgency, connectedOnly: direct.connectedOnly, requestedBy: &direct.actor}
}

func (direct *directPost) noted(ctx context.Context, comment model.Comment) {
	accesslog.NoteDirectMessage(ctx, comment.ID, direct.liveView)
	for _, attempt := range comment.Deliveries {
		if attempt.Attempt == 1 && model.DeliveryTaken(attempt.State) && attempt.EnvelopeID != nil {
			accesslog.NoteDirectSend(ctx, comment.ID, *attempt.EnvelopeID)
			return
		}
	}
	accesslog.NoteDirectSend(ctx, comment.ID, "")
}

func (s *server) createDirectPost(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	s.writeDirectPost(w, r, actor, v2Body[directPostInput](r))
}

func (s *server) writeDirectPost(w http.ResponseWriter, r *http.Request, actor model.Actor, input directPostInput) {
	session, err := requestSessionID(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if input.Urgency != nil && !validMessageUrgency(*input.Urgency) {
		writeError(w, r, apicode.InvalidComment, "urgency must be one of low, med, high, blocking")
		return
	}
	direct := &directPost{
		actor: actor, session: session, urgency: input.Urgency, connectedOnly: input.ConnectedOnly,
		liveView:      hasLiveViewMessageSource(r),
		returnPending: actor.Act == nil && webcaps.RequestHasCapability(r, contracts.WebCapabilitySendAtCommit),
	}
	if claim, ok := r.Context().Value(requestKeyClaimKey{}).(requestKeyClaim); ok &&
		ownsSendRequestKey(actor, model.Actor{Kind: "user", ID: claim.login}) {
		direct.sendRequestKey = &claim.key
	}
	comment := commentInput{
		Body: input.Body, ReplyTo: input.ReplyTo, ReplyToBlock: input.ReplyToBlock, Quote: input.Quote, Occurrence: input.Occurrence,
		Mentions: input.Mentions, Delivery: input.Delivery,
	}
	s.validateAndWriteComment(w, r, sessionOwner(session), comment, direct)
}

func (s *server) awaitOneAttemptSettled(ctx context.Context, comment *model.Comment, intents []string) {
	if len(comment.Deliveries) != 1 {
		return
	}
	opened := comment.Deliveries[0]
	s.awaitRelayOutcome(ctx, deliveryWrite{PostKind: model.IntentPostComment, PostID: comment.ID, IntentIDs: intents}, intents,
		func(ctx context.Context) (bool, error) {
			settled, err := loadCommentDelivery(ctx, s.deps.Store.Pool, comment.ID, opened.Target, opened.Attempt)
			if err != nil {
				return false, err
			}
			comment.Deliveries = []model.CommentDelivery{settled}
			return settled.State != model.DeliveryStatePending, nil
		})
}

type ownDirectPost struct {
	session, body, delivery string
	author                  model.Actor
	broadcastID             *string
	broadcastPosition       *int
	createdAt               time.Time
	attempt                 attemptDelivery
}

func (s *server) queueDirectPost(
	ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, post ownDirectPost, attempt *model.CommentDelivery, intents *[]string,
) (model.Comment, *model.Event, error) {
	mentions := []model.Mention{mentionForTarget("session:"+post.session, post.delivery)}
	comment := model.Comment{
		ID: commentRowID(), DirectSessionID: &post.session, BroadcastID: post.broadcastID, BroadcastPosition: post.broadcastPosition,
		Author: post.author, Body: post.body, Mentions: mentions, Deliveries: []model.CommentDelivery{},
	}
	reads, err := readNewComment(ctx, tx, comment)
	if err != nil {
		return model.Comment{}, nil, err
	}
	if !post.createdAt.IsZero() {
		reads.createdAt = post.createdAt
	}
	reads.project, reads.parties = graphstore.CommentScope("", "", post.session, post.author)
	stored, err := queueCommentRow(ctx, tx, ledger, &comment, graphstore.VisibilityProject, "", reads)
	if err != nil {
		return model.Comment{}, nil, err
	}
	if err := queueExec(ledger, `
		insert into comment_mentions (comment_id, target, delivery, resolved_session_id)
		values ($1, $2, $3, $4)
	`, comment.ID, mentions[0].Target, mentions[0].Delivery, mentions[0].SessionID); err != nil {
		return model.Comment{}, nil, err
	}
	if err := queueMentionAttempt(ledger, comment.ID, mentions[0], post.attempt, attempt); err != nil {
		return model.Comment{}, nil, err
	}
	references, err := s.queueCommentReferences(ctx, tx, ledger, comment, reads)
	if err != nil {
		return model.Comment{}, nil, err
	}
	event, err := s.queueCommentCreated(ctx, tx, ledger, sessionOwner(post.session), &comment, "", commentThreadTarget{}, "",
		references, commentResolution{mentions: mentions}, stored, reads)
	if err != nil {
		return model.Comment{}, nil, err
	}
	if err := queueMentionIntents(ledger, comment, mentions, post.attempt, intents); err != nil {
		return model.Comment{}, nil, err
	}
	return comment, event, nil
}

func (s *server) directPostOwner(ctx context.Context, id string) (direct bool, session, head string, found bool, err error) {
	whole, ok := postgresUUID(id)
	if !ok {
		return false, "", "", false, nil
	}
	err = s.deps.Store.Pool.QueryRow(ctx, `
		select issue_key is null and artifact_id is null, coalesce(direct_session_id, ''), coalesce(reply_to, id)::text
		from comments where id = $1`, whole).Scan(&direct, &session, &head)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, "", "", false, nil
	}
	return direct, session, head, err == nil, err
}

func (s *server) admitsDirectPostRead(w http.ResponseWriter, r *http.Request) bool {
	_, ok := s.admitsDirectPostReadAs(w, r)
	return ok
}

func (s *server) admitsDirectPostReadAs(w http.ResponseWriter, r *http.Request) (string, bool) {
	caller, _, ok := s.admittedCaller(w, r)
	if !ok {
		return "", false
	}
	direct, owner, head, _, err := s.directPostOwner(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeHandlerError(w, r, err)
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
		writeError(w, r, apicode.SessionRequired, "a direct conversation is read as a session in it: name yours in ?session=")
		return "", false
	}
	if err := s.refuseNamedConversationSession(r.Context(), caller, session); err != nil {
		s.writeHandlerError(w, r, err)
		return "", false
	}
	in, successor, err := s.inDirectConversation(r, owner, head, session)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return "", false
	}
	if !in {
		writeError(w, r, apicode.ThreadForbidden,
			"session "+session+" is not in this direct conversation and did not replace its session")
		return "", false
	}
	if successor {
		return owner, true
	}
	return "", true
}

func (s *server) admitsStoredTake(w http.ResponseWriter, r *http.Request, stored []byte) bool {
	caller, _, ok := s.admittedCaller(w, r)
	if !ok {
		return false
	}
	var attempt struct {
		SessionID string `json:"session_id"`
	}
	if !credentialProvesSession(caller) || json.Unmarshal(stored, &attempt) == nil && attempt.SessionID == caller.ID {
		return true
	}
	writeError(w, r, apicode.AcceptForbidden, acceptForbiddenSession)
	return false
}

func (s *server) refuseNamedConversationSession(ctx context.Context, caller model.Actor, session string) error {
	if credentialProvesSession(caller) && caller.ID == session {
		return nil
	}
	return s.refuseSessionOfAnotherPerson(ctx, caller.Owner, session)
}

func (s *server) directReader(w http.ResponseWriter, r *http.Request, caller model.Actor) (string, bool) {
	person, proven := refs.DirectPostReader(caller)
	session := requestSession(r)
	if !person && proven != "" && session != "" && session != proven {
		writeError(w, r, apicode.ActorSessionMismatch,
			"this request's credential acts for a session of its own, and its session parameter names another session; GET /api/v1/whoami names the credential's session")
		return "", false
	}
	return cmp.Or(session, proven), true
}

func (s *server) inDirectConversation(r *http.Request, owner, head, session string) (in, successor bool, err error) {
	if owner == session {
		return true, false, nil
	}
	var wrote bool
	if err := s.deps.Store.Pool.QueryRow(r.Context(), `
		select exists (
			select 1 from comments
			where (id = $1 or reply_to = $1) and author->>'kind' = 'session' and author->>'id' = $2
		)`, head, session).Scan(&wrote); err != nil {
		return false, false, err
	}
	if wrote {
		return true, false, nil
	}
	actor, _, ok := admittedCallerOf(r)
	if !ok {
		return false, false, errNoAdmittedCaller
	}
	if actor.Proven && (actor.Kind != "session" || actor.ID != session) {
		return false, false, nil
	}
	actor.Kind, actor.ID = "session", session
	principal, err := s.callerPrincipal(r)
	if err != nil {
		return false, false, err
	}
	route := "session:" + owner
	resolution, err := s.lookUpRoleHolderReply(r.Context(), route, &owner, actor, principal)
	if err != nil {
		return false, false, err
	}
	allowed := resolution.allows(route)
	return allowed, allowed, nil
}

func (s *server) confirmedSuccessorOwner(r *http.Request, caller model.Actor, id string) (string, error) {
	person, session := refs.DirectPostReader(caller)
	if person || session == "" {
		return "", nil
	}
	direct, owner, head, _, err := s.directPostOwner(r.Context(), id)
	if err != nil || !direct {
		return "", err
	}
	_, successor, err := s.inDirectConversation(r, owner, head, session)
	if err != nil || !successor {
		return "", err
	}
	return owner, nil
}

func (s *server) replyOutsideOwner(r *http.Request, owner owner, actor model.Actor, id string) error {
	if owner.SessionID != nil {
		return errReplyOutsideOwner
	}
	dropKeyedAnswer(r.Context())
	if actor.Kind != "session" {
		return errReplyOutsideOwner
	}
	reads, err := s.sessionReadsDirectPost(r, id, actor.ID)
	if err != nil {
		slog.Warn("dispatch: read whether a comment's reply_to names a direct post of its session; the refusal leaves out how to answer one",
			"post", id, "error", err)
	}
	if !reads {
		return errReplyOutsideOwner
	}
	place := "issue"
	if owner.ArtifactID != nil {
		place = "document"
	}
	return errorf(apicode.InvalidComment,
		"%[1]s is a direct post to your session, not a comment on this %[2]s: answer it with dispatch message --in-reply-to %[1]s --body ...", id, place)
}

func (s *server) sessionReadsDirectPost(r *http.Request, id, session string) (bool, error) {
	direct, owner, head, _, err := s.directPostOwner(r.Context(), id)
	if err != nil || !direct {
		return false, err
	}
	if in, _, err := s.inDirectConversation(r, owner, head, session); err != nil || !in {
		return false, err
	}
	return s.seesDirectPost(r, id)
}

func (s *server) seesDirectPost(r *http.Request, id string) (bool, error) {
	_, viewer, resolved, err := s.requestViewerOf(r)
	if err != nil || !resolved || access.SeesEveryRow(viewer) {
		return err == nil, err
	}
	var sees bool
	err = s.deps.Store.Pool.QueryRow(r.Context(), sightCommentStatement, id, access.VisibilityArgument(viewer)).Scan(&sees)
	return sees, err
}

func dropDirectRefusal(ctx context.Context, post model.Comment) {
	if post.DirectSessionID != nil {
		dropKeyedAnswer(ctx)
	}
}

func answersSideQuestion(route apiRoute) bool {
	return route.Caller.Refusal == apicode.ReplyForbidden
}

func answersDelivery(route apiRoute) bool {
	return answersSideQuestion(route) || route.Caller.Refusal == apicode.AcceptForbidden
}

func (s *server) answeredBySession(r *http.Request, id string) (bool, error) {
	direct, _, _, found, err := s.directPostOwner(r.Context(), id)
	if err != nil {
		return false, err
	}
	if direct {
		return s.seesDirectPost(r, id)
	}
	if found {
		return false, nil
	}
	_, viewer, _, err := s.requestViewerOf(r)
	if err != nil {
		return false, err
	}
	_, asked, err := s.sideQuestionWriter(r.Context(), id, viewer)
	return asked, err
}

type deliveryAnswer struct {
	Actor          *model.Actor     `json:"actor"`
	Mentions       json.RawMessage  `json:"mentions"`
	CommandOutcome *json.RawMessage `json:"command_outcome"`
}

func readDeliveryAnswer(r *http.Request) (deliveryAnswer, error) {
	var answer deliveryAnswer
	body, err := readJSONBody(r, &answer, maxJSONRequestBytes, errJSONTooLarge)
	if err != nil {
		return deliveryAnswer{}, err
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	return answer, nil
}

const outcomeOfAnotherSession = "command_outcome requires the original session of an accepted direct command Send or Aside"

func (answer deliveryAnswer) namesMentions() bool {
	var mentions []json.RawMessage
	return len(answer.Mentions) > 0 && (json.Unmarshal(answer.Mentions, &mentions) != nil || len(mentions) > 0)
}

func (s *server) gateDeliveryAnswer(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	if !answersDelivery(route) {
		return next
	}
	answers, outside := answersSideQuestion(route), replyForbiddenSession
	if !answers {
		outside = acceptForbiddenSession
	}
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		direct, owner, head, found, err := s.directPostOwner(r.Context(), id)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		var writer string
		var asked bool
		if !found && answers {
			carried, viewer, _, err := s.requestViewerOf(r)
			if err != nil {
				s.writeAuthenticationError(w, r, err)
				return
			}
			r = carried
			if writer, asked, err = s.sideQuestionWriter(r.Context(), id, viewer); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
		}
		if !direct && !asked {
			next(w, r)
			return
		}
		answer, err := readDeliveryAnswer(r)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		actor, ok := s.requireActor(w, r, answer.Actor)
		if !ok {
			return
		}
		if asked {
			if actor.ID != writer {
				writeError(w, r, apicode.ReplyForbidden, notTheSideQuestionsWriter)
				return
			}
			next(w, r)
			return
		}
		in, _, err := s.inDirectConversation(r, owner, head, actor.ID)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if !in {
			writeError(w, r, route.Caller.Refusal, outside)
			return
		}
		if answers && answer.CommandOutcome != nil && actor.ID != owner {
			writeError(w, r, apicode.ReplyForbidden, outcomeOfAnotherSession)
			return
		}
		if answers && answer.namesMentions() {
			if route.ProjectOf == projectPathMessage {
				r = asMessageRoute(r, true)
			}
			writeError(w, r, apicode.MentionInput,
				"an answer to a direct post goes to its conversation alone and takes no mentions: leave mentions out, or post on an issue to reach another party")
			return
		}
		next(w, r)
	}
}

func (s *server) refusedDirectPostWrite(w http.ResponseWriter, r *http.Request) bool {
	direct, _, _, _, err := s.directPostOwner(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return true
	}
	if direct {
		writeError(w, r, apicode.NotAnIssueMessage,
			"a post of a direct conversation is answered, retried or taken, and nothing else changes it through a comment route")
		return true
	}
	return false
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
	direct, _, _, found, err := s.directPostOwner(r.Context(), id)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if found && !direct {
		route := "POST /api/v2/comments/{id}/replies"
		if strings.HasPrefix(r.URL.Path, "/api/v1/") {
			route = "POST /api/v1/comments/{id}/reply"
		}
		writeError(w, r, apicode.CommentNotDirect, "comment "+id+" belongs to an issue or a document: answer it at "+route)
		return
	}
	input := v2Body[directReplyInput](r)
	reply := commentReplyInput{
		Actor: input.Actor, Target: input.Target, Attempt: input.Attempt, Body: input.Body, Error: input.Error,
		CommandOutcome: input.CommandOutcome, ReplyToBlock: input.ReplyToBlock, Quote: input.Quote, Occurrence: input.Occurrence,
	}
	s.answerCommentDelivery(w, r, reply, v2Query[commentRepliesV2Query](r).FollowUp, nil)
}

type agentCommentsQuery struct {
	pageQuery
	Unread bool `query:"unread"`
}

type agentComment struct {
	shapedComment
	SendRequestKey *string `json:"send_request_key,omitempty" description:"The request key of a direct Send, returned only to its author acting as themselves."`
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
	caller, _, ok := s.admittedCaller(w, r)
	if !ok {
		return
	}
	session, err := requestSessionID(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	who, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	query := v2Query[agentCommentsQuery](r)
	args := []any{model.CanonicalLogin(who.ID), who.ID, session, nil, query.Unread}
	items, total, err := s.agentCommentReads(r.Context(), who, caller, args, agentCommentRoots+`
		select count(*) from roots where not $5::boolean or unread`, agentCommentRoots+`
		select `+inboxsql.CommentColumns+`, unread
		from comments join roots using (id)
		where not $5::boolean or unread
		order by last_moved desc, id desc
		limit $6 offset $7`, []any{query.Limit, query.Offset}, wantsDisplayTrees(r))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, newPage(items, total, query.pageQuery))
}

func (s *server) agentCommentReads(
	ctx context.Context, who, caller model.Actor, args []any, count, roots string, more []any, trees bool,
) ([]agentCommentRow, int, error) {
	tx, err := s.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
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
		root, err := scanComment(rows, &held)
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
	reader := s.readDisplayTrees(ctx, trees)
	items, err := s.agentCommentRows(ctx, tx, who, read, unread, reader)
	if err != nil {
		return nil, 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, 0, err
	}
	reader.resolve()
	return items, total, nil
}

func (s *server) agentCommentRows(ctx context.Context, q queryer, who model.Actor, roots []model.Comment, unread []bool, reader *displayTreeReader) ([]agentCommentRow, error) {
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
	replies, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Comment, error) { return scanComment(row) })
	if err != nil {
		return nil, err
	}
	every, err := s.hydrateCommentReads(ctx, q, who, who, append(append([]model.Comment{}, roots...), replies...))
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
		shaped := agentComment{shapedComment: shapedComment{Comment: post}}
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
		item.shapedComment.shape(reader)
		for reply := range item.Replies {
			item.Replies[reply].shapedComment.shape(reader)
		}
	}
	return items, nil
}

func commentSendRequestKeys(ctx context.Context, q queryer, ids []string) (map[string]*string, error) {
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
