package supervise

import (
	"cmp"
	"context"
	"errors"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// The kinds of a worker event (legionWorkerMessage in packages/contracts).
const (
	WorkerEventLaunch          = "launch"
	WorkerEventPrompt          = "prompt"
	WorkerEventPromptResult    = "prompt_result"
	WorkerEventPromptConfirmed = "prompt_confirmed"
	WorkerEventPromptRefused   = "prompt_refused"
	WorkerEventRelease         = "release"
	WorkerEventEnd             = "end"
)

// WorkerEventTimeout is the outcome of a send whose wait ran out with no answer
// (runtime.ErrPromptUnanswered): the frame was written and the worker may still run it, so the
// send reads as unknown until a prompt_confirmed or a prompt_refused names it.
const WorkerEventTimeout = "timeout"

// WorkerEvent is one event of the worker lane: the fields its kind carries, the rest empty.
// A prompt's four kinds name its delivery and its send (runtime.Send), and a reader pairs them by
// the send: one delivery can be sent more than once.
type WorkerEvent struct {
	Kind     string `json:"kind"`
	Issue    string `json:"issue"`
	Role     string `json:"role"`
	Session  string `json:"session"`
	Delivery string `json:"delivery,omitempty"`
	Send     string `json:"send,omitempty"`
	Model    string `json:"model,omitempty"`
	Release  string `json:"release,omitempty"`
	Image    string `json:"image,omitempty"`
	Start    string `json:"start,omitempty"`
	Resumes  string `json:"resumes,omitempty"`
	Reason   string `json:"reason,omitempty"`
	Outcome  string `json:"outcome,omitempty"`
	Pod      string `json:"pod,omitempty"`
}

// recordedSend is a send the worker lane recorded a prompt of (Machine.sends): the session it went
// to, what Conn.Prompt answered it (answered, and accepted when that answer was an
// acknowledgement), whether its wait ran out with no answer (timedOut), and whether the lane has
// recorded a confirmation or a refusal of it.
type recordedSend struct {
	id        string
	session   string
	answered  bool
	accepted  bool
	timedOut  bool
	confirmed bool
	refused   bool
}

// maxRecordedSends bounds Machine.sends. A late refusal names a send still outstanding, one of the
// last few the claim made; a refusal of an older one names the claim's session.
const maxRecordedSends = 32

// promptReason is why the daemon sends this task to role. A start the outbox queued names its
// wake (the daemon's wakeReason), and the operator's task names itself; every other task names
// what the delivery holds, and a start that holds none of it is the role's start, the tree's start
// of its architect among them.
func (d Delivery) promptReason(role claim.Role) string {
	reason := string(role) + " start"
	switch {
	case d.Reason != "":
		reason = d.Reason
	case d.Relaunch():
		reason = "relaunch after process end"
	case d.RetroWake():
		reason = "retro finding"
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

// promptEvent is the worker lane's prompt of send, which the machine remembers with the session it
// goes to (recordPromptRefused).
func (m *Machine) promptEvent(d Delivery, send runtime.Send) WorkerEvent {
	m.rememberSend(recordedSend{id: send.ID, session: m.claim.Session})
	return WorkerEvent{Kind: WorkerEventPrompt, Issue: m.claim.Issue, Role: string(m.claim.Role),
		Session: m.claim.Session, Delivery: d.ID, Send: send.ID, Reason: d.promptReason(m.claim.Role)}
}

// rememberSend keeps s as the newest of Machine.sends.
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

// sendAnswered records what Conn.Prompt answered send id: an acknowledgement, which accepted it,
// or anything else. The machine's lock must be held.
func (m *Machine) sendAnswered(id string, accepted bool, timedOut bool) {
	if at := m.sendAt(id); at >= 0 {
		m.sends[at].answered, m.sends[at].accepted, m.sends[at].timedOut = true, accepted, timedOut
	}
}

// promptTimedOut is whether err is a send's wait running out with no answer: its frame was
// written, so the worker may run it yet (runtime.ErrPromptUnanswered).
func promptTimedOut(err error) bool {
	return errors.Is(err, runtime.ErrPromptUnanswered)
}

// recordPromptResult records what the send of prompt answered: sent, refused, timeout, or the
// error.
func (m *Machine) recordPromptResult(ctx context.Context, prompt WorkerEvent, err error) {
	result := prompt
	result.Kind, result.Reason, result.Outcome = WorkerEventPromptResult, "", "sent"
	switch {
	case errors.Is(err, runtime.ErrPromptRefused):
		result.Outcome = "refused"
	case promptTimedOut(err):
		result.Outcome = WorkerEventTimeout
	case err != nil:
		result.Outcome = err.Error()
	}
	m.recordWorkerEvent(ctx, result)
}

// recordPromptConfirmed records that the daemon learned from a worker's result whose agent ran a
// turn (StreamPromptResult.AgentInvoked) that the send the result names was taken: handle calls it
// first for every such result, whatever the decision then makes of it. It names the send the
// result's request id names, never a guess from the delivery: the shim forwards one send of a
// delivery and holds every later one while the first is unanswered, so the send that ran need not
// be the newest. A send this machine recorded is confirmed only where its wait ran out and the lane
// holds no confirmation or refusal of it; one this machine holds no record of (an earlier daemon's,
// or one older than maxRecordedSends) is confirmed as it is named: this machine cannot tell what
// result the lane holds for it, and a confirmation of a send whose result was sent changes no reading.
func (m *Machine) recordPromptConfirmed(ctx context.Context, deliveryID, sendID string) {
	if m.deps.WorkerEvent == nil || m.claim.Issue == "" || sendID == "" {
		return
	}
	send := recordedSend{id: sendID, session: m.claim.Session}
	if at := m.sendAt(sendID); at >= 0 {
		send = m.sends[at]
		if !send.timedOut || send.confirmed || send.refused {
			return
		}
	}
	if send.session == "" {
		return
	}
	event := WorkerEvent{Kind: WorkerEventPromptConfirmed, Issue: m.claim.Issue, Role: string(m.claim.Role),
		Session: send.session, Delivery: cmp.Or(deliveryID, runtime.SendDelivery(sendID)), Send: sendID}
	if m.recordWorkerEvent(ctx, event) {
		send.confirmed = true
		m.rememberSend(send)
	}
}

// recordPromptRefused records the worker refusing a send, under the id of the send the refusal
// names, whatever the machine then does with it: one of the pending delivery, of an earlier one
// still outstanding after a re-queue, of a send the machine forgot, or of a send an earlier
// connection made, which the shim replays from its backlog.
//
// A send this machine made and the worker acknowledged is refused after it accepted it, which is
// prompt_refused, and so is a send whose wait ran out, which no answer reached: the refusal is its
// answer, the shim's replay of it included. A replayed refusal of a send this machine saw answered
// with anything else records nothing: that send was never accepted, and the refusal is the copy of
// the one answer the shim fans out to every send of a delivery it held. A refusal of a send this
// machine never made, an earlier daemon's whose prompt that daemon recorded on this lane, is that
// send's result, `refused`: this machine never saw it accepted, so it cannot say the worker took it
// first. A second refusal of one send records nothing, and the send is marked refused only once
// its write lands, so a write the store refused is made again by the next refusal of it.
func (m *Machine) recordPromptRefused(ctx context.Context, r StreamLateRefusal) {
	if m.deps.WorkerEvent == nil || m.claim.Issue == "" || r.SendID == "" {
		return
	}
	send, known := recordedSend{id: r.SendID, session: m.claim.Session}, false
	if at := m.sendAt(r.SendID); at >= 0 {
		send, known = m.sends[at], true
	}
	if send.refused || (r.Replayed && send.answered && !send.accepted && !send.timedOut) || send.session == "" {
		return
	}
	event := WorkerEvent{Kind: WorkerEventPromptRefused, Issue: m.claim.Issue, Role: string(m.claim.Role),
		Session: send.session, Delivery: cmp.Or(r.DeliveryID, runtime.SendDelivery(r.SendID)), Send: r.SendID,
		Reason: cmp.Or(string(r.Outcome), "unrecognised")}
	if !known {
		event.Kind, event.Reason, event.Outcome = WorkerEventPromptResult, "", "refused"
	}
	if m.recordWorkerEvent(ctx, event) {
		send.refused = true
		m.rememberSend(send)
	}
}

// recordWorkerEvent queues a worker event whose loss leaves the lane short of one fact and
// changes nothing the machine does, so a failed write is logged and nothing else. It reports
// whether the write landed, so a caller marks a fact recorded only then.
func (m *Machine) recordWorkerEvent(ctx context.Context, event WorkerEvent) bool {
	if err := m.writeWorkerEvent(ctx, event); err != nil {
		m.log.Error("supervise: recording a worker event", "kind", event.Kind, "session", event.Session,
			"delivery", event.Delivery, "error", err)
		return false
	}
	return true
}

// writeWorkerEvent queues event under the bound of one store call of a decision (bounded): a
// refusal's write runs under the machine's lock, and a database that stopped answering must not
// hold that lock, or a send waiting on the prompt's write, for the length of the outage.
func (m *Machine) writeWorkerEvent(ctx context.Context, event WorkerEvent) error {
	bounded, cancel := m.bounded(ctx)
	defer cancel()
	return m.deps.WorkerEvent(bounded, event)
}
