package supervise

import (
	"cmp"
	"context"
	"errors"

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
type WorkerEvent struct {
	Kind    string `json:"kind"`
	Issue   string `json:"issue"`
	Role    string `json:"role"`
	Session string `json:"session"`
	Model   string `json:"model,omitempty"`
	Release string `json:"release,omitempty"`
	Image   string `json:"image,omitempty"`
	Start   string `json:"start,omitempty"`
	Resumes string `json:"resumes,omitempty"`
	Reason  string `json:"reason,omitempty"`
	Outcome string `json:"outcome,omitempty"`
	Pod     string `json:"pod,omitempty"`
}

// sentPrompt is a prompt the worker lane recorded: its delivery id, the connection it went
// through and its event (Machine.lastPrompt).
type sentPrompt struct {
	id    string
	conn  uint64
	event WorkerEvent
}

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

// notePromptRefused records the worker refusing, after it acknowledged it, the prompt the lane
// last recorded for this machine. A reader pairs a prompt's facts by their order in the session,
// so only that prompt's refusal is recorded: a refusal of an earlier prompt, of a prompt an
// earlier daemon sent, or a replayed refusal that arrived on a connection no newer than the one
// that prompt went through, which answers an earlier send of it, records nothing. A refusal read
// while the prompt's send is in flight waits for the send's outcome (fenceOutcome), which comes
// after the send recorded the prompt's result.
func (m *Machine) notePromptRefused(ctx context.Context, r StreamLateRefusal) {
	last := m.lastPrompt
	if last.id == "" || last.id != r.DeliveryID || (r.Replayed && last.conn >= r.ConnSequence) {
		return
	}
	m.lastPrompt = sentPrompt{}
	refused := last.event
	refused.Kind, refused.Reason = WorkerEventPromptRefused, cmp.Or(string(r.Outcome), "unrecognised")
	if send := m.send; send != nil && send.id == last.id {
		send.refused = &refused
		return
	}
	m.recordWorkerEvent(ctx, refused)
}

// recordWorkerEvent queues a worker event whose loss leaves the lane short of one fact and
// changes nothing the machine does, so a failed write is logged and nothing else.
func (m *Machine) recordWorkerEvent(ctx context.Context, event WorkerEvent) {
	if err := m.deps.WorkerEvent(ctx, event); err != nil {
		m.log.Error("supervise: recording a worker event", "kind", event.Kind, "session", event.Session, "error", err)
	}
}
