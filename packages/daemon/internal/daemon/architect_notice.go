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
	"github.com/sjawhar/legion/daemon/internal/supervise"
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
	var owner supervise.Claim
	return noticeJob{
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
			if payload.OwnerStep != nil {
				held, err := r.heldClaim(ctx, nil, claim.Token(role))
				if err != nil {
					return deliveryAnswer{}, err
				}
				owner = held.Claim
			}
			if err := store.KeepPublishedNoticeKey(ctx, r.pool, wireKey); err != nil {
				return deliveryAnswer{}, fmt.Errorf("keep the key of the notice for %s before its publish: %w", row.Issue, err)
			}
			delivery, err := r.publishKeptNotice(ctx, notify.RoleTopicPrefix+role, noticeSummary(payload.Kind, row.Issue), published, wireKey, keep)
			return deliveryAnswer{delivery: delivery, published: err}, nil
		},
		taken: func(ctx context.Context, role string, delivery notify.Delivery) error {
			// Keep the identity of the session Envoy stored for. The row does not finish on this answer.
			if payload.OwnerStep != nil && delivery.Holder != "" {
				if err := r.ownerStepTold(ctx, row.Issue, *payload.OwnerStep, owner, delivery.Holder); err != nil {
					return err
				}
			}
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
			case noticeToIssue, noticeToAlert:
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
				return r.noReaderNoticeEnded(ctx, row, payload, store.NoReaderArchitect, noticeFallbackOutcome(how))
			default:
				return nil
			}
		},
	}
}
