package api

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/metrics"
)

type heldWait struct {
	recipient mentionCopyRecipient
	by        model.MentionCopyHolder
}

func (m *mentionSender) warnHeld(send mentionSend, wait heldWait, now time.Time) {
	m.log().Warn("dispatch: a comment mention's send waits behind an earlier event of its owner",
		"owner", send.owner(), "comment", send.comment.ID, "target", send.mention.Target,
		"session", wait.recipient.session, "kept_role", wait.recipient.keptRole,
		"event_id", wait.by.EventID, "publish_error", deref(wait.by.PublishError),
		"held_for", now.Sub(send.heldSince).Round(time.Second))
}

func (m *mentionSender) reportLate(lane laneKey, item mentionSend) {
	now := m.sendClock().Now()
	if item.heldSince.IsZero() || item.warned || now.Sub(item.heldSince) < m.heldWarnAfter {
		return
	}
	m.mu.Lock()
	wait := m.reportedWaitLocked(lane, item)
	m.mu.Unlock()
	m.warnHeld(item, wait, now)
}

func (m *mentionSender) reportedWaitLocked(lane laneKey, item mentionSend) heldWait {
	if wait, ok := m.waits[lane]; ok {
		return wait
	}
	return heldWait{recipient: item.heldFor, by: item.heldBy}
}

func (m *mentionSender) heldSamples(now time.Time) (count int64, oldest time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for lane := range m.waits {
		for _, send := range m.lanes[lane] {
			count++
			oldest = max(oldest, now.Sub(send.heldSince))
		}
	}
	return count, oldest
}

func (s *server) registerHeldGauges(registry *metrics.Registry) {
	if registry == nil {
		return
	}
	sender := s.mentions
	registry.NewGaugeFunc("envoy_dispatch_mention_sends_held",
		"Comment mention sends that wait behind an earlier event of their owner the outbox still owes a send their recipient may take",
		func() int64 { count, _ := sender.heldSamples(sender.sendClock().Now()); return count })
	registry.NewGaugeFunc("envoy_dispatch_mention_send_held_oldest_seconds",
		"How long the oldest comment mention send has waited behind an earlier event of its owner, in whole seconds",
		func() int64 {
			_, oldest := sender.heldSamples(sender.sendClock().Now())
			return int64(oldest / time.Second)
		})
}
