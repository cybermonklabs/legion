package daemon

import (
	"context"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/notice"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// roleNotice is one message an outbox row carries to a role of its issue, which the notice core
// decides (runNotice): a role message, a conflict notice, a phase-ended message, a hook or cap
// prompt, an update round's ask, a merge-forward message and a merge-queue removal. The core
// publishes it to the role's topic and asks Envoy to keep it for the role's next session for the
// part of Envoy's keep left (publishKept, the core's KeepFor), starts a released role, and writes
// it on its issue with one alert when the role cannot take it (a failed or retired claim, a role
// nobody holds, a suspended claim, an issue out of the workflow, a paused project, a refusal of the
// publish), at Envoy's dead letter of its copy and when no session took it by the core's bound. No
// agent carries it for the role, the controller included. No message to a role is dropped, kept by
// the row for an hour, or left unpublished because it is "not worth a wake".
type roleNotice struct {
	token       claim.Token
	role        claim.Role
	liveDecline bool
	// what names the message in the row's waits and log lines.
	what    string
	message string
	// payload is what the publish carries; nil carries the message.
	payload any
	// key is the publish's dedupe key; "" is the row's own (record.OutboxKey).
	key    string
	fields []any
	// hold is what holds a publish to the role's session at an attempt, nil holding nothing: a wait
	// leaves the publish owed for the row's next attempt, and a message whose producer's rule no
	// longer holds is held so, never published, until the core writes it on its issue at its bound
	// (no withdraw, the decision of 2026-12-18 on INFRA-3570).
	hold func(ctx context.Context) error
	// publish replaces the plain kept publish where the message's publish is a step of the role's
	// machine (an update round's ask), asking Envoy to keep it for keep; nil publishes the message
	// kept.
	publish func(ctx context.Context, role string, keep time.Duration) (deliveryAnswer, error)
	// startHold holds the start of a released role (a design gate); nil holds nothing.
	startHold func(ctx context.Context) error
	// wakeKind is the wake the core's start of a released role takes for the message: "" for the
	// outbox's own delivery wake (wakeForDelivery), pods.WakeRoleMessage for a message to the role's
	// topic whose wake is Envoy's report of a kept message, through the workflow (roleMessageWake).
	wakeKind       string
	acceptedLaunch func(notify.Delivery) uint64
	// ended records how the message left the core, once the core holds it no more; nil records
	// nothing.
	ended func(ctx context.Context, how string, launch uint64) error
}

// runRoleNotice runs one attempt of row's message to a role through the notice core.
func (r *outbox) runRoleNotice(ctx context.Context, row record.OutboxRow, m roleNotice) error {
	key := m.key
	if key == "" {
		key = record.OutboxKey(row.ID)
	}
	payload := m.payload
	if payload == nil {
		payload = m.message
	}
	fields := append([]any{"row", row.ID, "issue", row.Issue, "role", m.role, "claim", string(m.token)}, m.fields...)
	return r.runNotice(ctx, row, noticeJob{
		target:      notice.RoleTarget(string(m.token)),
		kind:        notice.Plain,
		key:         key,
		what:        m.what,
		liveDecline: m.liveDecline,
		deliver: func(ctx context.Context, role string, keep time.Duration) (deliveryAnswer, error) {
			if m.liveDecline && !runsNoticeSession(r.supervisedClaim(claim.Token(role))) {
				return deliveryAnswer{published: notify.ErrNoHolder}, nil
			}
			if m.hold != nil {
				if err := m.hold(ctx); err != nil {
					return deliveryAnswer{}, err
				}
			}
			if m.publish != nil {
				return m.publish(ctx, role, keep)
			}
			delivery, err := r.publishKeptNotice(ctx, notify.RoleTopicPrefix+role, m.message, payload, key, keep)
			return deliveryAnswer{delivery: delivery, published: err}, nil
		},
		acceptedLaunch: m.acceptedLaunch,
		taken: func(_ context.Context, _ string, delivery notify.Delivery) error {
			if delivery.Kept {
				r.log.Info("outbox message to a role kept by the listener for the role's next session", append(fields, "what", m.what)...)
			} else {
				r.log.Info("outbox message to a role stored by the listener", append(fields, "what", m.what, "holder", delivery.Holder)...)
			}
			return nil
		},
		// What the core writes on the issue and alerts of, when the role cannot take the message:
		// the message's words under the kind that names an undelivered role message.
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
