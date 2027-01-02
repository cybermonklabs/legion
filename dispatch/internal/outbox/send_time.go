package outbox

import (
	"slices"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/events"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/subjectnames"
	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
)

// SendTimeMetric is the histogram of the time from an event's created_at to the moment the outbox
// reads that one of its sends reached its destination, by the destination's kind.
const SendTimeMetric = "envoy_dispatch_outbox_send_seconds"

// EventsPublishedMetric is the counter of the events whose record moved published_at from null to
// set (recordBatch): each unique Envoy message the outbox closed.
const EventsPublishedMetric = "envoy_dispatch_outbox_events_published_total"

const (
	sendOwnerTopic     = "owner_topic"
	sendSession        = "session"
	sendTaskDependency = "task_dependency"
	sendRoleForward    = "role_forward"
	sendRoleKept       = "role_kept"
	sendIntent         = "delivery_intent"
	sendOther          = metrics.Other
)

// SendTimes is SendTimeMetric's series, one for each destination kind (Deps.SendTimes). A nil one
// observes nothing.
type SendTimes struct {
	ownerTopic, session, taskDependency, roleForward, roleKept, other *metrics.HistogramSeries
}

// NewSendTimes registers SendTimeMetric on registry.
func NewSendTimes(registry *metrics.Registry) *SendTimes {
	histogram := registry.NewHistogram(SendTimeMetric,
		"The time from an event's created_at, the start of the transaction that wrote it, to the moment the outbox reads that a send of it reached a destination, by the destination's kind: owner_topic, session, task_dependency (the wake of an issue whose task depends on the event's), role_forward (a forward to a role's holder, a kept copy's handover among them), role_kept (a copy kept on a role's kept lane) or other (a destination the outbox has not classified, which is no delivery mechanism of its own). What the transaction took to commit is in it, and it is never below 0.",
		metrics.LimitBuckets)
	series := func(kind string) *metrics.HistogramSeries {
		return histogram.Series([2]string{"destination", kind})
	}
	return &SendTimes{
		ownerTopic: series(sendOwnerTopic), session: series(sendSession), taskDependency: series(sendTaskDependency),
		roleForward: series(sendRoleForward), roleKept: series(sendRoleKept), other: series(sendOther),
	}
}

func (s *SendTimes) series(kind string) *metrics.HistogramSeries {
	switch kind {
	case sendOwnerTopic:
		return s.ownerTopic
	case sendSession:
		return s.session
	case sendTaskDependency:
		return s.taskDependency
	case sendRoleForward:
		return s.roleForward
	case sendRoleKept:
		return s.roleKept
	default:
		return s.other
	}
}

func plainSendKind(subject string) string {
	switch key := destinationKey(subject); {
	case key == ownerTopicKey:
		return sendOwnerTopic
	case strings.HasPrefix(key, dispatchTopicPrefix):
		return sendTaskDependency
	}
	if _, ok := subjectnames.AgentSession(subject); ok {
		return sendSession
	}
	return sendOther
}

func (d Deps) observeSend(kind string, created, read time.Time) {
	if d.SendTimes == nil {
		return
	}
	d.SendTimes.series(kind).Observe(max(read.Sub(created), 0).Seconds())
}

func (s *chainSend) acknowledgedAt(window bus.Sender) time.Time {
	answer := s.busAnswer
	if s.dest.forward != nil {
		answer = s.dest.forward.busAnswer
	}
	if answer == nil {
		return s.relayedAt
	}
	return window.AcknowledgedAt(answer)
}

func (e *batchEvent) acknowledgedAt(window bus.Sender) (last time.Time, known bool) {
	for _, send := range e.sends {
		if send.state != reached || send.dest.intent == nil && !send.sent() {
			continue
		}
		at := send.acknowledgedAt(window)
		if at.IsZero() {
			return time.Time{}, false
		}
		if at.After(last) {
			last = at
		}
	}
	return last, !last.IsZero()
}

func (d Deps) observePublished(settled []*batchEvent, closed closedEvents, window bus.Sender) {
	for _, event := range settled {
		if !slices.Contains(closed.ids, event.event.ID) {
			continue
		}
		at, known := event.acknowledgedAt(window)
		if !known || slices.Contains(closed.unaccountedIntent, event.event.ID) {
			d.Broker.Delivery().Untimed(events.DeliveredBus, events.UntimedNoBusAnswer)
			continue
		}
		d.Broker.Delivery().Delivered(events.DeliveredBus, committedEventID(event.event), event.event.CreatedAt, time.Time{}, at)
	}
}

func committedEventID(event model.Event) int64 {
	if event.Type != model.ControllerFeedEventType {
		return event.ID
	}
	feed, err := model.ControllerFeed.Payload(event)
	if err != nil || feed.Write.EventID == 0 {
		return event.ID
	}
	return feed.Write.EventID
}

func eventCreatedAt(item contracts.Envelope) time.Time { return time.UnixMilli(item.IssuedAt) }
