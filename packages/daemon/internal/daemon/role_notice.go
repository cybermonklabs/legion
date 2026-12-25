package daemon

import (
	"context"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/notice"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type roleNotice struct {
	token          claim.Token
	role           claim.Role
	liveOnly       bool
	deadline       time.Time
	what           string
	message        string
	key            string
	fields         []any
	hold           func(ctx context.Context) error
	publish        func(ctx context.Context, role, key string, keep time.Duration) (deliveryAnswer, error)
	startHold      func(ctx context.Context) error
	wakeKind       string
	acceptedLaunch func(notify.Delivery) (uint64, string)
	ended          func(ctx context.Context, how string, launch uint64) error
}

func (r *outbox) runRoleNotice(ctx context.Context, row record.OutboxRow, m roleNotice) error {
	fields := append([]any{"row", row.ID, "issue", row.Issue, "role", m.role, "claim", string(m.token)}, m.fields...)
	return r.runNotice(ctx, row, noticeJob{
		target:   notice.RoleTarget(string(m.token)),
		kind:     notice.Plain,
		key:      m.key,
		what:     m.what,
		liveOnly: m.liveOnly,
		deadline: m.deadline,
		deliver: func(ctx context.Context, role, key string, keep time.Duration) (deliveryAnswer, error) {
			if m.liveOnly && !runsNoticeSession(r.supervisedClaim(claim.Token(role))) {
				return deliveryAnswer{published: notify.ErrNoHolder}, nil
			}
			if m.hold != nil {
				if err := m.hold(ctx); err != nil {
					return deliveryAnswer{}, err
				}
			}
			if m.publish != nil {
				return m.publish(ctx, role, key, keep)
			}
			delivery, err := r.publishKeptNotice(ctx, row, notify.RoleTopicPrefix+role, m.message, m.message, key, keep, m.role)
			return deliveryAnswer{delivery: delivery, published: err}, nil
		},
		acceptedLaunch: m.acceptedLaunch,
		stored: func(_ context.Context, _ string, delivery notify.Delivery) error {
			if delivery.Kept {
				r.log.Info("outbox message to a role kept by the listener for the role's next session", append(fields, "what", m.what)...)
			} else {
				r.log.Info("outbox message to a role stored by the listener", append(fields, "what", m.what, "holder", delivery.Holder)...)
			}
			return nil
		},
		escalation: record.Notice{Kind: record.RoleMessageUndeliveredNotice, Role: m.role, Claim: m.token, Reason: m.message},
		ended: func(ctx context.Context, how string, launch uint64) error {
			if how == noticeToIssue {
				r.log.Info("outbox message to a role written on its issue: the role could not take it, or no session of it took it by the core's bound",
					append(fields, "what", m.what)...)
			}
			if m.ended != nil {
				return m.ended(ctx, how, launch)
			}
			return nil
		},
		startHold: m.startHold,
		wakeMark:  row.HeldByPause,
		wakeKind:  m.wakeKind,
	})
}
