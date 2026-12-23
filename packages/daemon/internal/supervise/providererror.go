package supervise

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// A turn that took its task and ended in a provider error, or with no answer of a model, does not
// retire that task. It is still owed, so it is published to the same session after a bounded
// delay, with no attempt limit.
const (
	promptRetryFirst     = 30 * time.Second
	promptRetryMax       = 10 * time.Minute
	providerErrorRunTold = 6
)

// This code arrives in a refused turn's report (RequestTurnOutcome.Code). Oh My Pi declares it on
const (
	// So it goes on the ladder whatever its status (classifyProviderError), and the cause names it, so the
	codeCyberPolicy = fault.CyberPolicy
)

func promptRetryDelay(attempt int) time.Duration {
	return min(promptRetryFirst<<min(max(attempt-1, 0), 5), promptRetryMax)
}

// unpromptedTurnEnded judges a refused turn from its turn-outcome report (turnOutcome), whatever
// input started it — a task's Envoy card, a phase reminder the plugin sent, another Envoy message,
// a background job's result: the daemon sends no prompt, so the plugin reports every turn as one
// that ran none. It counts the turn in the claim's run of provider-error turns
// (providerErrorTurnEnded); a clean report ends that run in turnOutcome. A task the turn took is
// not this report's to keep: the worker stream says which run took it and whether that run's last
// answer failed, and that keeps it and publishes it again after the ladder's wait (taskErrored).
// So a refusal that can clear, or whose report carries no status, is counted and written down and
// nothing more here, and the notice at providerErrorRunTold says so. The cause is built from the status and the
// classifier), so a cyber-policy refusal is named here and fails nothing, and the notice names no
// model, since a report carries none. Whether the report failed
func (m *Machine) unpromptedTurnEnded(ctx context.Context, r RequestTurnOutcome) error {
	beforeClean := m.cleanTurnAfter(TurnOutcome{Generation: r.Generation, Sequence: r.Sequence})
	_, failed, err := m.providerErrorTurnEnded(ctx, providerErrorTurn{
		status: r.HTTPStatus, code: r.Code, beforeCleanTurn: beforeClean,
		line:  "supervise: a turn that ran no prompt of the daemon's ended in a provider error",
		attrs: []any{"generation", r.Generation, "sequence", r.Sequence, "code", r.Code},
		turn:  "a turn this claim's agent ran",
		next: "a task the last of them took goes to the agent again after the ladder's wait; " +
			"nothing else is sent again for it",
	})
	m.turnOutcomeFailed = failed
	if err != nil || failed {
		return err
	}
	return m.persist(ctx)
}

// keeps it out of the run (unpromptedTurnEnded). A turn-outcome report carries the
type providerErrorTurn struct {
	status          int
	code            string
	model           string
	line            string
	attrs           []any
	turn            string
	next            string
	before          func(context.Context) error
	beforeCleanTurn bool
}

// (unpromptedTurnEnded), so that every such turn makes the claim's one run: the error
func (m *Machine) providerErrorTurnEnded(ctx context.Context, t providerErrorTurn) (string, bool, error) {
	class := classifyProviderError(t.status, t.code)
	if !t.beforeCleanTurn {
		m.claim.ProviderErrorRun++
		m.tellOfProviderErrors(t.model, class.cause, t.next)
	}
	m.log.Warn(t.line, append(t.attrs, "httpStatus", t.status, "model", t.model, "providerErrorRun", m.claim.ProviderErrorRun)...)
	if t.before != nil {
		if err := t.before(ctx); err != nil {
			return class.cause, false, err
		}
	}
	// of these turns, whatever input started them, is the claim's own count above, never the
	// prompt budget.
	if err := m.chargePrompt(ctx, runtime.OutcomeProviderError); err != nil {
		return class.cause, false, err
	}
	if class.fails == "" {
		return class.cause, false, nil
	}
	return class.cause, true, m.fail(ctx, class.fails, "a provider error that cannot clear ended "+t.turn+": "+class.cause)
}

// ended with none, whatever ran it (turnOutcome), and logs line with
func (m *Machine) providerErrorRunOver(line string, attrs ...any) bool {
	if m.claim.ProviderErrorRun == 0 {
		return false
	}
	m.log.Info(line, append(attrs, "providerErrorRun", m.claim.ProviderErrorRun)...)
	m.claim.ProviderErrorRun = 0
	return true
}

type providerErrorClass struct {
	cause string
	fails FailureCause
}

