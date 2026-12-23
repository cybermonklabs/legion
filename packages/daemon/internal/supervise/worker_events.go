package supervise

import (
	"context"
	"log/slog"
	"strconv"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

// recordsWorkerEvents is whether this machine records worker events for its claim: worker events
// are on (Deps.WorkerEvent) and the claim has an issue, which the project controller's has not.
func (m *Machine) recordsWorkerEvents() bool {
	return m.deps.WorkerEvent != nil && m.claim.Issue != ""
}

// promptReason is why the daemon sends this task to role. A start a wake queued names its wake
// (the daemon's wakeReason), and the operator's task names itself; a start queued when a worker's
// declared wait came due names that wait (workflow's waitDue, Delivery.WaitID); every other task
// names what the delivery holds, and a start that holds none of it is the role's start, the tree's
// start of its architect among them.
func (d Delivery) promptReason(role claim.Role) string {
	reason := string(role) + " start"
	switch {
	case d.Reason != "":
		reason = d.Reason
	case d.Relaunch():
		reason = "relaunch after process end"
	case d.RetroWake():
		reason = "retro finding"
	case d.WaitID != "":
		reason = "wait due: " + d.WaitID
	case d.NewsOnly:
		reason = "approved design news"
	case len(d.Resume) > 0:
		reason = "answer to a person's decision"
	case d.CheckLook.Look > 0:
		reason = "production check"
	case d.RetroRun != 0:
		reason = "retro"
	case d.Phase != "":
		reason = string(d.Phase) + " phase task"
	}
	switch {
	case d.ProviderErrorRetries > 0:
		return "provider-error retry of " + reason
	case d.Interrupted:
		return "interrupted " + reason
	case d.Prompted:
		return "retry of " + reason
	}
	return reason
}

// taskWorkerEvent names one logical Envoy copy in the worker lane. A retry of the same
// publication key to the same session can only produce the same card, even after a lost reply.
func (m *Machine) taskWorkerEvent(delivery, key string) workerevent.Event {
	session := m.claim.Session
	return workerevent.Event{Issue: m.claim.Issue, Role: string(m.claim.Role), Session: session,
		Delivery: delivery, Send: "envoy:" + strconv.Itoa(len(session)) + ":" + session + key}
}

func (m *Machine) recordTaskPublishTimeout(ctx context.Context, intent workerevent.Event) {
	intent.Kind, intent.Reason, intent.Outcome = workerevent.PromptResult, "", workerevent.Timeout
	_ = m.writeWorkerEvent(ctx, intent)
}

// A listener receipt says only where Envoy stored the copy. The matching card is the
// worker's evidence of delivery. Keep the wire kind so the event store can pair it with
// the intent, including an intent written by the daemon before a restart.
func (m *Machine) recordTaskTaken(ctx context.Context, p *Delivery, eventID string) {
	if !m.recordsWorkerEvents() || m.claim.Session == "" {
		return
	}
	key := taskKey(*p)
	if eventID == p.EarlierEventID && p.EarlierPublishKey != "" {
		key = p.EarlierPublishKey
	}
	event := m.taskWorkerEvent(p.ID, key)
	event.Kind = workerevent.PromptConfirmed
	_ = m.writeWorkerEvent(ctx, event)
}

// workerEventWriteLine is the message a worker event whose write failed is logged under
// (writeWorkerEvent).
const workerEventWriteLine = "supervise: recording a worker event"

// writeWorkerEvent queues event under the bound of one store call of a decision. A
// stalled store must not hold the machine or the publish attempt for the outage.
// A failed fact write is logged whether or not its caller can act on the error.
//
// The line is at Error, but at Info for a write the daemon's own stop cut short (cutByStop,
// logStoreFailure).
func (m *Machine) writeWorkerEvent(ctx context.Context, event workerevent.Event) error {
	return m.writeWorkerLane(ctx, event, func(ctx context.Context) error { return m.deps.WorkerEvent(ctx, event) })
}

// writePromptEvent records the intent. For a phase assignment the daemon includes
// the exact task text's send_back digest in the same write.
func (m *Machine) writePromptEvent(ctx context.Context, event workerevent.Event, delivery Delivery, text string) error {
	if m.deps.WorkerPrompt == nil || !delivery.PhaseAssignment {
		return m.writeWorkerEvent(ctx, event)
	}
	return m.writeWorkerLane(ctx, event, func(ctx context.Context) error { return m.deps.WorkerPrompt(ctx, event, delivery, text) })
}

func (m *Machine) writeWorkerLane(ctx context.Context, event workerevent.Event, write func(context.Context) error) error {
	bounded, cancel := m.bounded(ctx)
	defer cancel()
	err := write(bounded)
	if err != nil {
		m.logStoreFailure(ctx, err, slog.LevelError, storeFailureLines{workerEventWriteLine, workerEventWriteLine},
			"kind", event.Kind, "session", event.Session, "delivery", event.Delivery, "send", event.Send)
	}
	return err
}
