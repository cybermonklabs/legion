package supervise

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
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

// The outcomes of a prompt_result whose send was written and left unanswered: timeout from
// runtime.ErrPromptUnanswered, closed from runtime.ErrPromptWritten. Both read unknown until a
// prompt_confirmed or a refusal names the send: a prompt_refused, or the prompt_result refused that
// a daemon records for a send it holds no record of (recordPromptRefused).
const (
	WorkerEventTimeout = "timeout"
	WorkerEventClosed  = "closed"
)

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

// recordedSend is what this machine knows of one send, one it made or an earlier daemon's that a
// refusal or a confirmation named: its id and the session it went to, whether Conn.Prompt answered
// it at all and whether that answer accepted it, whether it was left written and unanswered, and
// whether the lane already holds a confirmation or a refusal of it.
type recordedSend struct {
	id                string
	session           string
	answered          bool
	accepted          bool
	unansweredWritten bool
	confirmed         bool
	refused           bool
}

// maxRecordedSends bounds Machine.sends. A late refusal names a send still outstanding, one of the
// last few the claim made; a refusal of an older one names the claim's session.
const maxRecordedSends = 32

// promptReason is why the daemon sends this task to role. A start a wake queued names its wake
// (the daemon's wakeReason), and the operator's task names itself; every other task names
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

// promptEvent is the worker lane's prompt of send, for a send that records its prompt on the lane
// (startSend's recordsPrompt). It remembers the send with the session it goes to (Machine.sends)
// before the lane is asked to record the prompt, for a later confirmation or refusal of it
// (recordPromptConfirmed, recordPromptRefused).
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
func (m *Machine) sendAnswered(id string, accepted bool, unansweredWritten bool) {
	if at := m.sendAt(id); at >= 0 {
		m.sends[at].answered, m.sends[at].accepted, m.sends[at].unansweredWritten = true, accepted, unansweredWritten
	}
}

// promptUnansweredWritten means the worker may still run the written frame.
func promptUnansweredWritten(err error) bool {
	return errors.Is(err, runtime.ErrPromptUnanswered) || errors.Is(err, runtime.ErrPromptWritten)
}

// recordPromptResult records what the send answered.
func (m *Machine) recordPromptResult(ctx context.Context, prompt WorkerEvent, err error) {
	result := prompt
	result.Kind, result.Reason, result.Outcome = WorkerEventPromptResult, "", "sent"
	switch {
	case errors.Is(err, runtime.ErrPromptRefused):
		result.Outcome = "refused"
	case errors.Is(err, runtime.ErrPromptUnanswered):
		result.Outcome = WorkerEventTimeout
	case errors.Is(err, runtime.ErrPromptWritten):
		result.Outcome = WorkerEventClosed
	case err != nil:
		result.Outcome = err.Error()
	}
	// A result the lane could not record leaves it short of that fact and changes nothing the
	// machine does; writeWorkerEvent logs the failure.
	_ = m.writeWorkerEvent(ctx, result)
}

// recordPromptConfirmed records that the daemon learned from a worker's result whose agent ran a
// turn (StreamPromptResult.AgentInvoked) that the send the result names was taken: handle calls it
// first for every such result, whatever the decision then makes of it. It names the send the
// result's request id names, never a guess from the delivery: the shim forwards one send of a
// delivery and holds every later one while the first is unanswered, so the send that ran need not
// be the newest. A recorded send is confirmed only when written but unanswered and not yet
// confirmed or refused; one this machine holds no record of (an earlier daemon's,
// or one older than maxRecordedSends) is confirmed as it is named: this machine cannot tell what
// result the lane holds for it, and a confirmation of a send whose result was sent changes no reading.
func (m *Machine) recordPromptConfirmed(ctx context.Context, deliveryID, sendID string) {
	if m.deps.WorkerEvent == nil || m.claim.Issue == "" || sendID == "" {
		return
	}
	send := recordedSend{id: sendID, session: m.claim.Session}
	if at := m.sendAt(sendID); at >= 0 {
		send = m.sends[at]
		if !send.unansweredWritten || send.confirmed || send.refused {
			return
		}
	}
	if send.session == "" {
		return
	}
	event := WorkerEvent{Kind: WorkerEventPromptConfirmed, Issue: m.claim.Issue, Role: string(m.claim.Role),
		Session: send.session, Delivery: cmp.Or(deliveryID, runtime.SendDelivery(sendID)), Send: sendID}
	// A confirmation the lane could not record leaves it short of that fact and changes nothing the
	// machine does; writeWorkerEvent logs the failure, and the send is marked confirmed only once
	// the write lands, so the next result that names it records it again.
	if m.writeWorkerEvent(ctx, event) == nil {
		send.confirmed = true
		m.rememberSend(send)
	}
}

