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
// A prompt's three kinds name its delivery, which is how a reader pairs them.
type WorkerEvent struct {
	Kind     string `json:"kind"`
	Issue    string `json:"issue"`
	Role     string `json:"role"`
	Session  string `json:"session"`
	Delivery string `json:"delivery,omitempty"`
	Model    string `json:"model,omitempty"`
	Release  string `json:"release,omitempty"`
	Image    string `json:"image,omitempty"`
	Start    string `json:"start,omitempty"`
	Resumes  string `json:"resumes,omitempty"`
	Reason   string `json:"reason,omitempty"`
	Outcome  string `json:"outcome,omitempty"`
	Pod      string `json:"pod,omitempty"`
}

// recordedPrompt is a delivery the worker lane recorded a prompt of (Machine.prompts): the session
// the prompt went to, and whether the lane has recorded a refusal of it.
type recordedPrompt struct {
	delivery string
	session  string
	refused  bool
}

// maxRecordedPrompts bounds Machine.prompts. A late refusal names a prompt still outstanding, one
// of the last few the claim sent; a refusal of an older one names the claim's session.
const maxRecordedPrompts = 32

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

// promptEvent is the worker lane's prompt of delivery d, which the machine remembers with the
// session it goes to so that a later refusal of it names that session (recordPromptRefused).
func (m *Machine) promptEvent(d Delivery) WorkerEvent {
	m.rememberPrompt(recordedPrompt{delivery: d.ID, session: m.claim.Session})
	return WorkerEvent{Kind: WorkerEventPrompt, Issue: m.claim.Issue, Role: string(m.claim.Role),
		Session: m.claim.Session, Delivery: d.ID, Reason: d.promptReason(m.claim.Role)}
}

// rememberPrompt keeps p as the newest of Machine.prompts. A delivery sent again is one prompt to
// the worker, whose shim runs a delivery once, so it keeps its one entry and the newest session.
func (m *Machine) rememberPrompt(p recordedPrompt) {
	if at := slices.IndexFunc(m.prompts, func(r recordedPrompt) bool { return r.delivery == p.delivery }); at >= 0 {
		p.refused = p.refused || m.prompts[at].refused
		m.prompts = slices.Delete(m.prompts, at, at+1)
	}
	m.prompts = append(m.prompts, p)
	if over := len(m.prompts) - maxRecordedPrompts; over > 0 {
		m.prompts = slices.Delete(m.prompts, 0, over)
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

// recordPromptRefused records the worker refusing a prompt it had accepted, by the prompt's
// delivery, whichever of the claim's prompts it names and whatever the machine does with the
// refusal: the pending one, an earlier one still outstanding after a re-queue, one whose send the
// machine forgot, or one an earlier connection sent. A reader reads a prompt as delivered when its
// result is sent and no refusal names its delivery, so the order of the two does not matter, and a
// second refusal of the same delivery (the shim answers every request of a delivery it ran once)
// records nothing.
func (m *Machine) recordPromptRefused(ctx context.Context, r StreamLateRefusal) {
	if m.deps.WorkerEvent == nil || m.claim.Issue == "" || r.DeliveryID == "" {
		return
	}
	prompt := recordedPrompt{delivery: r.DeliveryID, session: m.claim.Session}
	if at := slices.IndexFunc(m.prompts, func(p recordedPrompt) bool { return p.delivery == r.DeliveryID }); at >= 0 {
		prompt = m.prompts[at]
	}
	if prompt.refused || prompt.session == "" {
		return
	}
	prompt.refused = true
	m.rememberPrompt(prompt)
	m.recordWorkerEvent(ctx, WorkerEvent{Kind: WorkerEventPromptRefused, Issue: m.claim.Issue, Role: string(m.claim.Role),
		Session: prompt.session, Delivery: r.DeliveryID, Reason: cmp.Or(string(r.Outcome), string(runtime.OutcomeUnrecognised))})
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
