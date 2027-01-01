package core

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

type messageRouteKey struct{}

type messageRoute struct {
	shaped bool
}

func AsMessageRoute(r *http.Request, shaped bool) *http.Request {
	return r.WithContext(asMessageRoute(r.Context(), messageRoute{shaped: shaped}))
}

func asMessageRoute(ctx context.Context, route messageRoute) context.Context {
	return context.WithValue(ctx, messageRouteKey{}, route)
}

// JudgeOnMessageRoute is what judge, a check of a comment write, says for a message route that makes
// the write: judged with the rules of such a route, and with the codes the route answers.
func JudgeOnMessageRoute(ctx context.Context, judge func(ctx context.Context) (*RuleAtCall, error)) (*RuleAtCall, error) {
	atCall, err := judge(asMessageRoute(ctx, messageRoute{shaped: true}))
	if atCall != nil {
		atCall = RuleAtCallOf(messageCodeOf(atCall.Code), atCall.Detail)
	}
	return atCall, MessageRouteRefusal(err)
}

// MessageRouteRefusal is err with the code a message route answers for it.
func MessageRouteRefusal(err error) error {
	var refusal *apicode.Refused
	if !errors.As(err, &refusal) {
		return err
	}
	named := *refusal
	named.Code = messageCodeOf(refusal.Code)
	return &named
}

func MessageRouteOf(r *http.Request) (messageRoute, bool) {
	if r == nil {
		return messageRoute{}, false
	}
	route, ok := r.Context().Value(messageRouteKey{}).(messageRoute)
	return route, ok
}

func OnMessageRoute(ctx context.Context) bool {
	_, ok := ctx.Value(messageRouteKey{}).(messageRoute)
	return ok
}

func AnswerPost(w http.ResponseWriter, r *http.Request, status int, value any) {
	if route, ok := MessageRouteOf(r); ok {
		trees := texttrees.Wanted(r)
		value = displaymodel.Reshaped(value, func(payload any) any { return route.answer(payload, trees) })
	}
	WriteJSON(w, status, value)
}

func (route messageRoute) answer(value any, trees bool) any {
	switch value := value.(type) {
	case CommentWriteResponse:
		message := route.answer(value.ShapedComment, trees)
		if shaped, ok := message.(ShapedMessage); ok && len(value.People) > 0 {
			return IssueMessageResponse{ShapedMessage: shaped, People: value.People}
		}
		return message
	case displaymodel.EditedComment:
		return route.answer(value.ShapedComment, trees)
	case displaymodel.ShapedComment:
		if !route.shaped {
			return MessageOfComment(value.Comment)
		}
		return ShapedMessageOf(value)
	case model.Comment:
		if !route.shaped {
			return MessageOfComment(value)
		}
		return NewShapedMessage(MessageOfComment(value), trees)
	case CommentReplyRead:
		return ReplyRead{ShapedMessage: NewShapedMessage(MessageOfComment(value.Comment), trees), Duplicate: value.Duplicate}
	case model.CommentDelivery:
		return messageDeliveryOf(value)
	case AcceptedCommentDelivery:
		return AcceptedMessageOf(value)
	}
	return value
}

var messageRouteCodes = map[apicode.Code]apicode.Code{
	apicode.InvalidComment:  apicode.InvalidMessage,
	apicode.MentionInput:    apicode.MessageInput,
	apicode.CommentNotFound: apicode.MessageNotFound,
	apicode.CommentIDInput:  apicode.MessageIDInput,
}

func messageRouteCode(r *http.Request, code apicode.Code) apicode.Code {
	if _, ok := MessageRouteOf(r); ok {
		return messageCodeOf(code)
	}
	return code
}

func messageCodeOf(code apicode.Code) apicode.Code {
	if named, renamed := messageRouteCodes[code]; renamed {
		return named
	}
	return code
}

func AcceptedMessageOf(accepted AcceptedCommentDelivery) AcceptedDelivery {
	return AcceptedDelivery{MessageDelivery: messageDeliveryOf(accepted.CommentDelivery), Body: accepted.Body}
}

