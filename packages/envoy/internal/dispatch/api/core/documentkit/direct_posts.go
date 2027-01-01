package documentkit

import (
	"cmp"
	"context"
	"encoding/json"

	"fmt"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// ProjectKeptAttempt is the kept answer of one more attempt to deliver a post, on a comment route or on a message route. A caller who
// may not read what became of it (AttemptsWithheld) gets the attempt as it was committed, with no recipient, as their first answer
// would be now. An agent goes on reading the post that it wrote once the session that it wrote to is hidden, so its repeat reaches
// the answer that was kept before. A reply that the caller may not read is left out of it.
func ProjectKeptAttempt(ctx context.Context, q core.Queryer, stored []byte) ([]byte, error) {
	var kept struct {
		model.CommentDelivery
		MessageID string `json:"message_id"`
	}
	if err := json.Unmarshal(stored, &kept); err != nil {
		return nil, fmt.Errorf("decode a kept attempt: %w", err)
	}
	withheld, err := core.AttemptsWithheld(ctx, q, cmp.Or(kept.CommentID, kept.MessageID))
	if err != nil {
		return nil, err
	}
	if !withheld {
		read, err := core.WithoutUnreadReply(ctx, q, kept.CommentDelivery)
		if err != nil || read.ReplyID == kept.ReplyID {
			return stored, err
		}
		var members map[string]json.RawMessage
		if err := json.Unmarshal(stored, &members); err != nil {
			return nil, fmt.Errorf("decode a kept attempt: %w", err)
		}
		members["reply_id"] = json.RawMessage("null")
		return contracts.EncodeInStoredOrder(stored, members)
	}
	attempt := core.AttemptsAsCommitted([]model.CommentDelivery{kept.CommentDelivery})[0]
	var committed any = attempt
	if kept.MessageID != "" {
		attempt.CommentID = kept.MessageID
		committed = core.MessageDeliveryOf(attempt)
	}
	body, err := json.Marshal(committed)
	if err != nil {
		return nil, err
	}
	return json.Marshal(core.RecipientJSON{Body: body, Recipients: &model.WriteRecipients{Items: []model.WriteRecipient{}, EventIDs: []int64{}}})
}
