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

// A direct post is a comment whose owner is one session: each post of a person's direct
// conversation with that session, its root, each reply in it and the session's own answers. Its
// routes are POST and GET /agents/{session_id}/comments and POST /comments/{id}/direct-replies;
// every other route that takes a comment's id holds it to the rules of a direct conversation
// (admitsDirectPostRead, gateDeliveryAnswer, refusedDirectPostWrite).

// directPostInput is the body of POST /agents/{session_id}/comments: a person's post to one
// session, or their next post in its direct conversation (reply_to), with its delivery mode and the
// urgency and connected_only its attempt carries. Mentions is here to be refused: a direct post goes
// to its session alone.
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
	Urgency *string `json:"urgency"`
	// ConnectedOnly asks that the post reach a session running now or not at all, as a direct
	// message's connected_only does (createAgentMessageInput).
	ConnectedOnly bool `json:"connected_only"`
}

// directPost is what a direct post's write adds to a comment's (validateAndWriteComment): the person who
// writes it, its session, the request key of the person's own Send, its attempt's urgency and
// connected_only, and whether the live view sent it.
type directPost struct {
	actor          model.Actor
	session        string
	sendRequestKey *string
	urgency        *string
	connectedOnly  bool
	liveView       bool
	returnPending  bool
}

// mentions is the delivery mode and the one mention of a direct post: its session. A request that
// names anybody is refused, storing nothing, and a party the body names stays a plain reference, so
// the post reaches its session alone and no person's Inbox.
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

// author is the person who writes the post, nobody for a comment that is no direct post.
func (direct *directPost) author() model.Actor {
	if direct == nil {
		return model.Actor{}
	}
	return direct.actor
}

// attempt is what attempt 1 of the post carries beside its mode; nothing for a comment that is no
// direct post.
func (direct *directPost) attempt() attemptDelivery {
	if direct == nil {
		return attemptDelivery{}
	}
	return attemptDelivery{urgency: direct.urgency, connectedOnly: direct.connectedOnly, requestedBy: &direct.actor}
}

// noted records the post on the request's access log line, as a direct message's send does
// (noteAgentSend): its id, whether the live view sent it, and attempt 1's envelope where the
// listener took it.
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

// createDirectPost is POST /agents/{session_id}/comments at both versions: a person's direct post
// to the session the path names (writeDirectPost).
func (s *server) createDirectPost(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	s.writeDirectPost(w, r, actor, v2Body[directPostInput](r))
}

// writeDirectPost writes input, actor's direct post to the session the path's {session_id}
// names, as a comment that session owns (writeComment): the work of POST
// /agents/{session_id}/comments and of the agent message routes. The person is recorded with the
// credential's act (actingPerson), so a post an agent's token writes is a card, never the
// person's turn. A Send under a request key keeps the key beside the post when the person acts as
// themselves (comment_send_request_keys).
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

// awaitOneAttemptSettled waits up to a second for the relay's outcome of the one attempt a post's
// create opened (awaitRelayOutcome) - a direct post's, or an issue message's at its message route -
// and leaves it in comment as the relay settled it, or pending, as a message's create answered its
// attempt.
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

// ownDirectPost is a direct post Dispatch writes itself, in a write's own transaction: a
// broadcast's copy to one of its sessions (writeBroadcast), or an Ask Rewrite side question to the
// session that asked (sendRewriteSideQuestion). It starts a conversation with session, by author,
// in mode delivery; a copy names its broadcast, its place in the order the sender listed the
// sessions, and the broadcast's time, which every copy of one broadcast shares. attempt is what
// attempt 1 carries beside its mode.
type ownDirectPost struct {
	session, body, delivery string
	author                  model.Actor
	broadcastID             *string
	broadcastPosition       *int
	createdAt               time.Time
	attempt                 attemptDelivery
}

// queueDirectPost queues post on ledger, in tx, as a person's direct post is written
// (writeComment): its node, between its author and its session (graphstore.CommentScope), and its
// row; its one mention, of its session, and that mention's attempt 1, pending and claimed, which
// attempt receives once the batch runs; its blocks and references; its comment.created, on its
// session's lane; and attempt 1's delivery intent, whose id intents receives, which the outbox
// relays after the commit. A conversation's root holds no owner lock, since no other write of it
// can precede its row. It answers the post as its write leaves it, its attempts not yet read, and
// its queued event.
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

// directPostOwner is what owns the comment a path's {id} names, read without a lock: whether it
// is a post of no issue and no document, the session of its direct conversation, "" on every other
// comment, and the head of its thread. found is false for an id that is no uuid or that no comment
// holds, which the route answers for itself. A comment's issue and document never move.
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

// admitsDirectPostRead holds a read by id of a post of a direct conversation to the session rule
// a direct message's read kept: a credential with the person scope reads it (refs.DirectPostReader),
// and every other is read as the session it proves, or else the one its session parameter names: none
// at all is 400 SESSION_REQUIRED, and a session outside the conversation - not its session, not a
// session that wrote in it, and not one the listener confirms as its session's successor - is 403
// THREAD_FORBIDDEN. A comment an issue or a document owns, and an id no comment holds, are the
// route's to answer. It reports whether the read may go on, once it has written the refusal where not.
func (s *server) admitsDirectPostRead(w http.ResponseWriter, r *http.Request) bool {
	_, ok := s.admitsDirectPostReadAs(w, r)
	return ok
}

