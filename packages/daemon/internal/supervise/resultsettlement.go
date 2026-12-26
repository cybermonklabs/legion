package supervise

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

type promptResultPhase uint8

const (
	resultReceived promptResultPhase = iota
	resultApplied
	resultAccounted
	resultFinished
)

type promptResultIdentity struct {
	generation  uint64
	incarnation string
	session     string
	delivery    string
	send        string
	legacySend  string
}

type promptResultReceipt struct {
	promptResultIdentity
	result           StreamPromptResult
	task             *Delivery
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
	legacyAccounting []promptAccountingCursor
	accountingBefore promptAccounting
	deleted          bool
	retryAt          time.Time
	retryArmed       bool
	notice           *providerErrorNotice
	noticeTold       bool
	suspension       *RequestSuspend
	suspensionLaunch bool
	ordinary         *normalPromptResult
	turnEndedAt      time.Time
}

func (m *Machine) promptResultIdentity(result StreamPromptResult, arrival *publishedView) (promptResultIdentity, bool) {
	generation := result.Generation
	if generation == 0 {
		generation = arrival.Generation
	}
	if generation != arrival.Generation || arrival.Locator == nil || arrival.Pending == nil ||
		arrival.Pending.ID != result.DeliveryID || m.replaced == result.DeliveryID {
		return promptResultIdentity{}, false
	}
	id := promptResultIdentity{generation: generation, incarnation: arrival.Locator.Incarnation,
		session: arrival.Session, delivery: result.DeliveryID, send: result.SendID}
	if result.SendID == "" {
		id.legacySend = arrival.resultSend
	}
	return id, true
}

type promptAccounting struct {
	promptFailures, promptRetires, providerRun int
	answeredFailures, sendFailures, retries    int
	confirmedAt                                time.Time
	deliveredAt                                time.Time
	markedBy                                   string
	prompted                                   bool
	lastSendFailureAt                          time.Time
	lastSendError                              string
	ran                                        bool
	sessionAgent                               string
}

type promptAccountingCursor struct {
	before, after promptAccounting
}
type normalResultWrite struct {
	accounting                                         promptAccounting
	provider, silence, retries, failures, confirmation bool
}

type normalPromptResult struct {
	receipt             promptResultReceipt
	before              promptAccounting
	claimWrites         []normalResultWrite
	deliveryWrites      []normalResultWrite
	providerStored      bool
	retriesStored       bool
	failuresStored      bool
	confirmationStored  bool
	silenceStored       bool
	providerApplied     bool
	retriesApplied      bool
	failuresApplied     bool
	confirmationApplied bool
	silenceApplied      bool
}

func (m *Machine) beginNormalResult(result StreamPromptResult, arrival *publishedView) *normalPromptResult {
	id, valid := m.promptResultIdentity(result, arrival)
	if !valid {
		return nil
	}
	r := m.promptResultReceipt(result, arrival, id)
	normal := &normalPromptResult{receipt: r, before: resultAccounting(m.claim)}
	normal.silenceStored = normal.before.promptFailures == 0
	normal.providerStored = result.AgentInvoked && result.Error == "" && normal.before.providerRun == 0
	return normal
}

func (m *Machine) finishNormalResult(r *normalPromptResult, err error) {
	if r == nil {
		return
	}
	id := r.receipt.promptResultIdentity
	m.unfinishedResults = slices.DeleteFunc(m.unfinishedResults, func(old *normalPromptResult) bool {
		return old.receipt.promptResultIdentity == id || m.resultIdentityAged(old.receipt.promptResultIdentity)
	})
	if err == nil && m.refusal == nil {
		if !slices.Contains(m.normalResults, id) {
			m.normalResults = slices.DeleteFunc(m.normalResults, m.resultIdentityAged)
			m.normalResults = append(m.normalResults, id)
		}
		return
	}
	a := resultAccounting(m.claim)
	r.providerApplied = r.providerApplied || a.providerRun != r.before.providerRun
	r.retriesApplied = a.retries != r.before.retries
	r.failuresApplied = a.sendFailures > r.before.sendFailures
	r.confirmationApplied = r.receipt.confirmed && !a.confirmedAt.IsZero()
	m.unfinishedResults = append(m.unfinishedResults, r)
}

