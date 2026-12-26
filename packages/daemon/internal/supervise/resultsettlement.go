package supervise

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

type promptResultPhase uint8

const (
	resultReceived promptResultPhase = iota
	resultApplied
	resultAccounted
	resultFinished
)

type promptResultReceipt struct {
	result           StreamPromptResult
	generation       uint64
	incarnation      string
	session          string
	task             *Delivery
	legacySend       string
	phase            promptResultPhase
	outcome          runtime.Outcome
	waited           bool
	busy             bool
	afterTurn        bool
	answerFailed     bool
	answerIssued     bool
	markedAnswer     bool
	news             []byte
	acknowledged     bool
	carried          sentences
	confirmed        bool
	confirmationTold bool
	operator         bool
	processReleased  bool
	deleted          bool
	retryAt          time.Time
	retryArmed       bool
	notice           *providerErrorNotice
	noticeTold       bool
	suspension       *RequestSuspend
	suspensionLaunch bool
}

func (r *promptResultReceipt) same(other *promptResultReceipt) bool {
	return r.generation == other.generation && r.incarnation == other.incarnation && r.session == other.session &&
		r.result.DeliveryID == other.result.DeliveryID && r.result.SendID == other.result.SendID &&
		r.legacySend == other.legacySend
}

func (r *promptResultReceipt) holds(c Claim) bool {
	if c.Generation != r.generation || c.Session != r.session {
		return false
	}
	if c.Locator == nil {
		if !r.processReleased {
			return false
		}
	} else if c.Locator.Incarnation != r.incarnation {
		return false
	}
	p, t := c.Pending, r.task
	if p == nil {
		return r.deleted || r.phase >= resultAccounted
	}
	return p.ID == t.ID && p.Generation == t.Generation && p.Entry == t.Entry && p.Role == t.Role &&
		p.Phase == t.Phase && p.PlanTask == t.PlanTask && p.Agent == t.Agent && p.RetroRun == t.RetroRun &&
		p.CheckLook.Look == t.CheckLook.Look &&
		p.CheckLook.OpenedAt.Truncate(time.Microsecond).Equal(t.CheckLook.OpenedAt.Truncate(time.Microsecond))
}

func (m *Machine) receivePromptResult(result StreamPromptResult, arrival Claim) {
	generation := result.Generation
	if generation == 0 {
		generation = arrival.Generation
	}
	if generation != arrival.Generation || arrival.Locator == nil || arrival.Pending == nil ||
		arrival.Pending.ID != result.DeliveryID || m.replaced == result.DeliveryID {
		return
	}
	r := &promptResultReceipt{result: result, generation: generation, incarnation: arrival.Locator.Incarnation,
		session: arrival.Session, task: arrival.Pending, outcome: result.Outcome, carried: m.carried,
		waited: m.waitedOutOf(result.DeliveryID)}
	if !result.AgentInvoked {
		switch r.outcome {
		case runtime.OutcomeUnrecognised, runtime.OutcomePromptRefused, runtime.OutcomeNoTurnRun:
			if arrival.State == StateWorking {
				r.outcome = runtime.OutcomeAgentBusy
			}
		}
	}
	r.news, r.acknowledged = m.promptNews(result.DeliveryID)
	if result.SendID == "" {
		if s := m.lastSend; s != nil && s.id == result.DeliveryID && s.generation == generation {
			r.legacySend = s.request
		}
	} else {
		i := m.resultSendAt(r)
		if i < 0 || m.issued[i].ResultApplied {
			return
		}
	}
	for _, held := range m.resultReceipts {
		if held.same(r) {
			return
		}
	}
	m.resultReceipts = slices.DeleteFunc(m.resultReceipts, func(held *promptResultReceipt) bool {
		return held.phase == resultFinished
	})
	m.resultReceipts = append(m.resultReceipts, r)
}

func (m *Machine) resultSendAt(r *promptResultReceipt) int {
	return slices.IndexFunc(m.issued, func(s issuedSend) bool {
		return s.delivery == r.result.DeliveryID && s.Request == r.result.SendID && s.Generation == r.generation
	})
}

func (m *Machine) hasPromptResults() bool {
	for _, r := range m.resultReceipts {
		if r.phase != resultFinished {
			return true
		}
	}
	return false
}

func (m *Machine) resultCheckpointOwed(delivery string) bool {
	for _, r := range m.resultReceipts {
		if r.phase == resultApplied && r.result.DeliveryID == delivery {
			return true
		}
	}
	return false
}

