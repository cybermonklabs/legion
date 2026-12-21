package daemon

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/notice"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

const (
	noticePublishCarrier = "publish"
	noticeStartCarrier   = "start"
)

type noticeOperation struct {
	carrier string
	issue   string
	cause   error
}

// noticeOperationFailure is a failed attempt, not a wait for the recipient. It still
// respects the notice's earlier deadline when the outbox sets the next attempt.
type noticeOperationFailure struct {
	error
	at time.Time
}

func (e noticeOperationFailure) Unwrap() error { return e.error }

func failedNoticeOperation(err error) bool {
	return err != nil && !errors.Is(err, wait.ErrWaiting) && !errors.Is(err, context.Canceled)
}

func noticePublishResult(issue string, o notice.Outcome, cause error) noticeOperation {
	switch o.Kind {
	case notice.Stored, notice.Held:
		if cause == nil {
			return noticeOperation{carrier: noticePublishCarrier, issue: issue}
		}
	case notice.Failed:
		var unconfirmed notify.ErrNotDelivered
		if failedNoticeOperation(cause) && !errors.Is(cause, notify.ErrNoHolder) &&
			!errors.Is(cause, notify.ErrHolderUnresponsive) &&
			!(errors.As(cause, &unconfirmed) && unconfirmed.Reason == notify.ReasonReceiptTimeout) {
			return noticeOperation{carrier: noticePublishCarrier, issue: issue, cause: cause}
		}
	}
	return noticeOperation{}
}

// setNoticeOperation changes the contribution under the notice's own lock, alongside
// the outcome that opened or recovered it. Another process can retry the outbox write.
func (r *outbox) setNoticeOperation(ctx context.Context, tx pgx.Tx, id string, a *noticeAttempt, op noticeOperation) error {
	var open *bool
	switch op.carrier {
	case noticePublishCarrier:
		open = &a.PublishOutage
	case noticeStartCarrier:
		open = &a.StartOutage
	default:
		return nil
	}
	failed := op.cause != nil
	if *open == failed {
		return nil
	}
	row, _ := record.NoticeOutboxRow(id)
	var reason string
	if failed {
		reason = storetext.FarSideError(op.cause.Error())
	}
	if err := r.carryNoticeOutage(ctx, tx, op.issue, row, op.carrier, reason, failed); err != nil {
		return err
	}
	*open = failed
	return nil
}

// noticeStartFailed records a failed start without consuming the owed start effect.
func (r *outbox) noticeStartFailed(ctx context.Context, row record.OutboxRow, f notice.Effect, cause error) (noticeRun, error) {
	return r.stepNotice(ctx, func(ctx context.Context, tx pgx.Tx, run *noticeRun, _ core.Time) ([]notice.Event, error) {
		if !slices.Contains(run.Owed, f) || !coreHolds(run.State, f.ID) {
			return nil, nil
		}
		a := run.Attempts[f.ID]
		if err := r.setNoticeOperation(ctx, tx, f.ID, &a, noticeOperation{carrier: noticeStartCarrier, issue: row.Issue, cause: cause}); err != nil {
			return nil, err
		}
		if a != run.Attempts[f.ID] {
			run.keepAttempt(f.ID, a)
		}
		return nil, nil
	})
}
