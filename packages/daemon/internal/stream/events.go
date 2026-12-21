package stream

import (
	"sync"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// Event is one agent fact the stream observed. The set is sealed: a connection arriving
// (Hello), OMP starting and ending a run (TurnStart, TurnEnd), the agent writing an Envoy card it
// took (CardTaken), one tool call of a turn starting or ending (ToolStep), OMP saying how one
// prompt's work ended (PromptResult), OMP taking back a prompt it had acknowledged (LateRefusal),
// the model that answered (Answered), a launch's last model totals (FinalTotals), and the
// connection going away (Closed); and two marks that are no agent fact, the place in the queue a
// consumer asked for (Drained, Passed). The acknowledgement of a prompt is not one of them — it
// is Conn.Prompt's return, so the one goroutine that sent the prompt is the one that learns it
// was taken (B4).
type Event interface{ isEvent() }

// AgentSecretsIdentity is the pod's session identity a hello2 carried (shimwire.AgentSecretsHello):
// the thumbprint of the key the pod generated and its projected token for the secrets broker's
// audience. Nil for a pane, or a pod whose runtime does not enroll.
type AgentSecretsIdentity struct {
	Thumbprint, PodToken string
}

// Hello is a shim's hello accepted: the claim's connection is registered, at the generation its
// boot token was minted for, with the identity the hello carried, if any. Under always-dial the
// shim says hello before it spawns Oh My Pi, so a Hello says the pane's bridge is up, not that the
// agent is.
type Hello struct {
	Claim        claim.Token
	Generation   uint64
	AgentSecrets *AgentSecretsIdentity
}

// TurnStart is OMP's agent_start. DeliveryID is set only when the frame carried one — the shim's
// replay of a start it already observed for that delivery (worker-shim.ts:365); OMP's own start
// never names the prompt that caused it, and matching it to one is the supervisor's rule.
type TurnStart struct {
	Claim      claim.Token
	DeliveryID string
}

// TurnEnd is OMP's agent_end: a run of the agent is over. Terminal is whether it is the last run
// of its turn (shimwire.AgentEnd.Terminal): a run that is not is followed at once by the next
// run, which reads a message or an Envoy card the ended run took too late to read itself.
type TurnEnd struct {
	Claim    claim.Token
	Terminal bool
}

// CardTaken is the agent writing an Envoy card into its session: the message_end of a custom
// message of pi-envoy's (customType envoy-message), or the one the Claude Code bridge writes in
// its place when Claude Code takes the card. EventID is the event id of the Envoy message the
// card shows (message.details.event_id), which the daemon's publish of a task was answered with,
// so it names the task the agent took. A card is written in the place the agent reads it: inside
// the run that reads it, or folded in between runs ahead of the run that reads it. It is the
// moment pi-envoy answers the card done, so a card the shim's backlog held while no daemon was
// connected reaches the next connection in the same order.
type CardTaken struct {
	Claim   claim.Token
	EventID string
}

// ToolStep is one tool call of the agent's turn beginning or ending
// (shimwire.ToolExecutionStart, shimwire.ToolExecutionEnd): the only fact on the wire that says
// an agent mid-turn is still moving. The connection measures the start's arguments (below) and
// nothing else — the supervisor stamps the step and decides what it means — because this is the
// one event that arrives per tool call rather than per turn.
//
// ArgsBytes is the length of the start's arguments as Oh My Pi wrote them and ArgsHash their
// fingerprint (stepArgsHash), both measured here and both zero for an end, which carries no
// arguments. The arguments' own text goes no further than the reader that parsed the frame: it
// routinely holds a credential, and this event waits in two unbounded in-memory queues (the
// queue below and the supervisor's) until a machine handles it. End says which of the two frames
// this is. CallID is what pairs an end with its start, and the only thing that does; the Claude
// Code bridge writes a start with none (internal/claudebridge), which is a step with no call to
// name.
type ToolStep struct {
	Claim     claim.Token
	Tool      string
	CallID    string
	ArgsBytes int
	ArgsHash  string
	End       bool
	// ConnSequence is the registration sequence of the connection the frame arrived on
	// (Conn.Sequence), as LateRefusal carries it: the supervisor compares it with the claim's
	// live connection, and a frame of a connection that has since been replaced says what the
	// agent was doing, not what it is doing now.
	ConnSequence uint64
}

// PromptResult is OMP's prompt_result: the work of one prompt is over. It is the only frame that
// names the prompt a turn belonged to, since agent_end carries no prompt identity
// (omp://rpc.md), and it arrives right after the agent_end of the turn the prompt ran. A turn
// another wake started — a background job's result, with background work on for every role — ends
// with no prompt_result behind it, which is how the supervisor tells that turn from the delivery's
// own.
//
// DeliveryID is the delivery the prompt's request id names (promptDelivery), so a result read on
// a connection that did not send the prompt still names its delivery. AgentInvoked is false for a
// prompt that ran no turn at all. Error is OMP's reason when the work ended in one: the message
// of the frame's error object (shimwire.PromptError), which is what the daemon's own log records.
//
// The other members of that error object come with it. Retryable is Oh My Pi's own word for a
// failure that may succeed on a later try, HTTPStatus the status of the provider request that
// failed (zero when the failure had none, as a content-filter refusal does), Provider and Model
// the provider and the model that request went to, and Code Oh My Pi's class of the failure
// (shimwire.PromptError.Code; empty when it gives none). Whether such a failure can clear is read
// from HTTPStatus and Code (supervise's providerErrored); the message is never parsed, since it is
// a provider's own prose and changes without notice.
//
// Outcome is minted here for a prompt that ran no turn, from the result's machine-readable code
// (PromptRefusalOutcome), never its words: runtime.OutcomeAgentBusy where the code says the agent
// was busy, else runtime.OutcomeNoTurnRun. A result whose prompt ran a turn carries none.
//
// TurnSequence is the frame's (shimwire.PromptResult.TurnSequence): the sequence of the turn
// report that names the prompt's turn, 0 where none does.
//
// Generation is the launch the connection that read the result was registered for, as its Hello
// names it, as Answered's is: a task keeps its delivery id across a death of its process, so the
// supervisor drops a result of an earlier launch that waited in the queues behind the relaunch.
type PromptResult struct {
	Claim        claim.Token
	DeliveryID   string
	AgentInvoked bool
	Status       string
	Error        string
	Retryable    bool
	HTTPStatus   int
	Provider     string
	Model        string
	Code         string
	Outcome      runtime.Outcome
	TurnSequence uint64
	Generation   uint64
}

// LateRefusal is OMP answering `{success:false}` for a prompt it had already answered
// `{success:true}` — its busy answer once it finds a turn it did not start, and whatever a prompt
// that failed before any turn began says (worker-rpc.ts:359-368). DeliveryID is the delivery that
// prompt carried, so a delivery the supervisor counted as started by a turn that was never its own
// can be taken back. A refusal OMP gave while no daemon was connected reaches the next connection
// from the shim's backlog; the prompt's request id names its delivery, so it is a LateRefusal
// there too. Error is OMP's reason, verbatim, for the log, and Outcome the member minted here from
// the code beside it (PromptRefusalOutcome), which is what the supervisor decides on.
type LateRefusal struct {
	Claim      claim.Token
	DeliveryID string
	Error      string
	Outcome    runtime.Outcome
	// Replayed is a refusal for a prompt this connection did not send, read from the shim's
	// backlog: it answers a prompt an earlier connection sent.
	Replayed bool
	// Unanswered is a refusal for a prompt this connection sent and stopped waiting on: its wait
	// ran out before any answer came (runtime.ErrPromptUnanswered), and this is that answer, late.
	// It says the prompt ran no turn.
	Unanswered bool
	// ConnSequence is the registration sequence of the connection the refusal arrived on
	// (Conn.Sequence): the supervisor compares it with the newest connection it sent the delivery
	// through.
	ConnSequence uint64
	// Request is the request id of the prompt refused, as the refusal names it (Conn.Prompt): every
	// prompt of a task carries its one delivery id, so only the request tells which send of the
	// task is refused. A refusal the shim fans out to a later request of the same delivery names
	// that later request (shimwire's Dedupe).
	Request string
}

// Answered is OMP's message_end of an assistant message: the model that answered, under
// message.provider and message.model, which is the model that really served the turn, also after a
// fallback moved it off the one the session started with. A message no model wrote names none (an
// empty model, or Claude Code's `<synthetic>` through the bridge) and is no Answered; a message
// whose provider or model holds U+0000 did answer, and is an Answered that names neither (Conn's
// answeredBy). It carries nothing of the message's text.
//
// StopReason is the message's own (message.stopReason): why the model stopped, "error" where the
// provider's request failed. A run whose last answer is an error ended on the provider's failure,
// so the task it read is not done.
//
// Generation is the launch the connection that read the frame was registered for, as its Hello
// names it. A spawn starts a session and a resume continues it, so the machine takes an answer of
// any launch from the one that spawned the claim's session (supervise's Machine.sessionFrom), and
// drops one of a process whose session the claim has left, which can wait in the queues behind the
// registration of the next session.
type Answered struct {
	Claim           claim.Token
	Provider, Model string
	StopReason      string
	Generation      uint64
}

// FinalTotals is the shim's model_totals_final: what it counted of its launch's calls, by model,
// once the launch's harness exited. Generation is the launch that the connection's hello was
// registered for. The shim sends the frame unasked, so no read of the totals waits for it.
type FinalTotals struct {
	Claim      claim.Token
	Generation uint64
	Totals     shimwire.Totals
}

// Closed is a registered connection gone, whichever side ended it. It is emitted exactly once
// per Hello, after every other event of that connection and before the Hello of any connection
// that replaces it.
type Closed struct {
	Claim claim.Token
}

// Drained is the mark Listener.Drain queued: every event the listener had queued when it was
// asked for comes before it on Events(). It is no agent fact. The consumer closes Done once it
// has handled each event of Claim that came before the mark, which is what its asker waits on.
type Drained struct {
	Claim claim.Token
	Done  chan<- struct{}
}

// Passed is the mark Listener.Pass queued: every event the listener had queued when it was asked
// for comes before it on Events(). It is no agent fact. The consumer closes Done once it has taken
// each event before the mark from Events(), whatever it then does with them.
type Passed struct {
	Done chan<- struct{}
}

func (Hello) isEvent()        {}
func (TurnStart) isEvent()    {}
func (TurnEnd) isEvent()      {}
func (CardTaken) isEvent()    {}
func (ToolStep) isEvent()     {}
func (PromptResult) isEvent() {}
func (LateRefusal) isEvent()  {}
func (Answered) isEvent()     {}
func (FinalTotals) isEvent()  {}
func (Closed) isEvent()       {}
func (Drained) isEvent()      {}
func (Passed) isEvent()       {}

// eventQueue is the ordered, unbounded hand-off between every connection's reader and the one
// channel Events() returns.
//
// Unbounded because a connection's reader is also the goroutine that answers its requests: a
// reader parked on a full channel would leave a GetState answer unread behind it, and a consumer
// that asked for that state before draining the channel would wait on itself. The shipped
// listener has the same property by construction — its callbacks never wait on a consumer. What
// grows it is one small struct per turn boundary, not per frame.
type eventQueue struct {
	mu     sync.Mutex
	items  []Event
	wake   chan struct{}
	closed bool
	out    chan Event
}

func newEventQueue() *eventQueue {
	q := &eventQueue{wake: make(chan struct{}, 1), out: make(chan Event)}
	go q.forward()
	return q
}

func (q *eventQueue) push(event Event) {
	q.mu.Lock()
	q.items = append(q.items, event)
	q.mu.Unlock()
	q.signal()
}

// close ends the queue: every event already pushed is still delivered, then the channel closes.
// Nothing may push after it; the listener calls it once every connection's reader has returned.
func (q *eventQueue) close() {
	q.mu.Lock()
	q.closed = true
	q.mu.Unlock()
	q.signal()
}

func (q *eventQueue) signal() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

func (q *eventQueue) forward() {
	defer close(q.out)
	for range q.wake {
		q.mu.Lock()
		items, closed := q.items, q.closed
		q.items = nil
		q.mu.Unlock()
		for _, event := range items {
			q.out <- event
		}
		if closed {
			return
		}
	}
}
