package api

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// messageOfComment is comment in a message's read shape, for a route whose answer keeps the shape
// it gave when the post was a message: its target is the session of its direct conversation, or on
// an issue its one mention, none where it names none or several; in_reply_to is the post it
// answers, else the head of its thread; and its attempts are in a message attempt's shape
// (messageDeliveryOf).
func messageOfComment(comment model.Comment) model.Message {
	inReplyTo := comment.Answers
	if inReplyTo == nil {
		inReplyTo = comment.ReplyTo
	}
	deliveries := make([]model.MessageDelivery, len(comment.Deliveries))
	for index, delivery := range comment.Deliveries {
		deliveries[index] = messageDeliveryOf(delivery)
	}
	return model.Message{
		ID: comment.ID, IssueKey: comment.IssueKey, Author: comment.Author, Body: comment.Body,
		Target: messageTargetOfComment(comment), InReplyTo: inReplyTo, BroadcastID: comment.BroadcastID,
		CreatedAt: comment.CreatedAt, EditedAt: commentEditedAt(comment), DeletedAt: comment.DeletedAt,
		DeletedBy: comment.DeletedBy, Deliveries: deliveries, ReplyBlock: comment.ReplyBlock,
		RepliesToBlock: comment.RepliesToBlock,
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
	}
}

// messageTargetOfComment is the target a message of comment's would name: session:<id> for a post
// of a direct conversation, and on an issue or a document its one mention's, nil where it has
// none or several.
func messageTargetOfComment(comment model.Comment) *string {
	if comment.IssueKey == nil && comment.ArtifactID == nil && comment.DirectSessionID != nil {
		target := "session:" + *comment.DirectSessionID
		return &target
	}
	if len(comment.Mentions) == 1 {
		target := comment.Mentions[0].Target
		return &target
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