func (m *Machine) normalResultWritten(c *Claim, d *Delivery, err error) {
	if err != nil && (writeFailureOf(err) == WriteRefused || errors.Is(err, errWritesWait)) {
		return
	}
	for _, unfinished := range m.unfinishedResults {
		if unfinished.receipt.holds(m.claim) {
			unfinished.written(c, d, m.claim, err)
		}
	}
	for _, held := range m.resultReceipts {
		if held.phase != resultFinished && held.ordinary != nil && held.holds(m.claim) {
			held.ordinary.written(c, d, m.claim, err)
		}
	}
	r := m.ordinaryResult
	if r == nil {
		return
	}
	memory := resultAccounting(m.claim)
	r.providerApplied = r.providerApplied || memory.providerRun != r.before.providerRun
	r.retriesApplied = memory.retries != r.before.retries
	r.failuresApplied = memory.sendFailures > r.before.sendFailures
	r.confirmationApplied = r.receipt.confirmed && !memory.confirmedAt.IsZero()
	r.written(c, d, m.claim, err)
}

func appendAccounting(writes []normalResultWrite, next normalResultWrite) []normalResultWrite {
	if len(writes) == 0 || writes[len(writes)-1] != next {
		return append(writes, next)
	}
	return writes
}

func (r *normalPromptResult) written(c *Claim, d *Delivery, live Claim, err error) {
	memory := resultAccounting(live)
	if c != nil && c.Generation == r.receipt.generation && c.Session == r.receipt.session &&
		resultAccounting(*c).sameClaim(memory) {
		if err == nil {
			r.providerStored = r.providerStored || r.providerApplied
			r.silenceStored = r.silenceStored || r.silenceApplied
			r.claimWrites = nil
		} else {
			r.claimWrites = appendAccounting(r.claimWrites, normalResultWrite{
				accounting: resultAccounting(*c), provider: r.providerApplied, silence: r.silenceApplied})
		}
	}
	if d != nil && d.ID == r.receipt.delivery && resultAccounting(Claim{Pending: d}).sameDelivery(memory) {
		if err == nil {
			r.retriesStored = r.retriesStored || r.retriesApplied
			r.failuresStored = r.failuresStored || r.failuresApplied
			r.confirmationStored = r.confirmationStored || r.confirmationApplied
			r.deliveryWrites = nil
		} else {
			r.deliveryWrites = appendAccounting(r.deliveryWrites, normalResultWrite{
				accounting: resultAccounting(Claim{Pending: d}), retries: r.retriesApplied,
				failures: r.failuresApplied, confirmation: r.confirmationApplied})
		}
	}
}

func (r *normalPromptResult) committed(c *Claim, d *Delivery) {
	if c != nil && c.Generation == r.receipt.generation && c.Session == r.receipt.session {
		a := resultAccounting(*c)
		for _, b := range r.claimWrites {
			if a.sameClaim(b.accounting) {
				r.providerStored = r.providerStored || b.provider
				r.silenceStored = r.silenceStored || b.silence
				break
			}
		}
	}
	if d == nil || d.ID != r.receipt.delivery {
		return
	}
	a := resultAccounting(Claim{Pending: d})
	for _, b := range r.deliveryWrites {
		if a.sameDelivery(b.accounting) {
			r.retriesStored = r.retriesStored || b.retries
			r.failuresStored = r.failuresStored || b.failures
			r.confirmationStored = r.confirmationStored || b.confirmation
			break
		}
	}
}

