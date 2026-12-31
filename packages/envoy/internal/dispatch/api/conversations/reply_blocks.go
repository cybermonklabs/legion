package conversations

import (
	"context"
	"errors"

	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/writequeue"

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
		core.QueueReplyParentMessageLock(b, id)
		return nil
	})
}
