package conversations

import (
	"context"
	"errors"

	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/writequeue"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func DeferredRefusal(err error) (refusal, failure error) {
	var refused *apicode.Refused
	if errors.As(err, &refused) {
		return err, nil
	}
	return nil, err
}

type replyRowPlan struct {
	parentIndex refs.ItemRepair
	id          string
	createdAt   time.Time
	replyBlock  *model.ReplyBlock
	changes     model.ReferenceChanges
	write       writequeue.Step
	refusal     error
}

func lockReplyParentMessage(ctx context.Context, tx pgx.Tx, id string) error {
	return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		conversationkit.QueueReplyParentMessageLock(b, id)
		return nil
	})
}

// HydrateMessageReplyBlocks gives each message the block that it answers, where the admitted caller may read that block's
// message.
func HydrateMessageReplyBlocks(ctx context.Context, q core.Queryer, who model.Actor, messages ...*model.Message) error {
	credential, err := core.CredentialArgumentIn(ctx)
	if err != nil {
		return err
	}
	return core.HydrateMessageReplyBlocks(ctx, q, who, credential, messages)
}

func HydrateThreadReplyBlocks(ctx context.Context, q core.Queryer, who model.Actor, roots []model.Message, chains map[string][]model.Message) error {
	messages := make([]*model.Message, 0, len(roots))
	for index := range roots {
		messages = append(messages, &roots[index])
		chain := chains[roots[index].ID]
		for reply := range chain {
			messages = append(messages, &chain[reply])
		}
	}
	return HydrateMessageReplyBlocks(ctx, q, who, messages...)
}
