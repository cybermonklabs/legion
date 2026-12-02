package supervise

import (
	"context"
	"errors"
)

// What finishes a taken task (dispatch://INFRA-2811, decision 8): its turn-outcome report.
// A finish bound retries a finish the report decided and the store refused.

// startTakesTurn is the write of a turn's start that is the turn of the pending task's accepted
// take: the claim and the delivery together. The delivery records the turn started
// (TurnStarted) and keeps the take's text, so a take of the number sent again from here on is
// still answered it (answeredFromRecord), and a report that then says this turn was not the
// take's gives the take back its turn with the same text (notTheTakesTurn). The claim it writes
// carries the prompt budgets at zero, which is the reset every turn's start makes (turnStarted,
// R5): the take that came before it reset nothing.
func (m *Machine) startTakesTurn(ctx context.Context) error {
	p := m.claim.Pending
	p.TurnStarted = true
	return m.putTakeAndClaim(ctx)
}

// finishTask finishes the pending task, whose take's turn ran: the delivery retires, the claim
// records the number finished and the session that finished it (Claim.TaskFinished,
// TaskFinishedSession) in the same write, and the value is deleted. by names what finished it,
// for the line: the turn-outcome report that named its number (finishedByReport).
//
// A finish whose retirement the store refused leaves the task pending with its turn over, so the
// end-frame bound is armed again for it, whatever its plugin: the bound that fired, or the report
// that named it, has been spent, nothing else would finish it (settle finishes it in every state
// but ready, idle and working), and no worker sends a report again once it was answered. It is
// armed at once over a ready or idle claim, and over a working one at the end of what it works
// for: the turn running — a report that came ahead of its own turn's end frame — or a compaction
// with no turn under it (compactEnded). So it is armed wherever the report arrived, before a
// bound or after one fired (armEndFrameBoundUnlessArmed: the refusal leaves a finish that bound
// makes, the report's owed or the end frame's). A refusal of the report's own finish leaves that
// finish owed (Machine.finishOwed), so the bound that makes it again finishes by the report,
// whatever the claim's plugin, and each refusal of the bound's own write arms it again, until one
// lands (decision 8 of dispatch://INFRA-2811).
//
// A finish says the take's turn ran with no provider error (a report of one goes to the ladder,
// providerErrored, never here), so it makes final what the take credited of news of the approved
// design: the delivery is marked so (Delivery.Ran) and written before it retires, and that write
// folds the copy into the told rows (the claim store's settleDesignNews), so the retirement, which
// ends the row's credit with the row, ends nothing of it. A write of the mark that fails is a
// finish that failed, owed and made again as a refused retirement is; the mark stands in memory,
// so the delivery is unsaved and the next write of it folds the copy then, and the finish made
// again writes no second mark. A task that carries no copy writes nothing more than it did.
//
// A finish is also the end of a turn the session finished (SessionRun, dispatch://INFRA-2045 R1):
// the take's turn ran with no provider error, so the session's run of ended launches starts again
// in the retirement's own write, and the session is one that has finished a turn. A take's turn
// end finishes no turn of the session by itself (turnEnded): its report says whether it ran clean.
func (m *Machine) finishTask(ctx context.Context, by string) error {
	p := m.claim.Pending
	if p == nil || !p.taken() {
		return nil
	}
	m.claim.SessionRun = SessionRun{TurnFinished: true}
	number, id := p.Number, p.ID
	err := m.creditRan(ctx)
	if err == nil {
		err = m.retireTask(ctx, true)
	}
	if err != nil {
		if by == finishedByReport {
			m.finishOwed = true
		}
		if m.claim.State == StateReady || m.claim.State == StateIdle {
			m.armEndFrameBoundUnlessArmed(id)
		}
		return err
	}
	m.log.Info(taskFinishedLine, "task", number, "by", by)
	m.deleteValue(ctx, number, valueDeletedFinished)
	return nil
}

// creditRan marks the pending task's credit of news of the approved design final (Delivery.Ran)
// and writes the delivery, which folds that credit into the told rows (finishTask says why): only
// for a taken task whose accepted take carried a copy (Delivery.Carried) not yet marked so.
func (m *Machine) creditRan(ctx context.Context) error {
	p := m.claim.Pending
	if p == nil || !p.taken() || len(p.Carried) == 0 || p.Ran {
		return nil
	}
	p.Ran = true
	return m.putPending(ctx)
}

