package conversationkit

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/attempts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func MentionForTarget(target, delivery string) model.Mention {
	var sessionID *string
	if id, named := model.MentionSession("", target); named {
		sessionID = &id
	}
	return model.Mention{Target: target, Delivery: delivery, SessionID: sessionID}
}

func CommentEventOwnerKey(comment model.Comment) string {
	if comment.IssueKey == nil && comment.ArtifactID == nil && comment.DirectSessionID != nil {
		return "agent:" + *comment.DirectSessionID
	}
	owner := store.OwnerOf(comment.IssueKey, comment.ArtifactID)
	if owner == nil {
		return ""
	}
	return owner.LockKey()
}

func QueueMentionAttempt(
	ledger core.WriteQueue, commentID string, mention model.Mention, delivery core.AttemptDelivery, attempt *model.CommentDelivery,
) error {
	return ledger.Queue(func(b *store.WriteBatch) error {
		return attempts.QueueFirst(b, attempts.First{
			PostID: commentID, Target: mention.Target, Delivery: mention.Delivery, Urgency: delivery.Urgency,
			ConnectedOnly: delivery.ConnectedOnly, RequestedBy: delivery.RequestedBy,
			QueuesUnknownSession: delivery.QueuesUnknownSession, CreatedAt: delivery.CreatedAt,
		}, attempt)
	})
}

func QueueMentionIntents(ledger core.WriteQueue, comment model.Comment, mentions []model.Mention, waits *[]string) error {
	owner := CommentEventOwnerKey(comment)
	return ledger.Queue(func(b *store.WriteBatch) error {
		for _, mention := range mentions {
			attempts.QueueSend(b, attempts.Send{
				Key:        attempts.Key{PostID: comment.ID, Target: mention.Target, Number: 1},
				EventOwner: owner,
				DedupeID:   model.CommentMentionIdempotencyKey(comment.ID, mention.Target, mention.Delivery, 1),
			}, waits)
		}
		return nil
	})
}