func (m *Machine) promptResultCheckpointed(c Claim, d *Delivery) {
	for _, r := range m.resultReceipts {
		if r.phase != resultApplied || c.Generation != r.generation || c.Session != r.session {
			continue
		}
		if d == nil {
			if r.deleted {
				r.phase = resultAccounted
			}
			continue
		}
		if d.ID == r.result.DeliveryID && (r.result.SendID == "" || slices.ContainsFunc(d.IssuedSends, func(s IssuedSend) bool {
			return s.Request == r.result.SendID && s.Generation == r.generation && s.ResultApplied
		})) {
			r.phase = resultAccounted
		}
	}
}

func (m *Machine) rebuildPromptResults(row Claim) {
	for _, r := range m.resultReceipts {
		if !r.holds(row) {
			r.phase = resultFinished
			continue
		}
		r.retryArmed = false
		if r.phase == resultFinished {
			if row.Pending != nil && r.result.AgentInvoked && !r.operator {
				if r.result.Error == "" && row.Pending.Ran {
					r.phase = resultAccounted
				} else if len(row.Pending.IssuedSends) > 0 {
					last := row.Pending.IssuedSends[len(row.Pending.IssuedSends)-1]
					if last.Request == r.result.SendID || last.Request == r.legacySend {
						r.phase = resultAccounted
					}
				}
			}
			continue
		}
		if r.phase != resultApplied {
			continue
		}
		committed := r.deleted && row.Pending == nil && (r.result.AgentInvoked || row.Budgets.PromptFailures == 0)
		if p := row.Pending; p != nil && p.ID == r.result.DeliveryID {
			committed = slices.ContainsFunc(p.IssuedSends, func(s IssuedSend) bool {
				return s.Request == r.result.SendID && s.Generation == r.generation && s.ResultApplied
			})
		}
		if committed {
			r.phase = resultAccounted
			continue
		}
		r.phase, r.notice, r.confirmed = resultReceived, nil, false
		r.busy, r.afterTurn, r.answerFailed, r.answerIssued = false, false, false, false
		if i := m.resultSendAt(r); i >= 0 {
			m.issued[i].ResultApplied = false
			if r.markedAnswer {
				m.issued[i].Answered = false
			}
		}
		r.markedAnswer = false
	}
}

func (m *Machine) settlePromptResults(ctx context.Context, firstRead bool) (bool, error) {
	if !m.hasPromptResults() || m.resultWorking {
		return false, nil
	}
	if !firstRead {
		if _, waits := m.writesWait(); waits {
			return true, nil
		}
	}
	checkpoint := false
	for _, r := range m.resultReceipts {
		if r.phase == resultFinished {
			continue
		}
		if !r.holds(m.claim) {
			r.phase = resultFinished
			continue
		}
		if r.phase == resultReceived {
			m.applyPromptResult(ctx, r, firstRead || r.operator)
		}
		checkpoint = checkpoint || r.phase == resultApplied
	}
	if checkpoint {
		if err := m.writePromptResultCheckpoint(ctx, firstRead); err != nil {
			return true, err
		}
	}
	if firstRead {
		return m.hasPromptResults(), nil
	}
	if m.owedWrite != nil {
		m.repair(ctx)
		if m.refusal != nil {
			return true, m.refusal.err
		}
		if m.owedWrite != nil {
			return true, nil
		}
	}
	for _, r := range m.resultReceipts {
		if r.phase != resultAccounted {
			continue
		}
		m.resultWorking = true
		err := m.continuePromptResult(ctx, r)
		m.resultWorking = false
		if err != nil {
			return true, err
		}
		if m.owedWrite != nil {
			return true, nil
		}
		r.phase = resultFinished
	}
	return m.hasPromptResults(), nil
}

