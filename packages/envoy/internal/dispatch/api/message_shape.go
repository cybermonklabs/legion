package api

import (
	"context"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A message route is an adapter over comments: it runs the work of the comment route that replaces
// it on a request marked as the message route's (asMessageRoute), which answers in a message's read
// shape (answerPost) and refuses with the codes the message route has always answered
// (messageRouteCode). Every post a message route reads or writes is a comment; a message a process
// of the release before wrote is the comment of the same id the bridge made of it.

// messageRouteKey is the context key of a request a message route serves with a comment route's
// work.
type messageRouteKey struct{}

// messageRoute is how a message route answers the comment route's work it runs: shaped for the
// dashboard where shaped holds, as a create and a reply answer, and as the bare message where it
// does not, as an edit and a delete answer.
type messageRoute struct {
	shaped bool
}

// asMessageRoute is r marked as a request of a message route that answers shaped or bare.
func asMessageRoute(r *http.Request, shaped bool) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), messageRouteKey{}, messageRoute{shaped: shaped}))
}

// messageRouteOf is the message route r is a request of, and whether it is one. The error writers
// take a nil request where no request is at hand (requestAPIVersion), which is no message route.
func messageRouteOf(r *http.Request) (messageRoute, bool) {
	if r == nil {
		return messageRoute{}, false
	}
	route, ok := r.Context().Value(messageRouteKey{}).(messageRoute)
	return route, ok
}

// onMessageRoute reports whether ctx is the context of a request a message route serves
// (asMessageRoute), for work that holds the context and not the request.
func onMessageRoute(ctx context.Context) bool {
	_, ok := ctx.Value(messageRouteKey{}).(messageRoute)
	return ok
}

// answerPost writes value, the answer of a comment route's work, at status: as the comment route
// answers it, or in the message shape where a message route runs that work.
func answerPost(w http.ResponseWriter, r *http.Request, status int, value any) {
	if route, ok := messageRouteOf(r); ok {
		value = route.answer(value, wantsDisplayTrees(r))
	}
	WriteJSON(w, status, value)
}

// answer is value, a comment route's answer, as the message route answers it.
func (route messageRoute) answer(value any, trees bool) any {
	switch value := value.(type) {
	case advisedResponse:
		return advisedResponse{payload: route.answer(value.payload, trees), advice: value.advice}
	case commentWriteResponse:
		message := route.answer(value.shapedComment, trees)
		if shaped, ok := message.(shapedMessage); ok && len(value.People) > 0 {
			return issueMessageResponse{shapedMessage: shaped, People: value.People}
		}
		return message
	case shapedComment:
		if !route.shaped {
			return messageOfComment(value.Comment)
		}
		return shapedMessageOf(value)
	case model.Comment:
		if !route.shaped {
			return messageOfComment(value)
		}
		return newShapedMessage(messageOfComment(value), trees)
	case commentReplyRead:
		return replyRead{shapedMessage: newShapedMessage(messageOfComment(value.Comment), trees), Duplicate: value.Duplicate}
	case model.CommentDelivery:
		return messageDeliveryOf(value)
	case acceptedCommentDelivery:
		return acceptedDelivery{MessageDelivery: messageDeliveryOf(value.CommentDelivery), Body: value.Body}
	}
	return value
}

// messageRouteCodes are the codes a comment route's work refuses with that a message route names
// as it always has.
var messageRouteCodes = map[apicode.Code]apicode.Code{
	apicode.InvalidComment:  apicode.InvalidMessage,
	apicode.MentionInput:    apicode.MessageInput,
	apicode.CommentNotFound: apicode.MessageNotFound,
	apicode.CommentIDInput:  apicode.MessageIDInput,
}

// messageRouteCode is code as r's route answers it: a message route's own name for a comment
// route's refusal (messageRouteCodes), and code itself on every other route.
func messageRouteCode(r *http.Request, code apicode.Code) apicode.Code {
	if _, ok := messageRouteOf(r); ok {
		if named, renamed := messageRouteCodes[code]; renamed {
			return named
		}
	}
	return code
}

// shapedMessageOf is comment, shaped for the dashboard, as a shaped message: the trees its read
// resolved are the message's.
func shapedMessageOf(comment shapedComment) shapedMessage {
	return shapedMessage{
		Message: messageOfComment(comment.Comment), BodyTree: comment.BodyTree, ReplyBlock: comment.ReplyBlock,
		NamedDocument: comment.NamedDocument,
	}
}

