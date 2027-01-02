package daemon

import (
	"context"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/claim"
	outboxkit "github.com/sjawhar/legion/daemon/internal/outbox"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type noticeValidation struct {
	issue     record.Issue
	tree      treeSnapshot
	payload   record.Notice
	architect claim.Token
	withheld  *bool
	ancestors map[claim.Token]bool
}

func (r *outbox) validateNotice(ctx context.Context, row record.OutboxRow, payload record.OutboxPayload) (noticeValidation, outboxkit.Verdict, error) {
	switch value := payload.(type) {
	case record.Notice:
		if err := r.waitRetainedTaskNotice(ctx, row); err != nil {
			return noticeValidation{}, outboxkit.Verdict{}, err
		}
		return r.validateOrdinaryNotice(ctx, row, value)
	case record.ClosedChildCheckNotice:
		return r.validateClosedChildCheckNotice(ctx, row, value)
	default:
		return noticeValidation{}, outboxkit.Verdict{}, fmt.Errorf("outbox row %d: the notice descriptor cannot run a %T", row.ID, payload)
	}
}

func (r *outbox) executeNotice(ctx context.Context, row record.OutboxRow, payload record.OutboxPayload, read noticeValidation) error {
	if checked, ok := payload.(record.ClosedChildCheckNotice); ok {
		return r.deliverClosedChildCheckNotice(ctx, row, checked, read)
	}
	if err := r.deliverNotice(ctx, row, read); err != nil {
		return err
	}
	return r.settleTold(ctx, row, payload.(record.Notice))
}