func ShapedMessageOf(comment displaymodel.ShapedComment) ShapedMessage {
	return ShapedMessage{
		Message: MessageOfComment(comment.Comment), BodyTree: comment.BodyTree, ReplyBlock: comment.ReplyBlock,
		NamedDocument: comment.NamedDocument,
	}
}

func MessageOfComment(comment model.Comment) model.Message {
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
				attempt.SessionID = Deref(comment.DirectSessionID)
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

func messageDeliveryOf(delivery model.CommentDelivery) model.MessageDelivery {
	return model.MessageDelivery{
		MessageID: delivery.CommentID, Attempt: delivery.Attempt, Delivery: delivery.Delivery, SessionID: Deref(delivery.SessionID),
		EnvelopeID: delivery.EnvelopeID, Duplicate: delivery.Duplicate, State: delivery.State, Error: delivery.Error,
		ReplyID: delivery.ReplyID, CreatedAt: delivery.CreatedAt, RequestedBy: delivery.RequestedBy,
		AcceptedAt: delivery.AcceptedAt, AcceptedAs: delivery.AcceptedAs, WithdrawnAt: delivery.WithdrawnAt,
		FirstTriedAt: delivery.FirstTriedAt, StoppedAt: delivery.StoppedAt,
	}
}

func messageTargetOfComment(comment model.Comment) *string {
	if comment.IssueKey == nil && comment.ArtifactID == nil && comment.DirectSessionID != nil {
		target := "session:" + *comment.DirectSessionID
		return &target
	}
	return messageMentionOf(comment)
}

func messageMentionOf(comment model.Comment) *string {
	if sent := comment.AddressedTo(); sent != "" {
		return &sent
	}
	if written := comment.WrittenTo(); written != nil {
		return written
	}
	return comment.AnswerTarget
}

// messageMentionSQL is messageMentionOf in SQL for the post whose id is the expression post, but for
// an agent's answer, whose target answerTargets reads.
func MessageMentionSQL(post string) string {
	return `coalesce(` + addressedToSQL(post) + `,
		(select min(written.target) from comment_mentions written
		 where written.comment_id = ` + post + ` and written.added_at is null having count(*) = 1))`
}

// addressedToSQL is Comment.AddressedTo in SQL for the post whose id is the expression post.
func addressedToSQL(post string) string {
	return `(select min(sent.target) from comment_deliveries sent
		 where sent.comment_id = ` + post + ` and sent.queues_unknown_session having count(distinct sent.target) = 1)`
}

// MessageMentions is the recipient of each post of ids that MessageMentionSQL names one for.
func MessageMentions(ctx context.Context, q Queryer, ids []string) (map[string]string, error) {
	rows, err := q.Query(ctx, `select post.id::text, `+MessageMentionSQL("post.id")+` from unnest($1::text[]::uuid[]) as post(id)`, ids)
	if err != nil {
		return nil, fmt.Errorf("read the recipients of posts: %w", err)
	}
	mentions := make(map[string]string, len(ids))
	var post string
	var target *string
	if _, err := pgx.ForEachRow(rows, []any{&post, &target}, func() error {
		if target != nil {
			mentions[post] = *target
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the recipients of posts: %w", err)
	}
	return mentions, nil
}

func MessageMention(ctx context.Context, q Queryer, id string) (*string, error) {
	post, err := uuid.Parse(id)
	if err != nil {
		return nil, nil
	}
	var target *string
	if err := q.QueryRow(ctx, `select `+MessageMentionSQL("$1::uuid"), post).Scan(&target); err != nil {
		return nil, fmt.Errorf("read the recipient of post %s: %w", post, err)
	}
	if target != nil {
		return target, nil
	}
	targets, err := answerTargets(ctx, q, []string{post.String()})
	if err != nil {
		return nil, err
	}
	if target, answered := targets[post.String()]; answered {
		return &target, nil
	}
	return nil, nil
}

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
