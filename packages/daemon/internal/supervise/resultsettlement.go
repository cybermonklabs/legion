package supervise

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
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
	cut              bool
	processReleased  bool
	deleted          bool
	retryAt          time.Time
	retryArmed       bool
	notice           *providerErrorNotice
	noticeTold       bool
	origin           *promptResultOrigin
	turnEndedAt      time.Time
}

type promptResultArrival struct {
	view  *publishedView
	id    promptResultIdentity
	send  IssuedSend
	valid bool
}

func (m *Machine) arrivePromptResult(result StreamPromptResult) promptResultArrival {
	view := m.view.Load()
	arrival := promptResultArrival{view: view}
	generation := result.Generation
	if generation == 0 {
		generation = view.Generation
	}
	if generation != view.Generation || view.Locator == nil || view.Pending == nil ||
		view.Pending.ID != result.DeliveryID {
		return arrival
	}
	arrival.id = promptResultIdentity{generation: generation, incarnation: view.Locator.Incarnation,
		session: view.Session, delivery: result.DeliveryID, send: result.SendID}
	if result.SendID == "" {
		arrival.id.legacySend, arrival.valid = view.resultSend, true
		return arrival
	}
	for _, send := range view.Pending.IssuedSends {
		if send.Request == result.SendID && send.Generation == generation {
			arrival.send, arrival.valid = send, true
			break
		}
	}
	return arrival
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

type promptResultStages uint16

const (
	resultSilence promptResultStages = 1 << iota
	resultProvider
	resultRetry
	resultFailure
	resultAnswer
	resultConfirmation
	resultRan
	resultCheckpoint
)

const (
	resultClaimStages    = resultSilence | resultProvider
	resultDeliveryStages = resultRetry | resultFailure | resultAnswer | resultConfirmation | resultRan
)

var errResultHistoryFull = errors.New("supervise: unfinished prompt results fill the issued-send history")

type promptResultWrite struct {
	accounting                          promptAccounting
	claim, delivery                     promptResultStages
	claimSuperseded, deliverySuperseded promptResultStages
	claimPresent, deliveryPresent       bool
	deliveryCovered                     promptResultStages
	checkpoint                          bool
}

type promptResultOrigin struct {
	receipt            promptResultReceipt
	order              uint64
	required           promptResultStages
	applied            promptResultStages
	stored             promptResultStages
	superseded         promptResultStages
	supersessionStored promptResultStages
	writes             []promptResultWrite
	confirmationAt     time.Time
}

type promptWriteOrigin struct {
	origin *promptResultOrigin
	write  promptResultWrite
}

func (m *Machine) beginNormalResult(result StreamPromptResult, arrival promptResultArrival) *promptResultOrigin {
	if !arrival.valid || m.replaced == result.DeliveryID {
		return nil
	}
	m.resultSeq++
	r := &promptResultOrigin{receipt: m.promptResultReceipt(result, arrival), order: m.resultSeq}
	if result.AgentInvoked {
		if result.Error == "" {
			if !m.claim.Pending.Ran {
				r.required = resultRan
			}
			if !m.refusedTurnAfter(result.TurnSequence) {
				r.required |= resultProvider
			}
			if m.claim.Pending.ConfirmedAt.IsZero() {
				r.required |= resultConfirmation | resultSilence
			}
		} else {
			if result.TurnSequence == 0 || !m.cleanTurnAfter(TurnOutcome{Generation: arrival.id.generation, Sequence: result.TurnSequence}) {
				r.required = resultProvider
			}
			if classifyProviderError(result.HTTPStatus, result.Code).fails == "" {
				r.required |= resultRetry
			}
		}
	}
	r.receipt.origin = r
	return r
}

func (m *Machine) finishNormalResult(r *promptResultOrigin, err error) {
	if r == nil {
		return
	}
	id := r.receipt.promptResultIdentity
	m.unfinishedResults = slices.DeleteFunc(m.unfinishedResults, func(old *promptResultOrigin) bool {
		return old == r || old.receipt.promptResultIdentity == id || m.resultIdentityAged(old.receipt.promptResultIdentity)
	})
	if err == nil && m.refusal == nil && !r.accountingOwed() {
		if !slices.Contains(m.normalResults, id) {
			m.normalResults = slices.DeleteFunc(m.normalResults, m.resultIdentityAged)
			m.normalResults = append(m.normalResults, id)
		}
		return
	}
	m.unfinishedResults = append(m.unfinishedResults, r)
}

func (r *promptResultOrigin) accountingOwed() bool {
	return r.required&^r.resolved() != 0
}

func (r *promptResultOrigin) resolved() promptResultStages {
	return r.stored | r.supersessionStored
}

func (m *Machine) resultStage(stage promptResultStages) {
	if r := m.ordinaryResult; r != nil {
		r.required |= stage
		r.superseded &^= stage
		r.applied |= stage
	}
}

func (m *Machine) invalidateResultStages(delivery string, stages promptResultStages) {
	invalidate := func(r *promptResultOrigin) {
		if r == nil || delivery != "" && r.receipt.delivery != delivery ||
			m.ordinaryResult != nil && r.order > m.ordinaryResult.order {
			return
		}
		r.superseded |= r.required & stages
		r.applied &^= stages
		if stages&resultConfirmation != 0 {
			r.receipt.confirmed = r.stored&resultConfirmation != 0
		}
	}
	invalidate(m.ordinaryResult)
	for _, r := range m.unfinishedResults {
		invalidate(r)
	}
	for _, r := range m.resultReceipts {
		invalidate(r.origin)
	}
}

func (m *Machine) promptWrite(c *Claim, d *Delivery, claimStages, deliveryStages promptResultStages) []promptWriteOrigin {
	var origins []promptWriteOrigin
	include := func(r *promptResultOrigin) {
		if r == nil || !r.receipt.holds(m.claim) || slices.ContainsFunc(origins, func(o promptWriteOrigin) bool { return o.origin == r }) {
			return
		}
		w := promptResultWrite{}
		if c != nil && c.Generation == r.receipt.generation && c.Session == r.receipt.session {
			w.accounting = resultAccounting(*c)
			w.claimPresent = true
			w.claim = r.applied & claimStages
			w.claimSuperseded = r.superseded & claimStages
		}
		if d != nil && d.ID == r.receipt.delivery {
			a := resultAccounting(Claim{Pending: d})
			w.deliveryPresent = true
			w.deliveryCovered = deliveryStages
			w.accounting.answeredFailures, w.accounting.sendFailures, w.accounting.retries = a.answeredFailures, a.sendFailures, a.retries
			w.accounting.confirmedAt, w.accounting.ran = a.confirmedAt, a.ran
			w.accounting.deliveredAt, w.accounting.markedBy, w.accounting.prompted = a.deliveredAt, a.markedBy, a.prompted
			w.accounting.lastSendFailureAt, w.accounting.lastSendError = a.lastSendFailureAt, a.lastSendError
			w.delivery = r.applied & deliveryStages
			w.deliverySuperseded = r.superseded & deliveryStages
			if a.confirmedAt.IsZero() || !a.confirmedAt.Equal(r.confirmationAt) {
				w.delivery &^= resultConfirmation
			}
		}
		if c != nil && c.Generation == r.receipt.generation && c.Session == r.receipt.session &&
			r.applied&resultCheckpoint != 0 && (d != nil && d.ID == r.receipt.delivery || d == nil && r.receipt.deleted) {
			w.checkpoint = true
		}
		if w.claimPresent || w.deliveryPresent {
			origins = append(origins, promptWriteOrigin{origin: r, write: w})
		}
	}
	for _, r := range m.unfinishedResults {
		include(r)
	}
	for _, r := range m.resultReceipts {
		if r.phase != resultFinished {
			include(r.origin)
		}
	}
	include(m.ordinaryResult)
	return origins
}

func promptWriteUncertain(err error) bool {
	return errors.Is(err, pg.ErrCommitOutcomeUnknown) ||
		err != nil && !errors.Is(err, errWritesWait) && writeFailureOf(err) != WriteRefused
}

func promptWriteWritten(origins []promptWriteOrigin, err error) {
	if err != nil && !promptWriteUncertain(err) {
		return
	}
	for _, o := range origins {
		r, w := o.origin, o.write
		if err == nil {
			r.stored |= w.claim | w.delivery
			r.supersessionStored |= w.claimSuperseded | w.deliverySuperseded
			if w.checkpoint {
				r.stored |= resultCheckpoint
			}
			for i := range r.writes {
				old := &r.writes[i]
				if w.deliveryPresent {
					old.delivery &^= w.deliveryCovered
					old.deliverySuperseded &^= w.deliveryCovered
					old.checkpoint = false
				}
				if w.claimPresent {
					old.claim, old.claimSuperseded, old.claimPresent = 0, 0, false
					old.checkpoint = false
				}
				if w.deliveryPresent && w.deliveryCovered == resultDeliveryStages {
					old.deliveryPresent = false
				}
			}
		} else if !slices.Contains(r.writes, w) {
			r.writes = append(r.writes, w)
		}
	}
}

func (r *promptResultOrigin) reconcile(row Claim) {
	a := resultAccounting(row)
	for _, w := range r.writes {
		claim := w.claimPresent && a.sameClaim(w.accounting)
		delivery := w.deliveryPresent && row.Pending != nil && row.Pending.ID == r.receipt.delivery && a.sameDelivery(w.accounting)
		if claim {
			r.stored |= w.claim
			r.supersessionStored |= w.claimSuperseded
		}
		if delivery {
			r.stored |= w.delivery
			r.supersessionStored |= w.deliverySuperseded
		}
		keyed := r.receipt.send != ""
		marked := row.Pending != nil && slices.ContainsFunc(row.Pending.IssuedSends, func(s IssuedSend) bool {
			return s.Request == r.receipt.send && s.Generation == r.receipt.generation && s.ResultApplied
		})
		if w.checkpoint && claim && (delivery && (!keyed || marked) || r.receipt.deleted && row.Pending == nil) {
			r.stored |= resultCheckpoint
		}
	}
	r.writes, r.applied, r.superseded = nil, 0, 0
	if r.stored&resultProvider == 0 {
		r.receipt.notice = nil
	}
	r.receipt.confirmed = r.stored&resultConfirmation != 0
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

func (m *Machine) retainPromptResult(result StreamPromptResult, arrival promptResultArrival) bool {
	id := arrival.id
	if !arrival.valid || m.replaced == result.DeliveryID {
		return false
	}
	deferred := arrival.view.readEpisode%2 != 0 || arrival.view.readEpisode != m.readEpisode || m.hasPromptResults()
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

func (m *Machine) receivePromptResult(result StreamPromptResult, arrival promptResultArrival) {
	id := arrival.id
	if !arrival.valid || m.replaced == result.DeliveryID || slices.Contains(m.normalResults, id) {
		return
	}
	for _, held := range m.resultReceipts {
		if held.promptResultIdentity == id {
			return
		}
	}
	if result.SendID != "" {
		i := m.issuedAt(result.DeliveryID, result.SendID)
		if arrival.send.ResultApplied || i >= 0 && m.issued[i].ResultApplied {
			return
		}
		if i < 0 {
			m.issued = append(m.issued, issuedSend{delivery: id.delivery, IssuedSend: arrival.send})
		}
	}
	if i := slices.IndexFunc(m.unfinishedResults, func(r *promptResultOrigin) bool {
		return r.receipt.promptResultIdentity == id
	}); i >= 0 {
		normal := m.unfinishedResults[i]
		at := slices.IndexFunc(m.resultReceipts, func(r *promptResultReceipt) bool { return r.origin.order > normal.order })
		if at < 0 {
			at = len(m.resultReceipts)
		}
		m.resultReceipts = slices.Insert(m.resultReceipts, at, &normal.receipt)
		m.unfinishedResults = slices.Delete(m.unfinishedResults, i, i+1)
		m.rejectBusyQuestion(&normal.receipt)
		m.issued = m.capIssued(m.issued)
		return
	}
	m.resultSeq++
	origin := &promptResultOrigin{receipt: m.promptResultReceipt(result, arrival), order: m.resultSeq}
	origin.receipt.origin = origin
	m.resultReceipts = slices.DeleteFunc(m.resultReceipts, func(held *promptResultReceipt) bool {
		return held.phase == resultFinished && m.resultIdentityAged(held.promptResultIdentity)
	})
	m.resultReceipts = append(m.resultReceipts, &origin.receipt)
	m.rejectBusyQuestion(&origin.receipt)
	m.issued = m.capIssued(m.issued)
}

func (m *Machine) promptResultReceipt(result StreamPromptResult, arrival promptResultArrival) promptResultReceipt {
	r := promptResultReceipt{promptResultIdentity: arrival.id, result: result, task: arrival.view.Pending, outcome: result.Outcome}
	r.carried, r.waited = m.carried, m.waitedOutOf(result.DeliveryID)
	if !result.AgentInvoked {
		switch r.outcome {
		case runtime.OutcomeUnrecognised, runtime.OutcomePromptRefused, runtime.OutcomeNoTurnRun:
			if arrival.view.State == StateWorking {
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
	origins := m.promptWrite(c, d, resultClaimStages, resultDeliveryStages)
	observe := func(err error) { promptWriteWritten(origins, err) }
	return m.withOwedEvents(write, observe)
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
		r.origin.reconcile(row)
		if r.phase != resultApplied {
			continue
		}
		committed := r.origin.stored&resultCheckpoint != 0
		if p := row.Pending; p != nil && p.ID == r.result.DeliveryID && r.result.SendID != "" {
			committed = slices.ContainsFunc(p.IssuedSends, func(s IssuedSend) bool {
				return s.Request == r.result.SendID && s.Generation == r.generation && s.ResultApplied
			})
		}
		if committed {
			r.phase = resultAccounted
			continue
		}
		r.phase = resultReceived
		r.confirmed = r.origin.stored&resultConfirmation != 0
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

func (m *Machine) cutPromptResult(r *promptResultReceipt) {
	p := m.claim.Pending
	if !r.cut || !r.result.AgentInvoked || r.result.Error != "" || p == nil || p.ID != r.delivery {
		return
	}
	m.takeBackConfirmation(p)
	p.Interrupted = true
}

func (m *Machine) applyPromptResult(ctx context.Context, r *promptResultReceipt, memoryOnly bool) {
	previous := m.ordinaryResult
	m.ordinaryResult = r.origin
	defer func() { m.ordinaryResult = previous }()
	result, p := r.result, m.claim.Pending
	if p == nil {
		if r.origin.resolved()&resultSilence == 0 {
			m.endSilentRun()
		}
		if result.AgentInvoked && r.origin.resolved()&resultProvider == 0 {
			if result.Error == "" && !m.refusedTurnAfter(result.TurnSequence) {
				m.providerErrorRunOver("supervise: a received clean result ends the provider-error run")
			} else if result.Error != "" {
				_, r.notice = m.applyProviderError(providerErrorTurn{
					status: result.HTTPStatus, code: result.Code, model: result.Model,
					beforeCleanTurn: result.TurnSequence != 0 && m.cleanTurnAfter(TurnOutcome{Generation: r.generation, Sequence: result.TurnSequence}),
				})
			}
		}
		m.resultStage(resultCheckpoint)
		r.phase = resultApplied
		return
	}
	m.completedTask = ""
	if !result.AgentInvoked {
		m.applyNoTurnResult(ctx, r, memoryOnly)
	} else {
		m.noteSendAnswered(taskAnswer{delivery: result.DeliveryID, request: result.SendID}, false)
		if r.origin.resolved()&resultSilence == 0 {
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
			if (r.origin.resolved()|r.origin.superseded)&resultProvider != 0 {
				turn.beforeCleanTurn = true
			}
			class, notice := m.applyProviderError(turn)
			if notice != nil {
				r.notice = notice
			}
			m.disarm(TimerTurn)
			m.answeredBusy = ""
			if r.origin.stored&resultRetry == 0 {
				m.takeBackPendingMemory(taskRead)
			}
			if class.fails == "" && r.origin.stored&resultRetry == 0 {
				m.prepareProviderRetry(class.cause)
			}
		} else {
			m.ranTask = p.ID
			if m.claim.EndedWork.SentAgain == p.ID {
				m.claim.EndedWork.SentAgain = ""
			}
			if !m.refusedTurnAfter(result.TurnSequence) && (r.origin.resolved()|r.origin.superseded)&resultProvider == 0 {
				m.providerErrorRunOver("supervise: a turn of this task ended with no provider error; the run of provider errors is over", "delivery", result.DeliveryID)
			}
			if p.ConfirmedAt.IsZero() && r.origin.supersessionStored&resultConfirmation == 0 && !r.cut {
				news := r.news
				if !r.acknowledged {
					news = m.acknowledgedNews(p)
				}
				m.confirmCarryingMemory(news, r.carried)
				r.confirmed = true
			}
			p.Ran = true
			m.resultStage(resultRan)
		}
	}
	m.cutPromptResult(r)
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
	m.resultStage(resultCheckpoint)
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
		if r.origin.resolved()&resultSilence == 0 {
			m.endSilentRun()
		}
		r.answerFailed, r.answerIssued = r.outcome != runtime.OutcomeAgentBusy, true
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
		if a.failed && r.origin.resolved()&resultFailure == 0 {
			p.failedSend(m.deps.Clock.Now(), storetext.FarSideError(result.Error))
			m.resultStage(resultFailure)
		}
		if !m.awaitsResult() {
			m.takeBackPendingMemory(a.failed)
		}
		m.disownTurn()
		r.busy = !a.failed
	}
	if r.origin.resolved()&resultFailure != 0 {
		a.why = ""
	}
	a.silenceStored = r.origin.resolved()&resultSilence != 0
	if r.origin.stored&resultAnswer != 0 {
		a.issued = false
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
	var over bool
	err := m.write(ctx, m.observePromptWrite(&c, pending, func(ctx context.Context) (err error) {
		if pending == nil {
			over, err = m.deps.Store.PutClaim(ctx, c)
		} else {
			over, err = m.deps.Store.PutClaimAndDelivery(ctx, c, *pending)
		}
		return err
	}))
	method := "PutClaimAndDelivery"
	if pending == nil {
		method = "PutClaim"
	}
	if err != nil {
		return m.claimWriteFailed(method, err)
	}
	m.claim.Over = over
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
		return nil
	}
	m.ranTask = p.ID
	if result.Status == shimwire.PromptStatusCompleted {
		m.completedTask = p.ID
	}
	switch {
	case m.claim.State == StateWorking:
		return m.sendPending(ctx)
	default:
		if err := m.settle(ctx); err != nil {
			return err
		}
		return m.afterTurn(ctx)
	}
}

func (m *Machine) acceptPromptResults(ctx context.Context, cutsTurn bool) {
	for _, r := range m.resultReceipts {
		if r.phase == resultFinished || !r.holds(m.claim) {
			continue
		}
		r.cut = r.cut || cutsTurn
		if r.phase == resultReceived {
			m.applyPromptResult(ctx, r, true)
		} else {
			m.cutPromptResult(r)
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
	request, ending := ev.(RequestEnd)
	return ending && !m.pauseEnded(request) && (m.claim.State != StateWorking || request.CutsTurn || m.deadTurn())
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

func (m *Machine) promptResultsTurnEnded() {
	for _, r := range m.resultReceipts {
		if r.phase != resultFinished && r.holds(m.claim) {
			r.turnEndedAt, r.busy, r.afterTurn = m.deps.Clock.Now(), false, true
		}
	}
}

func (m *Machine) promptResultConfirmationUnwritten(delivery string) bool {
	unwritten := false
	for _, r := range m.resultReceipts {
		if r.delivery != delivery || r.phase == resultFinished {
			continue
		}
		if r.origin.stored&resultConfirmation != 0 || slices.ContainsFunc(r.origin.writes, func(w promptResultWrite) bool {
			return w.delivery&resultConfirmation != 0
		}) {
			return false
		}
		unwritten = unwritten || r.phase == resultApplied && r.confirmed
	}
	for _, r := range m.unfinishedResults {
		if r.receipt.delivery == delivery && (r.stored&resultConfirmation != 0 || slices.ContainsFunc(r.writes, func(w promptResultWrite) bool {
			return w.delivery&resultConfirmation != 0
		})) {
			return false
		}
	}
	return unwritten
}
