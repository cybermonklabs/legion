package messagekit

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/eventkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/sightkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type MessageRouteKey struct{}

type MessageRoute struct {
	Shaped bool `json:"-" dispatch:"private"`
}

// MessageRouteRefusal is err with the code a message route answers for it.
func MessageRouteRefusal(err error) error {
	var refusal *apicode.Refused
	if !errors.As(err, &refusal) {
		return err
	}
	named := *refusal
	named.Code = MessageCodeOf(refusal.Code)
	return &named
}

func MessageRouteOf(r *http.Request) (MessageRoute, bool) {
	if r == nil {
		return MessageRoute{}, false
	}
	route, ok := r.Context().Value(MessageRouteKey{}).(MessageRoute)
	return route, ok
}

func (route MessageRoute) Answer(value any, trees bool) any {
	switch value := value.(type) {
	case CommentWriteResponse:
		message := route.Answer(value.ShapedComment, trees)
		if shaped, ok := message.(wirekit.ShapedMessage); ok && len(value.People) > 0 {
			return IssueMessageResponse{ShapedMessage: shaped, People: value.People}
		}
		return message
	case displaymodel.EditedComment:
		return route.Answer(value.ShapedComment, trees)
	case displaymodel.ShapedComment:
		if !route.Shaped {
			return MessageOfComment(value.Comment)
		}
		return ShapedMessageOf(value)
	case model.Comment:
		if !route.Shaped {
			return MessageOfComment(value)
		}
		return NewShapedMessage(MessageOfComment(value), trees)
	case CommentReplyRead:
		return eventkit.ReplyRead{ShapedMessage: NewShapedMessage(MessageOfComment(value.Comment), trees), Duplicate: value.Duplicate}
	case model.CommentDelivery:
		return MessageDeliveryOf(value)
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

func MessageRouteCode(r *http.Request, code apicode.Code) apicode.Code {
	if _, ok := MessageRouteOf(r); ok {
		return MessageCodeOf(code)
	}
	return code
}

func MessageCodeOf(code apicode.Code) apicode.Code {
	if named, renamed := messageRouteCodes[code]; renamed {
		return named
	}
	return code
}

func AcceptedMessageOf(accepted AcceptedCommentDelivery) eventkit.AcceptedDelivery {
	return eventkit.AcceptedDelivery{MessageDelivery: MessageDeliveryOf(accepted.CommentDelivery), Body: accepted.Body}
}

func ShapedMessageOf(comment displaymodel.ShapedComment) wirekit.ShapedMessage {
	return wirekit.ShapedMessage{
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
			attempt := MessageDeliveryOf(delivery)
			if comment.BroadcastID != nil && attempt.SessionID == "" {
				attempt.SessionID = sightkit.Deref(comment.DirectSessionID)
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

func MessageDeliveryOf(delivery model.CommentDelivery) model.MessageDelivery {
	return model.MessageDelivery{
		MessageID: delivery.CommentID, Attempt: delivery.Attempt, Delivery: delivery.Delivery, SessionID: sightkit.Deref(delivery.SessionID),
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
	return `coalesce(` + AddressedToSQL(post) + `,
		(select min(written.target) from comment_mentions written
		 where written.comment_id = ` + post + ` and written.added_at is null having count(*) = 1))`
}

// AddressedToSQL is Comment.AddressedTo in SQL for the post whose id is the expression post.
func AddressedToSQL(post string) string {
	return `(select min(sent.target) from comment_deliveries sent
		 where sent.comment_id = ` + post + ` and sent.queues_unknown_session having count(distinct sent.target) = 1)`
}

// MessageMentions is the recipient of each post of ids that MessageMentionSQL names one for.
func MessageMentions(ctx context.Context, q wirekit.Queryer, ids []string) (map[string]string, error) {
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

func MessageMention(ctx context.Context, q wirekit.Queryer, id string) (*string, error) {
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