// keeps its cause text for the claim's failure, the task sent again and the notice. Every
// transient turn counts toward the run whose sixth turn tells the controller.
func classifyProviderError(status int, code string) providerErrorClass {
	f := fault.ProviderTurn(status, code, nil)
	class := providerErrorClass{cause: f.Err.Error()}
	if f.Class == fault.Permanent {
		class.fails = failureCause(runtime.OutcomeProviderError)
	}
	return class
}

// the delivery counts one more send, carries the sentence the task sent again opens with
func (m *Machine) providerErrorClears(ctx context.Context, cause string) error {
	p := m.claim.Pending
	p.ProviderErrorRetries++
	p.ProviderErrorNote = providerErrorTask(cause)
	written := m.putClaimAndDelivery(ctx, m.stored(), *p)
	m.recorded(ctx, written)
	err := m.saved(m.claimWriteFailed("PutClaimAndDelivery", written))
	if err != nil && m.refusal != nil {
		return err
	}
	after := promptRetryDelay(p.ProviderErrorRetries)
	m.arm(TimerPromptRetry, after, p.ID)
	m.log.Info("supervise: this provider error can clear; the task goes to the same session again after a wait",
		"delivery", p.ID, "attempt", p.ProviderErrorRetries, "wait", after, "cause", cause)
	return err
}

// promptRetryDue is the ladder's wait over: the task is published to the same session again.
// What sendPending holds or drops rather than sends, it holds or drops here as well.
func promptRetryDue(m *Machine, ctx context.Context, _ Event) error {
	m.log.Info("supervise: the wait after a provider error is over; the task goes again",
		"delivery", pendingID(m.claim.Pending))
	return m.sendPending(ctx)
}

func providerErrorTask(cause string) string {
	return "Your previous turn on this task stopped because of " + cause + ". Your work did not cause it. " +
		"The daemon sends you the task again. Read what that turn already did in your workspace and on the " +
		"issue's branch. Then continue the task."
}

// a task the last turn took goes to the agent again after the ladder's wait (taskErrored), and
// nothing else is sent again (providerErrorTurnEnded).
func (m *Machine) tellOfProviderErrors(model, cause, next string) {
	if m.claim.ProviderErrorRun != providerErrorRunTold || m.deps.ProviderErrorRunReached == nil {
		return
	}
	on := ""
	if model != "" {
		on = " on " + model
	}
	reason := fmt.Sprintf("%d turns in a row%s ended in %s; %s", m.claim.ProviderErrorRun, on, cause, next)
	m.awaitRecord(afterRecord{told: &providerErrorNotice{claim: m.current(), model: model, reason: reason}})
}

type providerErrorNotice struct {
	claim         Claim
	model, reason string
}

func (m *Machine) tellProviderErrorRun(n providerErrorNotice) {
	if m.deps.ProviderErrorRunReached == nil {
		return
	}
	m.log.Warn("supervise: a run of turns that ended in a provider error; it is handed to ProviderErrorRunReached",
		"providerErrorRun", n.claim.ProviderErrorRun, "model", n.model, "reason", n.reason)
	m.deps.ProviderErrorRunReached(n.claim, n.reason)
}

func (m *Machine) waitsForProviderError(delivery string) bool {
	a, armed := m.timers[TimerPromptRetry]
	return armed && a.deliveryID == delivery
}

// daemon's own delivery of a relaunch's record (relaunchTask, queueRelaunch) while no publication
// of it stands (publicationStands): it holds no work of the claim's, only the record's sentence,
// which the newer task carries in front of itself while the record is untold (Delivery.message).
// Once it is published, the agent may take its card at its next step, and the newer task waits
// for it as for any task's.
// Every other untaken task waits for its turn, the task a provider error took back on a claim
// publish is in flight is never replaced either. A task a turn took is no question for this: queue
// retires it and has the newer task name it (Delivery.Replaces).
// window between the task's publish and the agent's take of its card would answer true — the
// send is over, the task is not taken yet — so a newer task would take the place of a task already
// in the agent's session: the take of that card would name a publication the claim holds no more,
// and settle nothing, with the outbox row that gave the task already recorded as delivered. The
// relaunch's delivery is held to the same rule by its publication, which stands until its card is
// taken or the bound for its take runs out (publicationStands).
func (m *Machine) replaceable(p *Delivery) bool {
	if !p.ConfirmedAt.IsZero() || m.send != nil {
		return false
	}
	return m.waitsForProviderError(p.ID) || (relaunchTask(p.ID) && !m.publicationStands(p))
}

func (m *Machine) replaceOwedTask(ctx context.Context) (bool, error) {
	pending := m.claim.Pending
	if pending == nil || !m.replaceable(pending) {
		return false, nil
	}
	if err := m.dropPending(ctx); err != nil {
		return false, err
	}
	return true, nil
}
