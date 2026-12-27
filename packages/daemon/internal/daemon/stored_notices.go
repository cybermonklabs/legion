package daemon

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const (
	storedLost             = "lost"
	storedExpired          = "expired"
	storedRecipientRefused = "recipient_refused"
)

func (r *outbox) settleStoredNotice(ctx context.Context, stored intake.KeptNotice) error {
	if r.supervisor == nil {
		return errors.New("stored notice settlement has no claim supervisor")
	}
	stored.Exception.ReadState = stored.ReadState()
	reported, ok, err := r.exceptionNotice(ctx, stored.Exception)
	if err != nil {
		return fmt.Errorf("read whether this daemon published the notice of stored notice %s: %w", stored.ID, err)
	}
	switch reason := stored.Exception.Reason; {
	case reason != storedLost && reason != storedExpired && reason != storedRecipientRefused:
		if ok {
			r.unfamiliarReason(ctx, stored.Exception, "notice", stored.ID)
		}
		return nil
	case !ok:
		r.unsettledOwnSend(ctx, stored)
		return nil
	case reason == storedLost:
		return r.reholdNotice(ctx, reported, reason, stored.Exception.RecipientSession)
	default:
		return r.endNotice(ctx, reported, reason, "outbox notice ended undelivered: Envoy reported it "+reason,
			fmt.Sprintf("not delivered: its stored notice ended it (%s)", reason))
	}
}

func (r *outbox) unsettledOwnSend(ctx context.Context, stored intake.KeptNotice) {
	exception := stored.Exception
	if !record.IsDaemonSendKey(exception.DedupeKey) {
		return
	}
	kind, issue, named := parseNoticeSummary(exception.PayloadSummary)
	onceCommitted(ctx, func() {
		log := r.readStateLog(exception.ReadState)
		if named {
			log = log.With("issue", issue, "kind", kind)
		}
		log.Warn("stored notice of this daemon's own send that it does not settle: nothing is queued again and nothing ends",
			"key", exception.DedupeKey, "reason", exception.Reason, "lane", exception.OriginalTopic, "notice", stored.ID)
	})
}

type storedNotices struct{ w *workflowRuntime }

func (h storedNotices) Apply(ctx context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
	stored, ok := fact.(intake.KeptNotice)
	if !ok {
		return intake.Result{}, nil
	}
	if h.w.outbox == nil {
		return intake.Result{}, errors.New("a stored notice reached the workflow before its outbox was attached")
	}
	return intake.Result{}, h.w.outbox.settleStoredNotice(ctx, stored)
}
