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
	WorkerEventLaunch        = "launch"
	WorkerEventPrompt        = "prompt"
	WorkerEventPromptResult  = "prompt_result"
	WorkerEventPromptRefused = "prompt_refused"
	WorkerEventRelease       = "release"
	WorkerEventEnd           = "end"
)

// WorkerEvent is one event of the worker lane: the fields its kind carries, the rest empty.
// A prompt's three kinds name its delivery and its send (runtime.Send), and a reader pairs them by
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
// acknowledgement), and whether the lane has recorded a refusal of it.
type recordedSend struct {
	id       string
	session  string
	answered bool
	accepted bool
	refused  bool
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
func (m *Machine) sendAnswered(id string, accepted bool) {
	if at := m.sendAt(id); at >= 0 {
		m.sends[at].answered, m.sends[at].accepted = true, accepted
	}
}

// recordPromptResult records what the send of prompt answered: sent, refused, or the error.
func (m *Machine) recordPromptResult(ctx context.Context, prompt WorkerEvent, err error) {
	result := prompt
	result.Kind, result.Reason, result.Outcome = WorkerEventPromptResult, "", "sent"
	if errors.Is(err, runtime.ErrPromptRefused) {
		result.Outcome = "refused"
	} else if err != nil {
		result.Outcome = err.Error()
	}
	m.recordWorkerEvent(ctx, result)
}

// recordPromptRefused records the worker refusing a send it had accepted, under the id of the send
// the refusal names, whatever the machine then does with it: one of the pending delivery, of an
// earlier one still outstanding after a re-queue, of a send the machine forgot, or of a send an
// earlier connection made, which the shim replays from its backlog. A reader reads a send as
// delivered when its result is sent and no refusal names it, so the order of the two does not
// matter. A refusal arriving live answers the send the connection acknowledged, so it is always
// recorded. A replayed one is not when this machine saw the send it names answered with anything
// but an acknowledgement: that send was never accepted, and the refusal is the copy of the one
// answer the shim gives every send of a delivery it ran once. A replayed refusal of a send this
// machine never made, an earlier daemon's, is recorded: whether that send was accepted is that
// daemon's record. A second refusal of one send records nothing.
func (m *Machine) recordPromptRefused(ctx context.Context, r StreamLateRefusal) {
	if m.deps.WorkerEvent == nil || m.claim.Issue == "" || r.SendID == "" {
		return
	}
	send := recordedSend{id: r.SendID, session: m.claim.Session}
	if at := m.sendAt(r.SendID); at >= 0 {
		send = m.sends[at]
	}
	if send.refused || (r.Replayed && send.answered && !send.accepted) || send.session == "" {
		return
	}
	send.refused = true
	m.rememberSend(send)
	m.recordWorkerEvent(ctx, WorkerEvent{Kind: WorkerEventPromptRefused, Issue: m.claim.Issue, Role: string(m.claim.Role),
		Session: send.session, Delivery: cmp.Or(r.DeliveryID, runtime.SendDelivery(r.SendID)), Send: r.SendID,
		Reason: cmp.Or(string(r.Outcome), "unrecognised")})
}

// recordWorkerEvent queues a worker event whose loss leaves the lane short of one fact and
// changes nothing the machine does, so a failed write is logged and nothing else.
func (m *Machine) recordWorkerEvent(ctx context.Context, event WorkerEvent) {
	if err := m.writeWorkerEvent(ctx, event); err != nil {
		m.log.Error("supervise: recording a worker event", "kind", event.Kind, "session", event.Session,
			"delivery", event.Delivery, "error", err)
	}
}

// writeWorkerEvent queues event under the bound of one store call of a decision (bounded): a
// refusal's write runs under the machine's lock, and a database that stopped answering must not
// hold that lock, or a send waiting on the prompt's write, for the length of the outage.
func (m *Machine) writeWorkerEvent(ctx context.Context, event WorkerEvent) error {
	bounded, cancel := m.bounded(ctx)
	defer cancel()
	return m.deps.WorkerEvent(bounded, event)
}
