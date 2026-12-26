package supervise

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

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
	resultTakeback
)

const (
	resultClaimStages    = resultSilence | resultProvider
	resultDeliveryStages = resultRetry | resultFailure | resultAnswer | resultConfirmation | resultRan | resultTakeback
)

type promptResultWrite struct {
	accounting                          promptAccounting
	claim, delivery                     promptResultStages
	claimSuperseded, deliverySuperseded promptResultStages
	claimPresent, deliveryPresent       bool
	deliveryCovered                     promptResultStages
	overwritten                         promptWriteParts
	excluded                            promptResultStages
	distinct                            promptWriteParts
	checkpoint                          bool
}

type promptWriteParts uint8

const (
	promptWriteClaim promptWriteParts = 1 << iota
	promptWriteDelivery
)

type promptResultOriginKind uint8

const (
	retainedOrigin promptResultOriginKind = iota
	ordinaryOrigin
	accountedOrdinaryOrigin
)

type promptResultOrigin struct {
	receipt            promptResultReceipt
	order              uint64
	required           promptResultStages
	applied            promptResultStages
	provisional        promptResultStages
	stored             promptResultStages
	superseded         promptResultStages
	supersessionStored promptResultStages
	writes             []promptResultWrite
	basis              promptAccounting
	confirmationAt     time.Time
	kind               promptResultOriginKind
}

type promptWriteOrigin struct {
	origin *promptResultOrigin
	write  promptResultWrite
}

func (r *promptResultOrigin) accountingOwed() bool {
	return r.required&^r.resolved() != 0
}

func (r *promptResultOrigin) resolved() promptResultStages {
	return r.stored | r.supersessionStored
}

func (r *promptResultOrigin) deliveryAuthority() bool {
	return (r.superseded|r.supersessionStored)&resultTakeback == 0
}

func (r *promptResultOrigin) needsSilenceReset() bool {
	return r.kind != accountedOrdinaryOrigin && (r.resolved()|r.superseded|r.applied)&resultSilence == 0
}

func (r *promptResultOrigin) wrote(w promptResultWrite) {
	r.stored |= w.claim | w.delivery
	r.supersessionStored |= w.claimSuperseded | w.deliverySuperseded
	if r.kind == ordinaryOrigin && w.claimPresent && w.deliveryPresent && !r.accountingOwed() {
		r.kind = accountedOrdinaryOrigin
	}
}

func (m *Machine) requireResultStages(stages promptResultStages) {
	if r := m.ordinaryResult; r != nil {
		r.required |= stages
	}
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
		owned := r.required
		if r.kind == ordinaryOrigin {
			owned |= resultSilence
		}
		r.superseded |= owned & stages
		r.applied &^= stages
		r.provisional &^= stages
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
			w.claim = (r.applied | r.provisional) & claimStages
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
			w.delivery = (r.applied | r.provisional) & deliveryStages
			w.deliverySuperseded = r.superseded & deliveryStages
			if deliveryStages == resultRan && a.ran && !a.confirmedAt.IsZero() {
				w.deliverySuperseded |= r.superseded & resultTakeback
			}
			if a.confirmedAt.IsZero() || !a.confirmedAt.Equal(r.confirmationAt) {
				w.delivery &^= resultConfirmation
			}
			if a.confirmedAt.IsZero() {
				w.deliverySuperseded &^= resultTakeback
			}
		}
		if c != nil && c.Generation == r.receipt.generation && c.Session == r.receipt.session &&
			r.applied&resultCheckpoint != 0 && (d != nil && d.ID == r.receipt.delivery || d == nil && r.receipt.deleted) {
			w.checkpoint = true
		}
		if w.claimPresent && ((w.claim|w.claimSuperseded)&resultSilence != 0 &&
			(w.accounting.promptFailures != r.basis.promptFailures || w.accounting.promptRetires != r.basis.promptRetires) ||
			(w.claim|w.claimSuperseded)&resultProvider != 0 && w.accounting.providerRun != r.basis.providerRun) {
			w.distinct |= promptWriteClaim
		}
		if w.deliveryPresent && !w.accounting.sameDelivery(r.basis) {
			w.distinct |= promptWriteDelivery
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
			r.wrote(w)
			if w.checkpoint {
				r.stored |= resultCheckpoint
			}
			for i := range r.writes {
				old := &r.writes[i]
				if w.deliveryPresent && w.deliveryCovered == resultDeliveryStages && old.deliveryPresent {
					old.overwritten |= promptWriteDelivery
					old.excluded |= resultDeliveryStages
				}
				if w.claimPresent && old.claimPresent {
					old.overwritten |= promptWriteClaim
					old.excluded |= resultClaimStages
				}
			}
			if w.claimPresent {
				r.basis.promptFailures, r.basis.promptRetires = w.accounting.promptFailures, w.accounting.promptRetires
				r.basis.providerRun, r.basis.sessionAgent = w.accounting.providerRun, w.accounting.sessionAgent
			}
			if w.deliveryPresent && w.deliveryCovered == resultDeliveryStages {
				r.basis.answeredFailures, r.basis.sendFailures, r.basis.retries = w.accounting.answeredFailures, w.accounting.sendFailures, w.accounting.retries
				r.basis.confirmedAt, r.basis.ran = w.accounting.confirmedAt, w.accounting.ran
				r.basis.deliveredAt, r.basis.markedBy, r.basis.prompted = w.accounting.deliveredAt, w.accounting.markedBy, w.accounting.prompted
				r.basis.lastSendFailureAt, r.basis.lastSendError = w.accounting.lastSendFailureAt, w.accounting.lastSendError
			} else if w.deliveryPresent && w.deliveryCovered == resultRan {
				r.basis.ran = w.accounting.ran
			}
		} else if !slices.Contains(r.writes, w) {
			r.writes = append(r.writes, w)
		}
	}
}