// admitsDirectPostReadAs is admitsDirectPostRead, with the session of the conversation where the
// listener's confirmation of its successor is what admitted the read, which a message route's
// read names in replaced_session; "" where anything else admitted it.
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
	session, ok := directReader(w, r, caller)
	if !ok {
		return "", false
	}
	if session == "" {
		writeError(w, r, apicode.SessionRequired, "a direct conversation is read as a session in it: name yours in ?session=")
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

func directReader(w http.ResponseWriter, r *http.Request, caller model.Actor) (string, bool) {
	person, proven := refs.DirectPostReader(caller)
	session := requestSession(r)
	if !person && proven != "" && session != "" && session != proven {
		writeError(w, r, apicode.ActorSessionMismatch,
			"this request's credential acts for a session of its own, and its session parameter names another session; GET /api/v1/whoami names the credential's session")
		return "", false
	}
	return cmp.Or(session, proven), true
}

// inDirectConversation reports whether session is in the direct conversation of owner whose head
// is head: it is owner, it wrote a post of the conversation, or the listener confirms it as
// owner's successor, under the caller rule a reply's successor is held to (lookUpRoleHolderReply),
// which successor reports.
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

// confirmedSuccessorOwner is the session of the direct conversation that holds the comment id
// where the listener confirms caller's proven session as that session's successor
// (inDirectConversation), which a reference read carries into refs' party rule
// (refs.WithConfirmedSuccessorOf); "" where caller holds the person scope or proves no session, where
// id names no post of a direct conversation, and where caller owns the post or wrote in its
// conversation, all of whom that rule admits or refuses by itself. The listener is asked only for
// that last caller, and with no transaction open: the reads here are statements of their own on the
// pool.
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
	Actor    *model.Actor    `json:"actor"`
	Mentions json.RawMessage `json:"mentions"`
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

// refusedDirectPostWrite answers a write of a post of a direct conversation through a comment
// route other than its own acts - an edit, a delete, a state, a follow - 409
// NOT_AN_ISSUE_MESSAGE with no text of the post, as a direct message's edit and delete are
// refused, and reports whether it did.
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

// directReplyInput is the body of POST /comments/{id}/direct-replies: the answering session in
// actor, the attempt it answers, an answer or an error, the attempt's target where the caller
// names it, the command outcome of an accepted command post, and the block of the post the
// answer quotes.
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

// answerDirectReply is POST /comments/{id}/direct-replies at both versions, whose body and query
// the route decoded: the session's answer to an attempt of a post of a direct conversation, taken
// as the comment reply route takes an answer to a mention (answerCommentDelivery), with no project
// check: the conversation holds none. A comment an issue or a document owns is 400
// COMMENT_NOT_DIRECT naming the comment reply route of the request's version. An id no comment
// holds is a Define side question's definition, whose answer that route keeps with the
// definition, or else 404 COMMENT_NOT_FOUND.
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

// agentCommentsQuery is the query of GET /agents/{session_id}/comments: one page, and unread=true
// for the conversations holding a reply the reader has not read.
type agentCommentsQuery struct {
	pageQuery
	Unread bool `query:"unread"`
}

// agentComment is one post of an agent list's row, with the request key of the Send that stored
// it, which only its author acting as themselves reads.
type agentComment struct {
	shapedComment
	SendRequestKey *string `json:"send_request_key,omitempty" description:"The request key of a direct Send, returned only to its author acting as themselves."`
}

// agentCommentRow is one conversation of GET /agents/{session_id}/comments: its root post's own
// fields at top level, its replies, oldest first, and whether it holds a reply its reader has
// not read.
type agentCommentRow struct {
	agentComment
	Replies []agentComment `json:"replies"`
	Unread  bool           `json:"unread"`
}

// agentCommentRootsCTE names `roots`: every root post to one session ($3) that its reader may
// read, each with the time its conversation last moved (last_moved) and whether it holds a reply
// the reader has not read. The roots are the session's direct posts, broadcast copies among them,
// each comment that mentions it, with or without an attempt, and each comment one of whose
// attempts reached it. An issue's or a document's comment passes its own project's read rule for
// the viewer bound at $4 (access.ItemOwnerClause), and a post of no issue and no document, which
// has no project, is every person's to read. The unread arm reads the reader's own direct posts'
// replies against their marks, as unreadDirectRepliesCTE reads a direct message's, keyed by the
// reader's canonical login ($1) and raw id ($2).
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

// agentCommentRoots is agentCommentRootsCTE with its read rule of an issue's and a document's
// comments.
var agentCommentRoots = strings.Replace(agentCommentRootsCTE, "`ITEM_OWNER`", access.ItemOwnerClause("c.issue_key", "c.artifact_id", "$4"), 1)

// listAgentComments is GET /agents/{session_id}/comments at both versions: one page of the
// session's conversations (agentCommentRoots), the one that moved last first, each as an agent
// list's row (agentCommentRow), read by the person scope, as GET /agents/{session_id}/messages is.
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

// agentCommentReads reads one session's conversations for who in one read-only snapshot: the
// projects caller reads, bound at args' $4 (agentCommentRootsCTE), then, where count is given, the
// conversations it counts, and the roots the statement roots reads with more after args, each
// with its unread verdict, as agent list rows (agentCommentRows). An access change can race the
// read, so the snapshot that read a grant reads no row written after the grant ended, a reply to
// an old root among them.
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
	// The trees are keyed by the texts the snapshot read, not by their rows.
	reader.resolve()
	return items, total, nil
}

// agentCommentRows hydrates roots and their replies through q, oldest first, in one batch and
// shapes each in reader as an agent list's row for who, with the request key of each post of
// who's own Send (comment_send_request_keys).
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
		// Each post is shaped where it stands in the answer, which the reader fills once it
		// resolves.
		item.shapedComment.shape(reader)
		for reply := range item.Replies {
			item.Replies[reply].shapedComment.shape(reader)
		}
	}
	return items, nil
}

// commentSendRequestKeys is the request key of each post of ids that has one, by the post's id
// (comment_send_request_keys), read through q. It sends no query for no id.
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