func (r *normalPromptResult) reconcile(row Claim) {
	r.committed(&row, row.Pending)
	r.claimWrites, r.deliveryWrites = nil, nil
	r.providerApplied, r.retriesApplied, r.failuresApplied, r.confirmationApplied, r.silenceApplied = false, false, false, false, false
	if !r.providerStored {
		r.receipt.notice = nil
	}
	r.receipt.confirmed = r.confirmationStored
}

func (a promptAccounting) sameClaim(b promptAccounting) bool {
	return a.promptFailures == b.promptFailures && a.promptRetires == b.promptRetires &&
		a.providerRun == b.providerRun && a.sessionAgent == b.sessionAgent
}

func (a promptAccounting) sameDelivery(b promptAccounting) bool {
	return a.answeredFailures == b.answeredFailures && a.sendFailures == b.sendFailures &&
		a.retries == b.retries && a.confirmedAt.Equal(b.confirmedAt) && a.ran == b.ran &&
		a.deliveredAt.Equal(b.deliveredAt) && a.markedBy == b.markedBy && a.prompted == b.prompted &&
		a.lastSendFailureAt.Equal(b.lastSendFailureAt) && a.lastSendError == b.lastSendError
}

func resultAccounting(c Claim) promptAccounting {
	a := promptAccounting{sessionAgent: string(c.SessionAgent), promptFailures: c.Budgets.PromptFailures,
		promptRetires: c.Budgets.PromptRetires, providerRun: c.ProviderErrorRun}
	if p := c.Pending; p != nil {
		a.answeredFailures, a.sendFailures, a.retries = p.AnsweredFailures, p.SendFailures, p.ProviderErrorRetries
		a.confirmedAt, a.ran = p.ConfirmedAt.Truncate(time.Microsecond), p.Ran
		a.deliveredAt, a.markedBy = p.DeliveredAt.Truncate(time.Microsecond), p.MarkedBy
		a.prompted = p.Prompted
		a.lastSendFailureAt, a.lastSendError = p.LastSendFailureAt.Truncate(time.Microsecond), p.LastSendError
	}
	return a
}