// messageOfComment is comment in a message's read shape, for a route whose answer keeps the shape
// it gave when the post was a message: its target is messageTargetOfComment's; in_reply_to is the
// post it answers, else the head of its thread; and its attempts are the comment's at
// messageMentionOf, in a message attempt's shape (messageDeliveryOf). An attempt at another mention
// has a number of that mention's own, which a message's reader would take for one of these. The
// attempt of a broadcast's copy names the copy's session before it goes out, as it always has.
func messageOfComment(comment model.Comment) model.Message {
	inReplyTo := comment.Answers
	if inReplyTo == nil {
		inReplyTo = comment.ReplyTo
	}
	target := messageMentionOf(comment)
	deliveries := make([]model.MessageDelivery, 0, len(comment.Deliveries))
	for _, delivery := range comment.Deliveries {
		if target != nil && delivery.Target == *target {
			attempt := messageDeliveryOf(delivery)
			if comment.BroadcastID != nil && attempt.SessionID == "" {
				attempt.SessionID = deref(comment.DirectSessionID)
			}
			deliveries = append(deliveries, attempt)
		}
	}
	return model.Message{
		ID: comment.ID, IssueKey: comment.IssueKey, Author: comment.Author, Body: comment.Body,
		Target: messageTargetOfComment(comment), InReplyTo: inReplyTo, BroadcastID: comment.BroadcastID,
		CreatedAt: comment.CreatedAt, EditedAt: commentEditedAt(comment), DeletedAt: comment.DeletedAt,
		DeletedBy: comment.DeletedBy, Deliveries: deliveries, ReplyBlock: comment.ReplyBlock,
		RepliesToBlock: comment.RepliesToBlock, Scope: comment.Scope,
	}
}

// messageDeliveryOf is delivery, an attempt of a comment, in a message attempt's shape: the
// comment's id names its post, and an attempt that names no session names "", as a message
// attempt does.
func messageDeliveryOf(delivery model.CommentDelivery) model.MessageDelivery {
	return model.MessageDelivery{
		MessageID: delivery.CommentID, Attempt: delivery.Attempt, Delivery: delivery.Delivery, SessionID: deref(delivery.SessionID),
		EnvelopeID: delivery.EnvelopeID, Duplicate: delivery.Duplicate, State: delivery.State, Error: delivery.Error,
		ReplyID: delivery.ReplyID, CreatedAt: delivery.CreatedAt, RequestedBy: delivery.RequestedBy,
		AcceptedAt: delivery.AcceptedAt, AcceptedAs: delivery.AcceptedAs, WithdrawnAt: delivery.WithdrawnAt,
		FirstTriedAt: delivery.FirstTriedAt, StoppedAt: delivery.StoppedAt,
	}
}

// messageTargetOfComment is the target a message of comment's would name: session:<id> for a post
// of a direct conversation, and on an issue or a document its messageMentionOf.
func messageTargetOfComment(comment model.Comment) *string {
	if comment.IssueKey == nil && comment.ArtifactID == nil && comment.DirectSessionID != nil {
		target := "session:" + *comment.DirectSessionID
		return &target
	}
	return messageMentionOf(comment)
}

// messageMentionOf is the mention a message of comment's goes to: the party it was written to,
// whichever mentions an edit adds, as an edit never gave a message a target; and for a session's
// answer, which its comment writes to nobody, the party of the attempt it answers.
func messageMentionOf(comment model.Comment) *string {
	if written := comment.WrittenTo(); written != nil {
		return written
	}
	return comment.AnswerTarget
}

// messageMention is messageMentionOf of the post id names, nil where no post has that id.
func (s *server) messageMention(ctx context.Context, id string) (*string, error) {
	post, err := uuid.Parse(id)
	if err != nil {
		return nil, nil
	}
	mentions, err := s.loadCommentMentions(ctx, s.deps.Store.Pool, []string{post.String()})
	if err != nil {
		return nil, err
	}
	if written := messageMentionOf(model.Comment{Mentions: mentions[post.String()]}); written != nil {
		return written, nil
	}
	targets, err := answerTargets(ctx, s.deps.Store.Pool, []string{post.String()})
	if err != nil {
		return nil, err
	}
	if target, answered := targets[post.String()]; answered {
		return &target, nil
	}
	return nil, nil
}

// commentEditedAt is the time comment's edit mark names, nil on a comment nobody edited. A
// comment's read writes the mark as RFC 3339 text (timestampPtr), which parses back whole.
func commentEditedAt(comment model.Comment) *time.Time {
	if comment.EditedAt == nil {
		return nil
	}
	at, err := time.Parse(time.RFC3339Nano, *comment.EditedAt)
	if err != nil {
		return nil
	}
	return &at
}
