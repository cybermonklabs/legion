package daemon

import (
	"context"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/claim"
	outboxkit "github.com/sjawhar/legion/daemon/internal/outbox"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type noticeValidation struct {
	issue               record.Issue
	tree                treeSnapshot
	payload             record.Notice
	architect           claim.Token
	withheld            *bool
	ancestors           map[claim.Token]bool
	resend              bool
	park                bool
	held                supervise.ClaimView
	verificationChecked bool
	taskEnd             *taskEndOutcome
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

func (r *outbox) validateOrdinaryNotice(ctx context.Context, row record.OutboxRow, payload record.Notice) (noticeValidation, outboxkit.Verdict, error) {
	if !isTaskEnd(payload) {
		return r.readOrdinaryNotice(ctx, row, payload)
	}
	outcome := &taskEndOutcome{}
	read, verdict, err := r.readOrdinaryNotice(withTaskEndOutcome(ctx, outcome), row, payload)
	if err != nil || verdict.Drop != "" {
		return read, verdict, r.keepTaskEnd(ctx, row, payload, outcome, err)
	}
	read.taskEnd = outcome
	return read, verdict, nil
}

func (r *outbox) executeNotice(ctx context.Context, row record.OutboxRow, payload record.OutboxPayload, read noticeValidation) error {
	if checked, ok := payload.(record.ClosedChildCheckNotice); ok {
		return r.deliverClosedChildCheckNotice(ctx, row, checked, read)
	}
	notice := payload.(record.Notice)
	if read.taskEnd == nil {
		return r.deliverAndSettleNotice(ctx, row, notice, read)
	}
	err := r.deliverAndSettleNotice(withTaskEndOutcome(ctx, read.taskEnd), row, notice, read)
	return r.keepTaskEnd(ctx, row, notice, read.taskEnd, err)
}

func (r *outbox) deliverAndSettleNotice(ctx context.Context, row record.OutboxRow, payload record.Notice, read noticeValidation) error {
	if err := r.deliverNotice(ctx, row, read); err != nil {
		return err
	}
	return r.settleTold(ctx, row, payload)
}
