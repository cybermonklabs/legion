package supervise

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

func (m *Machine) recordsWorkerEvents() bool {
	return m.deps.WorkerEvent != nil && m.claim.Issue != ""
}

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

func (m *Machine) taskWorkerEvent(delivery, key string) workerevent.Event {
	session := m.claim.Session
	return workerevent.Event{Issue: m.claim.Issue, Role: string(m.claim.Role), Session: session,
		Delivery: delivery, Send: "envoy:" + strconv.Itoa(len(session)) + ":" + session + key}
}

func (m *Machine) recordTaskPublishTimeout(ctx context.Context, intent workerevent.Event) *owedEvent {
	intent.Kind, intent.Reason, intent.Outcome = workerevent.PromptResult, "", workerevent.Timeout
	intent.ID = workerevent.PromptResult + ":" + intent.Send
	if err := m.writeWorkerEvent(ctx, intent); err != nil {
		if writeFailureOf(err) == WriteOwed {
			return &owedEvent{event: intent, at: m.deps.Clock.Now()}
		}
		m.dropWorkerEvent(intent, err)
	}
	return nil
}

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

const (
	maxOwedWorkerEvents    = 32
	MaxOwedWorkerEventAge  = 24 * time.Hour
	owedWorkerEventLine    = "supervise: a worker event the store did not take was recorded"
	droppedWorkerEventLine = "supervise: a worker event the store did not take is dropped"
)

var (
	errTooManyOwedWorkerEvents = errors.New("more worker events are owed than the machine keeps")
	errEvictedWithOwedEvents   = errors.New("the machine was evicted with the worker event still owed")
	errOwedWorkerEventAged     = errors.New("the worker event was owed longer than a machine keeps one")
)

func workerEventAttrs(event workerevent.Event) []any {
	return []any{"kind", event.Kind, "id", event.ID, "session", event.Session, "delivery", event.Delivery, "send", event.Send}
}

type owedEvent struct {
	event workerevent.Event
	at    time.Time
}

func (m *Machine) oweWorkerEvent(result owedEvent) {
	m.dropAgedOwedEvents()
	if slices.ContainsFunc(m.owedEvents, func(owed owedEvent) bool { return owed.event.ID == result.event.ID }) {
		return
	}
	m.owedEvents = append(m.owedEvents, result)
	if over := len(m.owedEvents) - maxOwedWorkerEvents; over > 0 {
		for _, dropped := range m.owedEvents[:over] {
			m.dropWorkerEvent(dropped.event, errTooManyOwedWorkerEvents)
		}
		m.owedEvents = slices.Delete(m.owedEvents, 0, over)
	}
}

func (m *Machine) dropAgedOwedEvents() {
	if len(m.owedEvents) == 0 {
		return
	}
	now := m.deps.Clock.Now()
	m.owedEvents = slices.DeleteFunc(m.owedEvents, func(owed owedEvent) bool {
		if now.Sub(owed.at) < MaxOwedWorkerEventAge {
			return false
		}
		m.dropWorkerEvent(owed.event, errOwedWorkerEventAged)
		return true
	})
}

func (m *Machine) WriteOwedWorkerEvents(ctx context.Context) {
	if !m.mu.TryLock() {
		return
	}
	defer m.unlock()
	m.section = "WriteOwedWorkerEvents"
	if m.evicted.Load() {
		return
	}
	m.writeOwedWorkerEventsAlone(ctx)
}

func (m *Machine) withOwedEvents(write func(context.Context) error) func(context.Context) error {
	if len(m.owedEvents) == 0 || m.deps.WorkerEventsWith == nil {
		return write
	}
	return func(ctx context.Context) error {
		m.dropAgedOwedEvents()
		if len(m.owedEvents) == 0 {
			return write(ctx)
		}
		events := make([]workerevent.Event, len(m.owedEvents))
		for i, owed := range m.owedEvents {
			events[i] = owed.event
		}
		var writeErr error
		err := m.deps.WorkerEventsWith(ctx, events, func(ctx context.Context) error {
			writeErr = write(ctx)
			return writeErr
		})
		if writeErr != nil || writeFailureOf(err) == WriteOwed {
			return err
		}
		for _, event := range events {
			m.reportOwedWorkerEvent(event, err)
		}
		clear(m.owedEvents)
		m.owedEvents = m.owedEvents[:0]
		if err != nil {
			return write(ctx)
		}
		return nil
	}
}

func (m *Machine) writeOwedWorkerEventsAlone(ctx context.Context) {
	m.dropAgedOwedEvents()
	if m.owedWrite != nil || m.unsaved || m.rereadOwed != "" || m.refusal != nil {
		return
	}
	settled := 0
	for _, owed := range m.owedEvents {
		err := m.writeWorkerEvent(ctx, owed.event)
		if writeFailureOf(err) == WriteOwed {
			break
		}
		m.reportOwedWorkerEvent(owed.event, err)
		settled++
	}
	if settled > 0 {
		m.owedEvents = slices.Delete(m.owedEvents, 0, settled)
	}
}

func (m *Machine) reportOwedWorkerEvent(event workerevent.Event, err error) {
	if err != nil {
		m.dropWorkerEvent(event, err)
		return
	}
	m.log.Info(owedWorkerEventLine, workerEventAttrs(event)...)
}

func (m *Machine) dropOwedWorkerEvents(err error) {
	for _, owed := range m.owedEvents {
		m.dropWorkerEvent(owed.event, err)
	}
	m.owedEvents = nil
}

func (m *Machine) dropWorkerEvent(event workerevent.Event, err error) {
	m.log.Error(droppedWorkerEventLine, append(workerEventAttrs(event), "error", err)...)
}

const workerEventWriteLine = "supervise: recording a worker event"

func (m *Machine) writeWorkerEvent(ctx context.Context, event workerevent.Event) error {
	return m.writeWorkerLane(ctx, event, func(ctx context.Context) error { return m.deps.WorkerEvent(ctx, event) })
}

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
		m.logStoreFailure(ctx, err, slog.LevelError, storeFailureLines{workerEventWriteLine, workerEventWriteLine}, workerEventAttrs(event)...)
	}
	return err
}
