package daemon

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// tellBoundaryRefused records the notice beside the outbox settlement. A retry
// after a lost commit reply, or another row refused for the same reason, cannot
// enqueue a second notice. The detail is the policy's code, not the remote body.
func (r *outbox) tellBoundaryRefused(ctx context.Context, tx pgx.Tx, target string, failure *fault.Error) error {
	if failure.Class != fault.Permanent {
		return nil
	}
	recipient := fault.RecipientOf(failure.Boundary, failure.Op)
	switch recipient {
	case fault.Architect, fault.Controller:
	default:
		return nil
	}
	event := fmt.Sprintf("%q:%q:%q:%q", target, failure.Boundary, failure.Op, failure.Code)
	first, err := r.records.MarkProcessed(ctx, tx, string(record.BoundaryRefusedNotice), event)
	if err != nil || !first {
		return err
	}
	notice := record.Notice{Kind: record.BoundaryRefusedNotice,
		Reason: fmt.Sprintf("The daemon stopped an operation for %s after a permanent refusal. Boundary: %s. Operation: %s. Class: %s. Code: %s.",
			target, failure.Boundary, failure.Op, failure.Class, failure.Code)}
	var payload record.OutboxPayload = notice
	if recipient == fault.Controller {
		payload = record.ControllerNotice(notice)
	}
	row, err := record.NewOutboxRow(target, payload, r.now().UTC())
	if err != nil {
		return err
	}
	return r.records.Enqueue(ctx, tx, row)
}