func (m *Machine) applyPromptResult(ctx context.Context, r *promptResultReceipt, memoryOnly bool) {
	result, p := r.result, m.claim.Pending
	if p == nil {
		if !result.AgentInvoked {
			m.endSilentRun()
		}
		r.phase = resultApplied
		return
	}
	m.completedTask = ""
	if !result.AgentInvoked {
		m.applyNoTurnResult(ctx, r, memoryOnly)
	} else {
		m.noteSendAnswered(taskAnswer{delivery: result.DeliveryID, request: result.SendID}, false)
		m.forgetOutstanding()
		m.waitedOut = waitedOut{}
		m.recordSessionAgentMemory(p)
		if result.Error != "" {
			class, notice := m.applyProviderError(providerErrorTurn{
				status: result.HTTPStatus, code: result.Code, model: result.Model,
				beforeCleanTurn: result.TurnSequence != 0 && m.cleanTurnAfter(TurnOutcome{Generation: r.generation, Sequence: result.TurnSequence}),
				line:            "supervise: the turn this task's prompt ran ended in a provider error; the task is kept and sent again",
				attrs:           []any{"delivery", result.DeliveryID, "retryable", result.Retryable, "provider", result.Provider, "code", result.Code},
				next:            fmt.Sprintf("the daemon keeps the task and sends it again every %s at most", promptRetryMax),
			})
			r.notice = notice
			m.disarm(TimerTurn)
			m.answeredBusy = ""
			m.takeBackPendingMemory(taskRead)
			if class.fails == "" {
				m.prepareProviderRetry(class.cause)
			}
		} else {
			m.ranTask = p.ID
			if m.claim.EndedWork.SentAgain == p.ID {
				m.claim.EndedWork.SentAgain = ""
			}
			if !m.refusedTurnAfter(result.TurnSequence) {
				m.providerErrorRunOver("supervise: a turn of this task ended with no provider error; the run of provider errors is over", "delivery", result.DeliveryID)
			}
			if p.ConfirmedAt.IsZero() {
				news := r.news
				if !r.acknowledged {
					news = m.acknowledgedNews(p)
				}
				m.confirmCarryingMemory(news, r.carried)
				r.confirmed = true
			}
			p.Ran = true
		}
	}
	if m.unansweredPrompt.delivery == result.DeliveryID {
		m.unansweredPrompt = unansweredSend{}
	}
	if i := m.resultSendAt(r); result.SendID != "" && i >= 0 {
		m.issued[i].ResultApplied = true
	}
	r.phase = resultApplied
}

func (m *Machine) applyNoTurnResult(ctx context.Context, r *promptResultReceipt, memoryOnly bool) {
	result, p := r.result, m.claim.Pending
	a, repeat := m.answerOf(result.DeliveryID, result.SendID)
	if repeat {
		return
	}
	if memoryOnly {
		if m.claim.State == StateWorking {
			r.outcome = runtime.OutcomeAgentBusy
		}
	} else {
		r.outcome = m.agentRefusalOutcome(ctx, r.outcome)
	}
	a.failed = r.outcome != runtime.OutcomeAgentBusy
	r.answerFailed, r.answerIssued, r.markedAnswer = a.failed, a.issued, a.issued
	r.waited = r.waited || m.waitedOutOf(result.DeliveryID)
	m.noteSendAnswered(a, false)
	m.answered(result.DeliveryID)
	m.disarm(TimerTurn)
	m.answeredBusy = ""
	if r.waited {
		a.why = "acknowledged, and Oh My Pi ran no turn for it"
		if result.Error != "" {
			a.why += ": " + result.Error
		}
		if !p.ConfirmedAt.IsZero() && !m.sendUnanswered() {
			m.takeBackPendingMemory(a.failed)
			m.disownTurn()
			r.afterTurn = m.claim.State == StateIdle
			r.busy = !r.afterTurn && !a.failed
		} else if !a.failed {
			r.busy = p.ConfirmedAt.IsZero()
			m.clearReadMark(p)
		}
		m.waitedOut = waitedOut{}
	} else {
		if a.failed {
			p.failedSend(m.deps.Clock.Now(), storetext.FarSideError(result.Error))
		}
		if !m.awaitsResult() {
			m.takeBackPendingMemory(a.failed)
		}
		m.disownTurn()
		r.busy = !a.failed
	}
	m.applyAnswer(a)
}

func (m *Machine) writePromptResultCheckpoint(ctx context.Context, firstRead bool) error {
	if !firstRead {
		if m.claim.Pending == nil {
			return m.persist(ctx)
		}
		return m.saved(m.claimWriteFailed(m.pendingWriteMethod(), m.putClaimAndPending(ctx)))
	}
	c := m.stored()
	var pending *Delivery
	if m.claim.Pending != nil {
		p := m.forStore(*m.claim.Pending)
		pending = &p
	}
	err := m.write(ctx, m.withOwedEvents(func(ctx context.Context) error {
		if pending == nil {
			return m.deps.Store.PutClaim(ctx, c)
		}
		return m.deps.Store.PutClaimAndDelivery(ctx, c, *pending)
	}))
	method := "PutClaimAndDelivery"
	if pending == nil {
		method = "PutClaim"
	}
	if err != nil {
		return m.claimWriteFailed(method, err)
	}
	m.confirmWork(c.WorkAdvance)
	m.rowState = c.State
	m.wroteCarried()
	m.promptResultCheckpointed(c, pending)
	return nil
}

