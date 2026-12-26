package supervise

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

func (m *Machine) recordsWorkerEvents() bool {
	return m.deps.WorkerEvent != nil && m.claim.Issue != ""
}

type recordedSend struct {
	id        string
	session   string
	answer    sendAnswer
	confirmed bool
	refused   bool
}

type sendAnswer uint8

const (
	sendNoAnswer sendAnswer = iota
	sendAccepted
	sendUnansweredWritten
	sendFailed
)

const maxRecordedSends = 32

const maxOwedWorkerEvents = 32

const MaxOwedWorkerEventAge = 24 * time.Hour

var (
	errTooManyOwedWorkerEvents = errors.New("more worker events are owed than the machine keeps")
	errEvictedWithOwedEvents   = errors.New("the machine was evicted with the worker event still owed")
	errOwedWorkerEventAged     = errors.New("the worker event was owed longer than a machine keeps one")
)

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

func (m *Machine) promptEvent(d Delivery, send runtime.Send) workerevent.Event {
	return workerevent.Event{Kind: workerevent.Prompt, Issue: m.claim.Issue, Role: string(m.claim.Role),
		Session: m.claim.Session, Delivery: d.ID, Send: send.ID, Reason: d.promptReason(m.claim.Role)}
}

func (m *Machine) rememberSend(s recordedSend) {
	if at := m.sendAt(s.id); at >= 0 {
		m.sends = slices.Delete(m.sends, at, at+1)
	}
	m.sends = append(m.sends, s)
	if over := len(m.sends) - maxRecordedSends; over > 0 {
		m.sends = slices.Delete(m.sends, 0, over)
	}
}

func (m *Machine) sendAt(id string) int {
	return slices.IndexFunc(m.sends, func(s recordedSend) bool { return s.id == id })
}

func (m *Machine) sendAnswered(id string, err error) {
	at := m.sendAt(id)
	if at < 0 {
		return
	}
	switch {
	case err == nil:
		m.sends[at].answer = sendAccepted
	case promptUnansweredWritten(err):
		m.sends[at].answer = sendUnansweredWritten
	default:
		m.sends[at].answer = sendFailed
	}
}

func promptUnansweredWritten(err error) bool {
	return errors.Is(err, runtime.ErrPromptUnanswered) || errors.Is(err, runtime.ErrPromptWritten)
}

func (m *Machine) recordPromptResult(ctx context.Context, prompt workerevent.Event, err error) {
	result := prompt
	result.Kind, result.Reason, result.Outcome = workerevent.PromptResult, "", "sent"
	result.ID = workerevent.PromptResult + ":" + prompt.Send
	switch {
	case errors.Is(err, runtime.ErrPromptRefused):
		result.Outcome = "refused"
	case errors.Is(err, runtime.ErrPromptUnanswered):
		result.Outcome = workerevent.Timeout
	case errors.Is(err, runtime.ErrPromptWritten):
		result.Outcome = workerevent.Closed
	case err != nil:
		result.Outcome = err.Error()
	}
	if failed := m.writeWorkerEvent(ctx, result); failed != nil {
		m.mu.Lock()
		m.oweWorkerEvent(result, failed)
		m.mu.Unlock()
	}
}

const (
	owedWorkerEventLine    = "supervise: a worker event the store did not take was recorded"
	droppedWorkerEventLine = "supervise: a worker event the store did not take is dropped"
)

func workerEventAttrs(event workerevent.Event) []any {
	return []any{"kind", event.Kind, "id", event.ID, "session", event.Session, "delivery", event.Delivery, "send", event.Send}
}

type owedEvent struct {
	event   workerevent.Event
	decided bool
	at      time.Time
}

func (m *Machine) oweWorkerEvent(event workerevent.Event, err error) {
	if writeFailureOf(err) != WriteOwed {
		m.dropWorkerEvent(event, err)
		return
	}
	m.owedEvents = append(m.owedEvents, owedEvent{event: event, at: m.deps.Clock.Now()})
	if over := len(m.owedEvents) - maxOwedWorkerEvents; over > 0 {
		for _, dropped := range m.owedEvents[:over] {
			m.dropWorkerEvent(dropped.event, errTooManyOwedWorkerEvents)
		}
		m.owedEvents = slices.Delete(m.owedEvents, 0, over)
	}
}