func (r *promptResultOrigin) reconcile(row Claim) {
	a := resultAccounting(row)
	r.applied, r.superseded, r.provisional = 0, 0, 0
	kept := r.writes[:0]
	for _, w := range r.writes {
		claim := !w.claimPresent || a.sameClaim(w.accounting)
		delivery := !w.deliveryPresent || row.Pending != nil && row.Pending.ID == r.receipt.delivery && a.sameDelivery(w.accounting)
		if w.deliveryPresent && row.Pending == nil && r.receipt.deleted {
			w.overwritten |= promptWriteDelivery
		}
		if w.overwritten == 0 && claim && delivery {
			keyed := r.receipt.send != ""
			marked := row.Pending != nil && slices.ContainsFunc(row.Pending.IssuedSends, func(s IssuedSend) bool {
				return s.Request == r.receipt.send && s.Generation == r.receipt.generation && s.ResultApplied
			})
			deleted := r.receipt.deleted && row.Pending == nil && !w.deliveryPresent
			if !(w.checkpoint && keyed && w.deliveryPresent && !marked) &&
				(w.distinct != 0 || w.checkpoint && (marked || deleted)) {
				r.wrote(w)
				if w.checkpoint && (delivery && (!keyed || marked) || deleted) {
					r.stored |= resultCheckpoint
				}
			}
		}
		for _, stage := range [...]promptResultStages{resultProvider, resultRetry, resultAnswer, resultFailure} {
			if (w.claim|w.delivery)&stage == 0 || (w.excluded|r.resolved())&stage != 0 {
				continue
			}
			if r.counterIncluded(stage, w.accounting, a, row.Pending != nil) {
				r.provisional |= stage
			} else {
				w.excluded |= stage
			}
		}
		if (w.claim|w.delivery|w.claimSuperseded|w.deliverySuperseded)&^r.resolved() != 0 ||
			w.checkpoint && r.stored&resultCheckpoint == 0 {
			kept = append(kept, w)
		}
	}
	r.writes = kept
	r.basis = a
	if (r.stored|r.provisional)&resultProvider == 0 {
		r.receipt.notice = nil
	}
	r.receipt.confirmed = (r.stored|r.applied)&resultConfirmation != 0
}

func (m *Machine) confirmationTakebackPending(delivery string) bool {
	return delivery != "" && m.takebackOwed == delivery
}

func (r *promptResultOrigin) counterIncluded(stage promptResultStages, written, restored promptAccounting, delivery bool) bool {
	switch stage {
	case resultProvider:
		return r.receipt.result.AgentInvoked && r.receipt.result.Error != "" &&
			written.providerRun == restored.providerRun
	case resultRetry:
		return delivery && written.retries == restored.retries
	case resultAnswer:
		return delivery && written.answeredFailures == restored.answeredFailures
	case resultFailure:
		return delivery && written.sendFailures == restored.sendFailures &&
			written.lastSendFailureAt.Equal(restored.lastSendFailureAt) && written.lastSendError == restored.lastSendError
	}
	return false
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

func (m *Machine) observePromptWrite(c *Claim, d *Delivery, write func(context.Context) error) func(context.Context) error {
	origins := m.promptWrite(c, d, resultClaimStages, resultDeliveryStages)
	takeback := m.takebackOwed
	observe := func(err error) {
		promptWriteWritten(origins, err)
		if err == nil && d != nil && d.ID == takeback && m.takebackOwed == takeback {
			m.takebackOwed = ""
		}
	}
	return m.withOwedEvents(write, observe)
}

func (r *promptResultOrigin) confirmationMayBeStored() bool {
	return r.stored&resultConfirmation != 0 || slices.ContainsFunc(r.writes, func(w promptResultWrite) bool {
		return w.delivery&resultConfirmation != 0
	})
}
