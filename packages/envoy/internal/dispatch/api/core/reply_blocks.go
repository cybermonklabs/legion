package core

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

// HydrateMessageReplyBlocksForServer gives each message the block that it answers, whoever calls: an event or a frame goes to
// more readers than the caller. The answer to an edit or a delete shows the block too, and only an issue's message takes one.
func HydrateMessageReplyBlocksForServer(ctx context.Context, q Queryer, messages ...*model.Message) error {
	return HydrateMessageReplyBlocks(ctx, q, EveryReader, nil, messages)
}

func HydrateMessageReplyBlocks(ctx context.Context, q Queryer, who model.Actor, credential []byte, messages []*model.Message) error {
	ids := make([]string, 0, len(messages))
	for _, message := range messages {
		if message.RepliesToBlock != nil {
			ids = append(ids, message.ID)
		}
	}
	blocks, err := refs.MessageReplyBlocks(ctx, q, who, credential, ids)
	if err != nil {
		return err
	}
	for _, message := range messages {
		message.ReplyBlock = blocks[message.ID]
	}
	return nil
}
