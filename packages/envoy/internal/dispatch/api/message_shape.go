package api

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A message route is an adapter over comments: it runs the work of the comment route that replaces
// it on a request marked as the message route's (asMessageRoute), which answers in a message's read
// shape (answerPost) and refuses with the codes the message route has always answered
// (messageRouteCode). Every post a message route reads or writes is a comment; a message a process
// of the release before wrote is the comment of the same id the copy or the mirror made of it.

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
		shaped, err := route.answer(value, wantsDisplayTrees(r))
		if err != nil {
			slog.Error("dispatch: shape a message response", "error", err)
			writeError(w, r, apicode.InternalError, "internal server error")
			return
		}
		value = shaped
	}
	WriteJSON(w, status, value)
}

// answer is value, a comment route's answer, as the message route answers it.
func (route messageRoute) answer(value any, trees bool) (any, error) {
	switch value := value.(type) {
	case advisedResponse:
		payload, err := route.answer(value.payload, trees)
		if err != nil {
			return nil, err
		}
		return advisedResponse{payload: payload, advice: value.advice}, nil
	case commentWriteResponse:
		message, err := route.answer(value.shapedComment, trees)
		if err != nil {
			return nil, err
		}
		if shaped, ok := message.(shapedMessage); ok && len(value.People) > 0 {
			return issueMessageResponse{shapedMessage: shaped, People: value.People}, nil
		}
		return message, nil
	case shapedComment:
		if !route.shaped {
			return messageOfComment(value.Comment)
		}
		return shapedMessageOf(value)
	case model.Comment:
		if !route.shaped {
			return messageOfComment(value)
		}
		msg, err := messageOfComment(value)
		if err != nil {
			return nil, err
		}
		return newShapedMessage(msg, trees), nil
	case commentReplyRead:
		msg, err := messageOfComment(value.Comment)
		if err != nil {
			return nil, err
		}
		return replyRead{shapedMessage: newShapedMessage(msg, trees), Duplicate: value.Duplicate}, nil
	case model.CommentDelivery:
		return messageDeliveryOf(value)
	case acceptedCommentDelivery:
		md, err := messageDeliveryOf(value.CommentDelivery)
		if err != nil {
			return nil, err
		}
		return acceptedDelivery{MessageDelivery: md, Body: value.Body}, nil
	}
	return value, nil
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
func shapedMessageOf(comment shapedComment) (shapedMessage, error) {
	msg, err := messageOfComment(comment.Comment)
	if err != nil {
		return shapedMessage{}, err
	}
	return shapedMessage{
		Message: msg, BodyTree: comment.BodyTree, ReplyBlock: comment.ReplyBlock, NamedDocument: comment.NamedDocument,
	}, nil
}

// messageOfComment is comment in a message's read shape, for a route whose answer keeps the shape
// it gave when the post was a message: its target is messageTargetOfComment's; in_reply_to is the
// post it answers, else the head of its thread; and its attempts are in a message attempt's shape
// (messageDeliveryOf).
func messageOfComment(comment model.Comment) (model.Message, error) {
	inReplyTo := comment.Answers
	if inReplyTo == nil {
		inReplyTo = comment.ReplyTo
	}
	deliveries := make([]model.MessageDelivery, len(comment.Deliveries))
	for index, delivery := range comment.Deliveries {
		md, err := messageDeliveryOf(delivery)
		if err != nil {
			return model.Message{}, err
		}
		deliveries[index] = md
	}
	slices.SortFunc(deliveries, func(a, b model.MessageDelivery) int {
		return a.Attempt - b.Attempt
	})
	return model.Message{
		ID: comment.ID, IssueKey: comment.IssueKey, Author: comment.Author, Body: comment.Body,
		Target: messageTargetOfComment(comment), InReplyTo: inReplyTo, BroadcastID: comment.BroadcastID,
		CreatedAt: comment.CreatedAt, EditedAt: commentEditedAt(comment), DeletedAt: comment.DeletedAt,
		DeletedBy: comment.DeletedBy, Deliveries: deliveries, ReplyBlock: comment.ReplyBlock,
		RepliesToBlock: comment.RepliesToBlock, Scope: comment.Scope,
	}, nil
}

// messageDeliveryOf is delivery, an attempt of a comment, in a message attempt's shape: the
// comment's id names its post, and an attempt that names no session names "", as a message
// attempt does.
func messageDeliveryOf(delivery model.CommentDelivery) (model.MessageDelivery, error) {
	if delivery.PostAttempt == nil {
		return model.MessageDelivery{}, fmt.Errorf("message-shaped serialization of comment %s target %s attempt %d: no legacy alias assigned",
			delivery.CommentID, delivery.Target, delivery.Attempt)
	}
	return model.MessageDelivery{
		MessageID: delivery.CommentID, Attempt: *delivery.PostAttempt, Delivery: delivery.Delivery, SessionID: deref(delivery.SessionID),
		EnvelopeID: delivery.EnvelopeID, Duplicate: delivery.Duplicate, State: delivery.State, Error: delivery.Error,
		ReplyID: delivery.ReplyID, CreatedAt: delivery.CreatedAt, RequestedBy: delivery.RequestedBy,
		AcceptedAt: delivery.AcceptedAt, AcceptedAs: delivery.AcceptedAs, WithdrawnAt: delivery.WithdrawnAt,
	}, nil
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

// messageMentionOf is the mention a message of comment's would go to, as its message side holds it
// where it has one (mirror_comment_target): the party it was written to (model.Comment.WrittenTo),
// whichever mentions an edit adds. A reply written to nobody has the one mention an edit gave it,
// but for a carried one, and a thread's first post, which a tab of the build before sends its
// replies to, has none.
func messageMentionOf(comment model.Comment) *string {
	if target := comment.WrittenTo(); target != nil || comment.ReplyTo == nil || comment.CarriedReply {
		return target
	}
	if len(comment.Mentions) == 1 {
		return &comment.Mentions[0].Target
	}
	return nil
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
