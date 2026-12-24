package daemon

import (
	"cmp"
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/notice"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func noticeKindOf(kind record.NoticeKind) notice.Kind {
	switch kind {
	case record.WorkspaceKeptNotice, record.WorkspaceTakenNotice:
		return notice.Upgrade
	default:
		return notice.Plain
	}
}

func (r *outbox) architectNoticeJob(row record.OutboxRow, payload record.Notice, target notice.Target, tree treeSnapshot, withheld bool) noticeJob {
	published, key := payload.Published(row.ID)
	job := noticeJob{
		target: target, kind: noticeKindOf(payload.Kind), escalation: payload, wakeMark: row.HeldByPause,
		origin:    cmp.Or(payload.ResendOf, row.ID),
		checksRed: payload.ChecksRed,
		what:      fmt.Sprintf("the %s notice of %s", payload.Kind, row.Issue),
		deliver: func(ctx context.Context, role, wireKey string, keep time.Duration) (deliveryAnswer, error) {
			if withheld {
				if err := r.withheldKept(ctx, tree.root.Key, key); err != nil {
					return deliveryAnswer{}, err
				}
			}
			delivery, err := r.publishKeptNotice(ctx, row, notify.RoleTopicPrefix+role, noticeSummary(payload.Kind, row.Issue), published, wireKey, keep)
			return deliveryAnswer{delivery: delivery, published: err}, nil
		},
		stored: func(_ context.Context, role string, _ notify.Delivery) error {
			r.noticePublished(row, payload, tree.phaseRead, claim.Token(role))
			if !payload.PacedAt.IsZero() {
				r.wakeRan(row, payload)
			}
			return nil
		},
		ended: func(ctx context.Context, how string, _ uint64) error {
			switch how {
			case noticeReached:
				if payload.CatchUp != nil && payload.CatchUp.Kept != nil {
					if err := r.toldKept(ctx, tree.root.Key, key); err != nil {
						return err
					}
				}
				return r.noReaderNoticeEnded(ctx, row, payload, store.NoReaderArchitect, store.NoReaderDelivered)
			case noticeToIssue, noticeIssueUnavailable:
				if payload.CatchUp != nil && payload.CatchUp.Kept != nil {
					if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
						_, err := r.records.ReleaseKeptClaims(ctx, tx, row.ID)
						return err
					}); err != nil {
						return fmt.Errorf("release the untaken catch-up's decisions: %w", err)
					}
				}
				if err := r.keepIssueDecision(ctx, row.Issue, cmp.Or(tree.root.Key, row.Issue), payload, key); err != nil {
					return err
				}
				if how == noticeToIssue && payload.OwnerStep != nil {
					if err := r.keepOwnerStepFallback(ctx, row.Issue, *payload.OwnerStep); err != nil {
						return err
					}
				}
				return r.noReaderNoticeEnded(ctx, row, payload, store.NoReaderArchitect, noticeFallbackOutcome(how))
			default:
				return nil
			}
		},
	}
	if payload.OwnerStep != nil {
		job.received = func(ctx context.Context, session string) error {
			return r.ownerStepTold(ctx, row.Issue, *payload.OwnerStep, session)
		}
	}
	return job
}