func (m *Machine) decideOwedResult(ev Event) {
	var send string
	switch outcome := ev.(type) {
	case PromptAcked:
		send = outcome.SendID
	case PromptRefused:
		send = outcome.SendID
	default:
		return
	}
	for i := range m.owedEvents {
		if m.owedEvents[i].event.Send == send {
			m.owedEvents[i].decided = true
		}
	}
}

func (m *Machine) decidedOwedEvents() []workerevent.Event {
	var events []workerevent.Event
	for _, owed := range m.owedEvents {
		if owed.decided {
			events = append(events, owed.event)
		}
	}
	return events
}

func (m *Machine) forgetOwedEvent(event workerevent.Event) {
	m.owedEvents = slices.DeleteFunc(m.owedEvents, func(owed owedEvent) bool { return owed.event.ID == event.ID })
}

func (m *Machine) dropAgedOwedEvents() {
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

func (m *Machine) withOwedEvents(write func(context.Context) error, observe func(error)) func(context.Context) error {
	m.dropAgedOwedEvents()
	events := m.decidedOwedEvents()
	alone := func(ctx context.Context) error {
		err := write(ctx)
		observe(err)
		return err
	}
	if len(events) == 0 || m.deps.WorkerEventsWith == nil {
		return alone
	}
	return func(ctx context.Context) error {
		included := false
		var rowErr error
		err := m.deps.WorkerEventsWith(ctx, events, func(ctx context.Context) error {
			included = true
			rowErr = write(ctx)
			return rowErr
		})
		if included {
			if rowErr != nil {
				observe(rowErr)
			} else {
				observe(err)
			}
		}
		if err != nil && writeFailureOf(err) == WriteOwed {
			return err
		}
		for _, event := range events {
			m.forgetOwedEvent(event)
			if err != nil {
				m.dropWorkerEvent(event, err)
				continue
			}
			m.log.Info(owedWorkerEventLine, workerEventAttrs(event)...)
		}
		if err != nil {
			return alone(ctx)
		}
		return nil
	}
}

func (m *Machine) writeOwedWorkerEventsAlone(ctx context.Context) {
	m.dropAgedOwedEvents()
	if m.owedWrite != nil || m.unsaved || m.rereadOwed != "" || m.refusal != nil {
		return
	}
	for _, event := range m.decidedOwedEvents() {
		err := m.writeWorkerEvent(ctx, event)
		if err != nil && writeFailureOf(err) == WriteOwed {
			return
		}
		m.forgetOwedEvent(event)
		if err != nil {
			m.dropWorkerEvent(event, err)
			continue
		}
		m.log.Info(owedWorkerEventLine, workerEventAttrs(event)...)
	}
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

func (m *Machine) recordPromptConfirmed(ctx context.Context, deliveryID, sendID string) {
	if !m.recordsWorkerEvents() || sendID == "" {
		return
	}
	send := recordedSend{id: sendID, session: m.claim.Session}
	if at := m.sendAt(sendID); at >= 0 {
		send = m.sends[at]
		if send.answer != sendUnansweredWritten || send.confirmed || send.refused {
			return
		}
	}
	if send.session == "" {
		return
	}
	event := workerevent.Event{Kind: workerevent.PromptConfirmed, Issue: m.claim.Issue, Role: string(m.claim.Role),
		Session: send.session, Delivery: cmp.Or(deliveryID, runtime.SendDelivery(sendID)), Send: sendID}
	if m.writeWorkerEvent(ctx, event) == nil {
		send.confirmed = true
		m.rememberSend(send)
	}
}

func (m *Machine) recordPromptRefused(ctx context.Context, r StreamLateRefusal) {
	if !m.recordsWorkerEvents() || r.SendID == "" {
		return
	}
	send, known := recordedSend{id: r.SendID, session: m.claim.Session}, false
	if at := m.sendAt(r.SendID); at >= 0 {
		send, known = m.sends[at], true
	}
	if send.refused || (r.unawaited() && send.answer == sendFailed) || send.session == "" {
		return
	}
	event := workerevent.Event{Kind: workerevent.PromptRefused, Issue: m.claim.Issue, Role: string(m.claim.Role),
		Session: send.session, Delivery: cmp.Or(r.DeliveryID, runtime.SendDelivery(r.SendID)), Send: r.SendID,
		Reason: cmp.Or(string(r.Outcome), "unrecognised")}
	if !known {
		event.Kind, event.Reason, event.Outcome = workerevent.PromptResult, "", "refused"
	}
	if m.writeWorkerEvent(ctx, event) == nil {
		send.refused = true
		m.rememberSend(send)
	}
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
