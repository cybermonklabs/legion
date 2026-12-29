package supervise

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

var ErrCompactInstructions = errors.New("a compaction carries custom instructions, which keep the reviewer's entry in the handoff document")

var ErrCompactNotTaken = errors.New("the claim was not taken for a compaction, so nothing was asked of its session")

var ErrCompactNotEnded = errors.New("the compaction ended and the claim could not be given back, so the task it owes was not sent")

var ErrCompactProcessGone = errors.New("the claim lost its process while its session was being compacted, so it was not given back and the task it owes was not sent")

var ErrCompactSuspended = errors.New("a suspension held over the claim ended its compaction, so the claim was not given back and the task it owes was not sent")

type compacting struct {
	conn       runtime.Conn
	generation uint64
	back       ClaimState
	inTurn     bool
	ended      *CompactEnded
}

func (m *Machine) Compact(ctx context.Context, customInstructions string) error {
	if strings.TrimSpace(customInstructions) == "" {
		return ErrCompactInstructions
	}
	token := m.View().Token
	var refused *RefusedError
	switch err := m.Handle(ctx, RequestCompact{Claim: token}); {
	case errors.As(err, &refused):
		return err
	case err != nil:
		return errors.Join(ErrCompactNotTaken, err)
	}
	run, taken := m.compaction()
	if !taken {
		return fmt.Errorf("%w: %s lost its process before its session could be compacted", ErrCompactNotTaken, token)
	}
	err := run.conn.Compact(ctx, customInstructions, runtime.CompactTimeout)
	ended := CompactEnded{Claim: token, Generation: run.generation, Compacted: err == nil}
	endErr := m.Handle(context.WithoutCancel(ctx), ended)
	if endErr == nil {
		return err
	}
	if err != nil {
		m.log.Warn("supervise: the compaction whose claim the end did not give back was itself refused or unanswered",
			"generation", run.generation, "error", err)
	}
	if errors.Is(endErr, ErrCompactSuspended) {
		return ErrCompactSuspended
	}
	if errors.Is(endErr, ErrCompactProcessGone) {
		return ErrCompactProcessGone
	}
	return fmt.Errorf("%w: %w", ErrCompactNotEnded, endErr)
}

func (m *Machine) compaction() (compacting, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.compacting == nil {
		return compacting{}, false
	}
	return *m.compacting, true
}

func (m *Machine) ownsCompaction(generation uint64) bool {
	return m.compacting != nil && m.compacting.generation == generation
}

func (m *Machine) compactionLostProcess() {
	if m.compacting != nil {
		m.lostCompaction, m.compacting = m.compacting, nil
	}
}

func (m *Machine) returnDroppedCompaction(ctx context.Context, kind runtime.ObservationKind, outsideHandle bool) error {
	lost := m.lostCompaction
	if processReadOf(kind) != ProcessRuns || lost == nil || m.compacting != nil || lost.generation != m.claim.Generation {
		return nil
	}
	if lost.ended == nil {
		m.compacting, m.lostCompaction = lost, nil
		return nil
	}
	if kind != runtime.Alive {
		return nil
	}
	if outsideHandle {
		m.dropEndedPauseHold()
		if err := m.settle(ctx); err != nil {
			return err
		}
		if m.refusal != nil {
			return m.refusal.err
		}
	}
	m.lostCompaction = nil
	err := m.compactionOver(ctx, *lost, *lost.ended)
	if errors.Is(err, ErrCompactSuspended) {
		err = nil
	}
	if outsideHandle && m.refusal == nil {
		err = errors.Join(err, m.settle(ctx))
	}
	return err
}

func compactStart(m *Machine, ctx context.Context, _ Event) error {
	conn, ok := m.deps.Conns.Conn(m.claim.Token)
	if !ok {
		return errors.New("the claim's shim is not connected, so nothing can be asked of its session")
	}
	if m.launchWaits() {
		return errors.New("a launch waits its turn to replace the claim's process, so nothing is asked of its session")
	}
	if m.held != nil {
		return &RefusedError{State: m.claim.State, Request: "compact",
			Reason: "a suspension is held over the claim, so nothing is asked of a session that hold may stop"}
	}
	if err := m.holdRecorded(ctx, m.claim.Session, m.claim.SessionFile); err != nil {
		if errors.Is(err, errHoldUnanswered) {
			return fmt.Errorf("the store did not answer whether the claim holds its session, so nothing is asked of that session: %w", err)
		}
		return fmt.Errorf("the claim's session is not held to it, so nothing is asked of that session: %w", err)
	}
	if m.claim.Pending != nil && (m.send != nil || m.resultPending()) {
		m.log.Info("supervise: the compaction leaves the task's prompt to its turn; a handoff aborts no turn",
			"delivery", m.claim.Pending.ID)
	}
	was, ended, held := m.claim.State, m.claim.LastTurnEnd, m.heldSend
	if m.send != nil {
		m.heldSend = m.send.id
	}
	m.compacting = &compacting{conn: conn, generation: m.claim.Generation, back: was}
	m.claim.State = StateWorking
	if _, open := m.claim.OpenTurn(); open {
		m.clearTurnUndo()
		m.claim.LastTurnEnd = m.deps.Clock.Now()
	}
	m.log.Info("supervise: the claim's session is being compacted; it is busy until the compaction ends",
		"generation", m.claim.Generation, "session", m.claim.Session)
	if err := m.persist(ctx); err != nil && writeFailureOf(err) == WriteRefused {
		m.compacting, m.heldSend = nil, held
		m.claim.State, m.claim.LastTurnEnd = was, ended
		return err
	}
	return nil
}

func compactEnded(m *Machine, ctx context.Context, ev Event) error {
	run := *m.compacting
	m.compacting = nil
	return m.compactionOver(ctx, run, ev.(CompactEnded))
}

func (m *Machine) compactionOver(ctx context.Context, run compacting, ended CompactEnded) error {
	m.disarm(TimerPromptRetry)
	if ended.Compacted {
		m.claim.ProviderErrorRun = 0
	}
	m.log.Info("supervise: the compaction of the claim's session is over", "compacted", ended.Compacted,
		"providerErrorRun", m.claim.ProviderErrorRun, "inTurn", run.inTurn)
	if run.inTurn {
		if err := m.persist(ctx); err != nil {
			return err
		}
		if m.held != nil {
			return ErrCompactSuspended
		}
		return nil
	}
	if m.held != nil {
		if err := m.suspendHeldAtEnd(ctx, run.back); err != nil {
			if m.held == nil {
				return err
			}
			m.claim.State = run.back
			return errors.Join(err, m.persist(ctx))
		}
		return ErrCompactSuspended
	}
	if p := m.claim.Pending; p != nil && p.ConfirmedAt.IsZero() && m.outstandingPrompt(p.ID) && !m.processGone {
		m.disarm(TimerTurn)
		m.arm(TimerTurn, m.deps.Timeouts.RPC, p.ID)
	}
	m.claim.State = run.back
	if err := m.persist(ctx); err != nil {
		return err
	}
	return m.afterTurn(ctx)
}
