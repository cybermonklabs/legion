package daemon

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func (r *outbox) settleStoredNotice(ctx context.Context, stored intake.KeptNotice) error {
	exception := stored.Exception
	reported, ok, err := r.exceptionNotice(ctx, exception)
	if err != nil {
		return fmt.Errorf("read whether this daemon published the notice of stored notice %s: %w", stored.ID, err)
	}
	if exception.Reason != listenerwire.ReasonExpired && exception.Reason != listenerwire.ReasonRecipientRefused {
		if ok {
			pg.OnCommit(ctx, func() {
				r.log.Warn("stored notice of a reason this daemon does not know: nothing is queued again and nothing ends",
					"reason", exception.Reason, "key", exception.DedupeKey, "topic", exception.OriginalTopic, "notice", stored.ID)
			})
		}
		return nil
	}
	if !ok {
		r.unsettledOwnSend(ctx, stored)
		return nil
	}
	pg.OnCommit(ctx, func() {
		r.log.Warn("outbox notice ended undelivered: Envoy reported it "+exception.Reason, "issue", reported.issue, "kind", reported.notice.Kind,
			"topic", exception.OriginalTopic, "key", exception.DedupeKey, "reason", exception.Reason, "resends", reported.notice.Resends, "notice", stored.ID)
	})
	if reported.notice.CatchUp != nil {
		if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			return record.ForgetPublishedCatchUp(ctx, tx, reported.issue)
		}); err != nil {
			return fmt.Errorf("forget the catch-up of %s that Envoy reported %s: %w", reported.issue, exception.Reason, err)
		}
	}
	if reported.notice.NamesKept() {
		return r.unreadKept(ctx, reported, exception.Reason)
	}
	return nil
}

func (r *outbox) unsettledOwnSend(ctx context.Context, stored intake.KeptNotice) {
	exception := stored.Exception
	if !record.IsDaemonSendKey(exception.DedupeKey) {
		return
	}
	fields := []any{"key", exception.DedupeKey, "reason", exception.Reason, "lane", exception.OriginalTopic, "notice", stored.ID}
	if kind, issue, named := parseNoticeSummary(exception.PayloadSummary); named {
		fields = append(fields, "issue", issue, "kind", kind)
	}
	pg.OnCommit(ctx, func() {
		r.log.Warn("stored notice of this daemon's own send that it does not settle: nothing is queued again and nothing ends", fields...)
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