func (m *Machine) continuePromptResult(ctx context.Context, r *promptResultReceipt) error {
	if r.operator {
		return nil
	}
	if r.notice != nil && !r.noticeTold {
		r.noticeTold = true
		m.tellProviderErrorRun(*r.notice)
	}
	p, result := m.claim.Pending, r.result
	if p == nil || p.ID != result.DeliveryID {
		if result.AgentInvoked && result.Error == "" {
			return m.afterTurn(ctx)
		}
		return nil
	}
	if r.confirmed && !r.confirmationTold && m.deps.TaskConfirmed != nil {
		r.confirmationTold = true
		m.deps.TaskConfirmed(m.current())
	}
	if !result.AgentInvoked {
		if r.answerFailed && r.answerIssued {
			m.tellAnsweredFailures(ctx)
			if m.refusal != nil {
				return m.refusal.err
			}
		}
		if r.afterTurn {
			return m.afterTurn(ctx)
		}
		if r.busy {
			return m.recordBusyTurn(ctx)
		}
		return nil
	}
	if result.Error != "" {
		class := classifyProviderError(result.HTTPStatus, result.Code)
		if class.fails != "" {
			if r.processReleased && m.claim.State == StateFailed && m.claim.FailureCause == class.fails {
				return nil
			}
			return m.fail(ctx, class.fails, "a provider error that cannot clear ended this claim's turn: "+class.cause)
		}
		if !r.retryArmed {
			if r.retryAt.IsZero() {
				r.retryAt = m.deps.Clock.Now().Add(promptRetryDelay(p.ProviderErrorRetries))
			}
			m.armAt(TimerPromptRetry, r.retryAt, p.ID)
			r.retryArmed = true
			m.log.Info("supervise: this provider error can clear; the task goes to the same session again after a wait",
				"delivery", p.ID, "attempt", p.ProviderErrorRetries, "wait", r.retryAt.Sub(m.deps.Clock.Now()), "cause", class.cause)
		}
		return m.stopAtResult(ctx)
	}
	m.ranTask = p.ID
	if result.Status == shimwire.PromptStatusCompleted {
		m.completedTask = p.ID
	}
	switch {
	case m.claim.State == StateWorking:
		return m.sendPending(ctx)
	case m.pauseHoldAtResult():
		return m.suspendHeld(ctx)
	default:
		if err := m.settle(ctx); err != nil {
			return err
		}
		return m.afterTurn(ctx)
	}
}

func (m *Machine) acceptPromptResults(ctx context.Context) {
	if !asksAnEnd(m.Deciding()) {
		return
	}
	for _, r := range m.resultReceipts {
		if r.phase == resultFinished || !r.holds(m.claim) {
			continue
		}
		if r.phase == resultReceived {
			m.applyPromptResult(ctx, r, true)
		}
		r.operator = true
		if m.claim.Pending != nil {
			m.carryPending = true
		}
	}
}

func (m *Machine) promptResultsLetGo() {
	for _, r := range m.resultReceipts {
		if r.phase != resultFinished && (r.operator || m.resultWorking) && r.holds(m.claim) {
			r.processReleased = true
		}
	}
}

func (m *Machine) promptResultsDeleting(delivery string) {
	for _, r := range m.resultReceipts {
		if r.operator && r.phase != resultFinished && r.result.DeliveryID == delivery {
			r.deleted = true
		}
	}
}

func (m *Machine) deferPromptResultTimer(ev Event) {
	timer, ok := ev.(Timer)
	if !ok || timer.Kind == TimerWindowEnd {
		return
	}
	a, armed := m.timers[timer.Kind]
	if !armed || a.seq != timer.Seq {
		return
	}
	until, waits := m.writesWait()
	if !waits {
		until = m.deps.Clock.Now().Add(m.deps.Timeouts.Probe)
	}
	m.armAt(timer.Kind, until, timer.DeliveryID)
}

func (m *Machine) keepPromptResultSuspension() {
	if !asksAnEnd(m.Deciding()) || m.held == nil {
		return
	}
	for _, r := range m.resultReceipts {
		if r.operator && r.holds(m.claim) {
			held := *m.held
			r.suspension, r.suspensionLaunch = &held, m.heldLaunch
		}
	}
}

func (m *Machine) restorePromptResultSuspension() {
	for _, r := range m.resultReceipts {
		if r.suspension == nil || !r.holds(m.claim) || m.claim.Locator == nil {
			continue
		}
		held := *r.suspension
		m.held, m.heldLaunch = &held, r.suspensionLaunch
		if !held.Deadline.IsZero() {
			at := held.Deadline
			if until, waits := m.writesWait(); waits && at.Before(until) {
				at = until
			}
			m.armAt(TimerSuspend, at, "")
		}
		return
	}
}
