package supervise

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const (
	promptRetryFirst     = 30 * time.Second
	promptRetryMax       = 10 * time.Minute
	providerErrorRunTold = 6
)

const (
	codeCyberPolicy = fault.CyberPolicy
)

func promptRetryDelay(attempt int) time.Duration {
	return min(promptRetryFirst<<min(max(attempt-1, 0), 5), promptRetryMax)
}

func (m *Machine) providerErrored(ctx context.Context, r StreamPromptResult) error {
	beforeClean := r.TurnSequence != 0 && m.cleanTurnAfter(TurnOutcome{Generation: m.claim.Generation, Sequence: r.TurnSequence})
	cause, failed, err := m.providerErrorTurnEnded(ctx, providerErrorTurn{
		status: r.HTTPStatus, code: r.Code, model: r.Model, beforeCleanTurn: beforeClean,
		line:   "supervise: the turn this task's prompt ran ended in a provider error; the task is kept and sent again",
		attrs:  []any{"delivery", r.DeliveryID, "retryable", r.Retryable, "provider", r.Provider, "code", r.Code},
		turn:   "this claim's turn",
		next:   fmt.Sprintf("the daemon keeps the task and sends it again every %s at most", promptRetryMax),
		before: func(ctx context.Context) error { return m.takeBackPending(ctx, taskRead) },
	})
	if err != nil || failed {
		return err
	}
	return m.providerErrorClears(ctx, cause, false)
}

func (m *Machine) unpromptedTurnEnded(ctx context.Context, r RequestTurnOutcome, beforeClean bool, back askBack) error {
	turn := providerErrorTurn{
		status: r.HTTPStatus, code: r.Code, beforeCleanTurn: beforeClean,
		line:  "supervise: a turn that ran no prompt of the daemon's ended in a provider error",
		attrs: []any{"generation", r.Generation, "sequence", r.Sequence, "code", r.Code},
		turn:  "a turn this claim's agent ran with no prompt of the daemon's",
		next: "the last of them ran no prompt of the daemon's (a phase reminder, an Envoy message or a " +
			"background job's result), so the daemon sends no task again for it",
	}
	if back != askBackNone {
		turn.line = "supervise: a turn that carried a task the plugin was answered ended in a provider error; the task is kept and sent again"
		turn.next = fmt.Sprintf("the last of them carried a task its plugin was answered, which the daemon keeps and sends again every %s at most", promptRetryMax)
		turn.before = func(ctx context.Context) error { return m.takeBackAsked(ctx, back) }
	}
	cause, failed, err := m.providerErrorTurnEnded(ctx, turn)
	m.turnOutcomeFailed = failed
	if err != nil || failed {
		return err
	}
	if back != askBackNone {
		restored := back == askBackRetired && m.claim.RecordedSessionBackend() == runtime.BackendCodex
		return m.providerErrorClears(ctx, cause, restored)
	}
	return m.persist(ctx)
}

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
	if err := m.chargePrompt(ctx, runtime.OutcomeProviderError); err != nil {
		return class.cause, false, err
	}
	if class.fails == "" {
		return class.cause, false, nil
	}
	if !m.exhausts() {
		m.log.Warn("supervise: a provider error that cannot clear ended an architect's turn; an architect does not run out of tries while its issue runs, so the task is kept and sent again after a wait",
			"cause", class.cause, "providerErrorRun", m.claim.ProviderErrorRun)
		return class.cause, false, nil
	}
	why := "a provider error that cannot clear ended " + t.turn + ": " + class.cause
	m.recordFailure(RoleProviderFailed, why, m.deps.Clock.Now())
	return class.cause, true, m.fail(ctx, class.fails, why)
}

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

func classifyProviderError(status int, code string) providerErrorClass {
	f := fault.ProviderTurn(status, code, nil)
	class := providerErrorClass{cause: f.Err.Error()}
	if f.Class == fault.Permanent {
		class.fails = failureCause(runtime.OutcomeProviderError)
	}
	return class
}

func (m *Machine) providerErrorClears(ctx context.Context, cause string, restored bool) error {
	p := m.claim.Pending
	p.ProviderErrorRetries++
	p.ProviderErrorNote = providerErrorTask(cause)
	after := promptRetryDelay(p.ProviderErrorRetries)
	var written error
	if restored {
		m.arm(TimerPromptRetry, after, p.ID)
		written = m.putClaimAndPending(ctx)
	} else {
		written = m.putClaimAndDelivery(ctx, m.stored(), *p)
		m.recorded(ctx, written)
	}
	if err := m.saved(m.claimWriteFailed("PutClaimAndDelivery", written)); err != nil {
		return err
	}
	if !restored {
		m.arm(TimerPromptRetry, after, p.ID)
	}
	m.log.Info("supervise: this provider error can clear; the task goes to the same session again after a wait",
		"delivery", p.ID, "attempt", p.ProviderErrorRetries, "wait", after, "cause", cause)
	return nil
}

func promptRetryDue(m *Machine, ctx context.Context, _ Event) error {
	m.log.Info("supervise: the wait after a provider error is over; the task goes again",
		"delivery", pendingID(m.claim.Pending))
	return m.sendPending(ctx)
}

func providerErrorTask(cause string) string {
	return "Your previous turn on this task stopped because of " + cause + ". Your work did not cause it. " +
		"The daemon sends you the task again. Read what that turn already did in your working copy and on your " +
		"task's branch. Then continue the task."
}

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

func (m *Machine) replaceable(p *Delivery) bool {
	if !p.ConfirmedAt.IsZero() || m.send != nil {
		return false
	}
	return m.waitsForProviderError(p.ID) || (relaunchTask(p.ID) && !m.awaitsResult())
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