// recordPromptRefused records the worker refusing a send, under the id of the send the refusal
// names, whatever the machine then does with it: one of the pending delivery, of an earlier one
// still outstanding after a re-queue, of a send the machine forgot, of a send an earlier
// connection made, which the shim replays from its backlog, or of a send whose wait ran out, which
// the connection that sent it passes on after that wait ended (StreamLateRefusal.Unawaited).
//
// A send this machine remembers (Machine.sends) and the worker acknowledged is refused after
// acceptance. A refusal of a written but unanswered send, including an unawaited one, also names
// that send. An unawaited refusal of a send answered otherwise records nothing: it may be the
// answer fanned out to a send the shim held.
// A refusal of a send this machine holds no record of (an earlier daemon's, or one older than
// maxRecordedSends) is recorded as that send's result, `refused`: this machine has no record of it
// being accepted, so it cannot say the worker took it first. A second refusal of one send records
// nothing, and the send is marked refused only once its write lands, so a write the store refused
// is made again by the next refusal of it.
func (m *Machine) recordPromptRefused(ctx context.Context, r StreamLateRefusal) {
	if m.deps.WorkerEvent == nil || m.claim.Issue == "" || r.SendID == "" {
		return
	}
	send, known := recordedSend{id: r.SendID, session: m.claim.Session}, false
	if at := m.sendAt(r.SendID); at >= 0 {
		send, known = m.sends[at], true
	}
	if send.refused || (r.Unawaited && send.answered && !send.accepted && !send.unansweredWritten) || send.session == "" {
		return
	}
	event := WorkerEvent{Kind: WorkerEventPromptRefused, Issue: m.claim.Issue, Role: string(m.claim.Role),
		Session: send.session, Delivery: cmp.Or(r.DeliveryID, runtime.SendDelivery(r.SendID)), Send: r.SendID,
		Reason: cmp.Or(string(r.Outcome), "unrecognised")}
	if !known {
		event.Kind, event.Reason, event.Outcome = WorkerEventPromptResult, "", "refused"
	}
	// A refusal the lane could not record leaves it short of that fact and changes nothing the
	// machine does; writeWorkerEvent logs the failure.
	if m.writeWorkerEvent(ctx, event) == nil {
		send.refused = true
		m.rememberSend(send)
	}
}

// workerEventWriteLine is the message a worker event whose write failed is logged under
// (writeWorkerEvent).
const workerEventWriteLine = "supervise: recording a worker event"

// writeWorkerEvent queues event under the bound of one store call of a decision (bounded): a
// refusal's write runs under the machine's lock, and a database that stopped answering must not
// hold that lock, or a send waiting on the prompt's write, for the length of the outage. A write
// that fails is logged here, whatever its caller then makes of the failure: a send whose prompt
// the lane could not record can end as an answer of its task, or be dropped at the fence, and
// neither logs the store's error.
//
// The line is at Error, but at Info for a write the daemon's own stop cut short (cutByStop,
// logStoreFailure).
func (m *Machine) writeWorkerEvent(ctx context.Context, event WorkerEvent) error {
	bounded, cancel := m.bounded(ctx)
	defer cancel()
	err := m.deps.WorkerEvent(bounded, event)
	if err != nil {
		m.logStoreFailure(ctx, err, slog.LevelError, storeFailureLines{workerEventWriteLine, workerEventWriteLine},
			"kind", event.Kind, "session", event.Session, "delivery", event.Delivery, "send", event.Send)
	}
	return err
}