// makeOwedFinish makes the finish a report decided and the store refused (takePhase, waitFinish),
// and answers whether the take was in that phase, with that finish's error: every take-back of a
// take asks it first, and one in that phase is not taken back but finished by that report,
// whichever turn the take awaits, since the report decides, and taken back under its number the
// task would run again. The take-backs that ask it are a newer task's (retirePending), a let-go's
// (interrupted, takeBackUnstarted), one that keeps the process (takeBack, which the compaction
// asks through it too) and the ladder's (takeToLadder). A finish the store refuses again stays
// owed (finishTask), for the end-frame bound or the next decision (settle) to make.
func (m *Machine) makeOwedFinish(ctx context.Context) (owed bool, err error) {
	if m.takePhase() != waitFinish {
		return false, nil
	}
	return true, m.finishTask(ctx, finishedByReport)
}

// finishAtTurnsEnd retries the finish a report decided and the store refused. What the turn's
// end held runs as at the report's own finish. If the finish is no longer owed, the timer does
// nothing.
func finishAtTurnsEnd(m *Machine, ctx context.Context, _ Event) error {
	by, _ := m.overTurnFinish()
	if by == "" {
		return nil
	}
	return m.settleThenAfterTurn(ctx, func() error { return m.finishTask(ctx, by) })
}

// overTurnFinish names the report whose finish the store refused, if any.
func (m *Machine) overTurnFinish() (by string, finishes bool) {
	if m.takePhase() == waitFinish {
		return finishedByReport, true
	}
	return "", false
}

// armEndFrameBound arms the finish bound only for a report whose finish was refused.
func (m *Machine) armEndFrameBound(id string) {
	if _, finishes := m.overTurnFinish(); finishes {
		m.arm(TimerFinish, m.deps.Timeouts.RPC, id)
	}
}

// armEndFrameBoundUnlessArmed arms the end-frame bound (armEndFrameBound) only where none stands,
// so a bound armed already keeps its time (compactEnded, armFinishAtAct).
func (m *Machine) armEndFrameBoundUnlessArmed(id string) {
	if _, armed := m.timers[TimerFinish]; !armed {
		m.armEndFrameBound(id)
	}
}

// armFinishAtAct arms an owed finish at the worker's first act, not during a daemon outage.
func (m *Machine) armFinishAtAct() {
	if !m.finishAtAct || m.awaitsAct {
		return
	}
	m.finishAtAct = false
	p := m.claim.Pending
	if p == nil || !m.takesTurnRan() || (m.claim.State != StateReady && m.claim.State != StateIdle) {
		return
	}
	m.armEndFrameBoundUnlessArmed(p.ID)
}

// retireTask retires a numbered task. A failed write leaves the task pending
// so the report's owed finish or the caller's next decision can retry it.
func (m *Machine) retireTask(ctx context.Context, finished bool) error {
	p := m.claim.Pending
	if p == nil || p.Number == 0 {
		return nil
	}
	if len(m.owedStops()) > 0 {
		if err := m.putClaimAndPending(ctx); err != nil {
			return m.claimWriteFailed("PauseStopped", err)
		}
	}
	retired := m.stored()
	if m.takesTurnRan() || finished {
		retired.ServingGeneration, retired.ServedEntry, retired.ServingCheckLook, retired.ServingRetroRun =
			m.claim.ServingRun(), m.claim.ServingEntry(), m.claim.ServingCheck(), m.claim.ServingRetro()
	} else if p.Entry != 0 && p.Entry == retired.GivenEntry {
		retired.GivenEntry = retired.ServedEntry
	}
	if finished {
		retired.TaskFinished, retired.TaskFinishedSession = p.Number, retired.Session
	}
	retired.Budgets.Deaths = 0
	err := m.writeClaim(ctx, func(ctx context.Context) error {
		return m.deps.Store.RetireDelivery(ctx, retired, p.ID)
	})
	if errors.Is(err, ErrOtherDelivery) {
		m.unsaved = true
		return err
	}
	if err != nil && !errors.Is(err, ErrNoSuchDelivery) {
		m.recorded(ctx, err)
		return m.writeFailed("RetireDelivery", err)
	}
	m.claim, m.unsaved = retired, false
	m.finishOwed, m.restoredTake = false, false
	m.disarm(TimerPromptRetry)
	m.disarm(TimerAdoptionRetry)
	m.disarm(TimerFinish)
	m.dropReconnectWithTask()
	if errors.Is(err, ErrNoSuchDelivery) {
		m.log.Warn("supervise: the store holds no such delivery; the refusal is of a retirement it has already made",
			"delivery", p.ID, "error", err)
		m.oweWrite("RetireDelivery", err)
		m.recorded(ctx, err)
		return nil
	}
	m.retirementLanded(ctx, retired.State)
	return nil
}
