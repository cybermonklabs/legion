package api

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const maxMessageReplyPreview16 = 160

func directPostsGoAsMessages() bool { return os.Getenv("DISPATCH_TRIAL_DIRECT_FORM") != "comment" }

// messageFrameOf is a direct post, a broadcast's copy or a system question in the form of a
// message, which every plugin reads: the frame's event, and what it says of the delivery.
func messageFrameOf(
	ctx context.Context, q queryer, comment model.Comment, target string, attempt int, mode string,
) (model.Event, map[string]any, error) {
	message := messageOfComment(comment)
	message.Target, message.Deliveries = &target, []model.MessageDelivery{}
	payload := model.MessageEventPayload{
		Message: message, ReferenceChangesPayload: model.NewReferenceChangesPayload(model.ReferenceChanges{}),
	}
	payload.Body, payload.BodyTruncated = model.EventBody(message.Body)
	if message.InReplyTo != nil {
		var answered string
		err := q.QueryRow(ctx, `select body from comments where id = $1::uuid`, *message.InReplyTo).Scan(&answered)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return model.Event{}, nil, fmt.Errorf("read the post that %s answers for its frame: %w", comment.ID, err)
		}
		if message.ReplyBlock != nil {
			answered = message.ReplyBlock.Text
		}
		payload.ReplyBody, payload.ThreadTarget = text.HeadRunes(answered, maxMessageReplyPreview16), target
	}
	event := model.Event{Type: "message.created", Actor: comment.Author, Payload: payload}
	return event, map[string]any{"attempt": attempt, "mode": mode}, nil
}