func (a *promptAccountingCursor) committed(c Claim) bool {
	before, after, stored := a.before, a.after, resultAccounting(c)
	return (before.promptFailures == after.promptFailures || stored.promptFailures == after.promptFailures) &&
		(before.promptRetires == after.promptRetires || stored.promptRetires == after.promptRetires) &&
		(before.providerRun == after.providerRun || stored.providerRun == after.providerRun) &&
		(before.answeredFailures == after.answeredFailures || stored.answeredFailures == after.answeredFailures) &&
		(before.sendFailures == after.sendFailures || stored.sendFailures == after.sendFailures) &&
		(before.retries == after.retries || stored.retries == after.retries) &&
		(before.confirmedAt.Equal(after.confirmedAt) || stored.confirmedAt.Equal(after.confirmedAt)) &&
		(before.deliveredAt.Equal(after.deliveredAt) || stored.deliveredAt.Equal(after.deliveredAt)) &&
		(before.markedBy == after.markedBy || stored.markedBy == after.markedBy) &&
		(before.prompted == after.prompted || stored.prompted == after.prompted) &&
		(before.ran == after.ran || stored.ran == after.ran) &&
		(before.sessionAgent == after.sessionAgent || stored.sessionAgent == after.sessionAgent)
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

func (m *Machine) retainPromptResult(result StreamPromptResult, arrival *publishedView) bool {
	id, valid := m.promptResultIdentity(result, arrival)
	if !valid {
		return false
	}
	deferred := arrival.readEpisode%2 != 0 || arrival.readEpisode != m.readEpisode || m.hasPromptResults()
	for _, held := range m.resultReceipts {
		if held.promptResultIdentity == id {
			return true
		}
	}
	if slices.Contains(m.normalResults, id) {
		return deferred
	}
	if i := m.issuedAt(id.delivery, id.send); id.send != "" && i >= 0 && m.issued[i].ResultApplied {
		return true
	}
	if deferred {
		m.receivePromptResult(result, arrival)
		return true
	}
	return false
}

func (m *Machine) resultIdentityAged(id promptResultIdentity) bool {
	if id.send != "" {
		return !slices.ContainsFunc(m.issued, func(s issuedSend) bool {
			return s.delivery == id.delivery && s.Request == id.send && s.Generation == id.generation
		})
	}
	return m.lastSend == nil || m.lastSend.request != id.legacySend
}

func (m *Machine) receivePromptResult(result StreamPromptResult, arrival *publishedView) {
	id, valid := m.promptResultIdentity(result, arrival)
	if !valid || slices.Contains(m.normalResults, id) {
		return
	}
	for _, held := range m.resultReceipts {
		if held.promptResultIdentity == id {
			return
		}
	}
	if result.SendID != "" {
		i := m.issuedAt(result.DeliveryID, result.SendID)
		if i < 0 || m.issued[i].ResultApplied {
			return
		}
	}
	if i := slices.IndexFunc(m.unfinishedResults, func(r *normalPromptResult) bool {
		return r.receipt.promptResultIdentity == id
	}); i >= 0 {
		normal := m.unfinishedResults[i]
		normal.receipt.ordinary = normal
		m.resultReceipts = append(m.resultReceipts, &normal.receipt)
		m.unfinishedResults = slices.Delete(m.unfinishedResults, i, i+1)
		return
	}
	r := m.promptResultReceipt(result, arrival, id)
	m.resultReceipts = slices.DeleteFunc(m.resultReceipts, func(held *promptResultReceipt) bool {
		return held.phase == resultFinished && m.resultIdentityAged(held.promptResultIdentity)
	})
	m.resultReceipts = append(m.resultReceipts, &r)
}

func (m *Machine) promptResultReceipt(result StreamPromptResult, arrival *publishedView, id promptResultIdentity) promptResultReceipt {
	r := promptResultReceipt{promptResultIdentity: id, result: result, task: arrival.Pending, outcome: result.Outcome}
	r.carried, r.waited = m.carried, m.waitedOutOf(result.DeliveryID)
	if !result.AgentInvoked {
		switch r.outcome {
		case runtime.OutcomeUnrecognised, runtime.OutcomePromptRefused, runtime.OutcomeNoTurnRun:
			if arrival.State == StateWorking {
				r.outcome = runtime.OutcomeAgentBusy
			}
		}
	}
	r.news, r.acknowledged = m.promptNews(result.DeliveryID)
	return r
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

func (m *Machine) observePromptWrite(c *Claim, d *Delivery, write func(context.Context) error) func(context.Context) error {
	return func(ctx context.Context) error {
		err := write(ctx)
		if c == nil {
			m.normalResultWritten(nil, d, err)
		} else {
			m.promptResultCheckpointWritten(*c, d, err)
		}
		return err
	}
}

func (m *Machine) promptResultCheckpointWritten(c Claim, d *Delivery, err error) {
	m.normalResultWritten(&c, d, err)
	if d == nil || err != nil && (writeFailureOf(err) == WriteRefused || errors.Is(err, errWritesWait)) {
		return
	}
	c.Pending = d
	for _, r := range m.resultReceipts {
		if r.phase != resultApplied || r.result.SendID != "" || !r.holds(c) {
			continue
		}
		cursor := promptAccountingCursor{before: r.accountingBefore, after: resultAccounting(c)}
		if len(r.legacyAccounting) == 0 || r.legacyAccounting[len(r.legacyAccounting)-1] != cursor {
			r.legacyAccounting = append(r.legacyAccounting, cursor)
		}
	}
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
	for _, r := range m.unfinishedResults {
		if r.receipt.holds(row) {
			r.reconcile(row)
		}
	}
	for _, r := range m.resultReceipts {
		if !r.holds(row) {
			r.phase = resultFinished
			continue
		}
		if r.phase == resultFinished {
			continue
		}
		r.retryArmed = false
		if r.ordinary != nil {
			r.ordinary.reconcile(row)
		}
		if r.phase != resultApplied {
			continue
		}
		committed := r.deleted && row.Pending == nil && (r.result.AgentInvoked || row.Budgets.PromptFailures == 0)
		if p := row.Pending; p != nil && p.ID == r.result.DeliveryID {
			if r.result.SendID == "" {
				committed = slices.ContainsFunc(r.legacyAccounting, func(a promptAccountingCursor) bool { return a.committed(row) })
			} else {
				committed = slices.ContainsFunc(p.IssuedSends, func(s IssuedSend) bool {
					return s.Request == r.result.SendID && s.Generation == r.generation && s.ResultApplied
				})
			}
		}
		if committed {
			r.phase = resultAccounted
			continue
		}
		r.phase = resultReceived
		if r.ordinary == nil || !r.ordinary.providerStored {
			r.notice = nil
		}
		r.confirmed = r.ordinary != nil && r.ordinary.confirmationStored
		r.legacyAccounting = nil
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
		m.rejectBusyQuestion(r)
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
	if r.result.SendID == "" {
		r.accountingBefore = resultAccounting(m.claim)
	}
	result, p := r.result, m.claim.Pending
	if p == nil {
		if !result.AgentInvoked && (r.ordinary == nil || !r.ordinary.silenceStored) {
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
		if r.ordinary == nil || !r.ordinary.silenceStored {
			m.endSilentRun()
		}
		m.forgetOutstanding()
		m.waitedOut = waitedOut{}
		m.recordSessionAgentMemory(p)
		if result.Error != "" {
			turn := providerErrorTurn{
				status: result.HTTPStatus, code: result.Code, model: result.Model,
				beforeCleanTurn: result.TurnSequence != 0 && m.cleanTurnAfter(TurnOutcome{Generation: r.generation, Sequence: result.TurnSequence}),
				line:            "supervise: the turn this task's prompt ran ended in a provider error; the task is kept and sent again",
				attrs:           []any{"delivery", result.DeliveryID, "retryable", result.Retryable, "provider", result.Provider, "code", result.Code},
				next:            fmt.Sprintf("the daemon keeps the task and sends it again every %s at most", promptRetryMax),
			}
			if r.ordinary != nil && r.ordinary.providerStored {
				turn.beforeCleanTurn = true
			}
			class, notice := m.applyProviderError(turn)
			if notice != nil {
				r.notice = notice
			}
			m.disarm(TimerTurn)
			m.answeredBusy = ""
			if r.ordinary == nil || !r.ordinary.retriesStored {
				m.takeBackPendingMemory(taskRead)
			}
			if class.fails == "" && (r.ordinary == nil || !r.ordinary.retriesStored) {
				m.prepareProviderRetry(class.cause)
			}
		} else {
			m.ranTask = p.ID
			if m.claim.EndedWork.SentAgain == p.ID {
				m.claim.EndedWork.SentAgain = ""
			}
			if !m.refusedTurnAfter(result.TurnSequence) && (r.ordinary == nil || !r.ordinary.providerStored) {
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
	if !r.turnEndedAt.IsZero() {
		r.busy, r.afterTurn = false, true
	}
	if m.unansweredPrompt.delivery == result.DeliveryID {
		m.unansweredPrompt = unansweredSend{}
	}
	if i := m.resultSendAt(r); result.SendID != "" && i >= 0 {
		m.issued[i].ResultApplied = true
	}
	r.phase = resultApplied
	m.rejectBusyQuestion(r)
}

func (m *Machine) rejectBusyQuestion(r *promptResultReceipt) {
	if !r.result.AgentInvoked && r.outcome == runtime.OutcomeAgentBusy && r.holds(m.claim) &&
		m.claim.State != StateWorking {
		m.askFirst = false
	}
}

func (m *Machine) applyNoTurnResult(ctx context.Context, r *promptResultReceipt, memoryOnly bool) {
	result, p := r.result, m.claim.Pending
	a, repeat := m.answerOf(result.DeliveryID, result.SendID)
	if repeat {
		if r.ordinary != nil {
			if !r.ordinary.silenceStored {
				m.endSilentRun()
			}
			r.answerFailed, r.answerIssued = r.outcome != runtime.OutcomeAgentBusy, true
		}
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
		if a.failed && (r.ordinary == nil || !r.ordinary.failuresStored) {
			p.failedSend(m.deps.Clock.Now(), storetext.FarSideError(result.Error))
		}
		if !m.awaitsResult() {
			m.takeBackPendingMemory(a.failed)
		}
		m.disownTurn()
		r.busy = !a.failed
	}
	if r.ordinary != nil && r.ordinary.failuresStored {
		a.why = ""
	}
	a.silenceStored = r.ordinary != nil && r.ordinary.silenceStored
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
	err := m.write(ctx, m.observePromptWrite(&c, pending, m.withOwedEvents(func(ctx context.Context) error {
		if pending == nil {
			return m.deps.Store.PutClaim(ctx, c)
		}
		return m.deps.Store.PutClaimAndDelivery(ctx, c, *pending)
	})))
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
	if !r.turnEndedAt.IsZero() && m.claim.State == StateWorking && !m.claim.LastTurnStart.After(r.turnEndedAt) {
		m.endTurn()
		m.claim.State, m.claim.LastTurnEnd = StateIdle, r.turnEndedAt
		m.askFirst, m.busyTurn = false, false
		if err := m.persist(ctx); err != nil {
			return err
		}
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
			if err := m.tellAnsweredFailures(ctx); err != nil {
				return err
			}
		}
		if !r.turnEndedAt.IsZero() || r.afterTurn {
			return m.afterTurn(ctx)
		}
		if r.busy {
			m.rejectBusyQuestion(r)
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
	if !m.takesPromptResults(m.Deciding()) {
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

func (m *Machine) takesPromptResults(ev Event) bool {
	if asksAnEnd(ev) {
		return true
	}
	timer, ok := ev.(Timer)
	return ok && timer.Kind == TimerSuspend && m.hasPromptResults()
}

func (m *Machine) heldEventAnswer(ev Event, cause error) (bool, error) {
	if _, request := requestName(ev); request {
		if cause != nil {
			return false, cause
		}
		until, waits := m.writesWait()
		if !waits {
			until = m.deps.Clock.Now().Add(m.deps.Timeouts.Probe)
		}
		return false, wait.Until(until, "the claim waits for received prompt-result accounting before this request can run")
	}
	if _, timer := ev.(Timer); timer {
		m.deferPromptResultTimer(ev)
		return false, cause
	}
	return m.refusal == nil, cause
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
			if now := m.deps.Clock.Now(); !now.Before(at) {
				at = now.Add(m.deps.Timeouts.Probe)
			}
			m.armAt(TimerSuspend, at, "")
		}
		return
	}
}

func (m *Machine) promptResultsTurnEnded() {
	if _, ended := m.Deciding().(StreamTurnEnd); !ended {
		return
	}
	for _, r := range m.resultReceipts {
		if r.phase != resultFinished && r.holds(m.claim) {
			r.turnEndedAt, r.busy, r.afterTurn = m.deps.Clock.Now(), false, true
		}
	}
}

func (m *Machine) promptResultConfirmationUnwritten(delivery string) bool {
	for _, r := range m.resultReceipts {
		if r.delivery == delivery && r.phase == resultApplied && r.confirmed &&
			(r.ordinary == nil || !r.ordinary.confirmationStored) {
			return true
		}
	}
	return false
}
