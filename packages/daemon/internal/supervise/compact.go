package supervise

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// ErrCompactInstructions is a compaction asked for with nothing to write the handoff document
// to. The instructions are what keep the reviewer's entry in the document (api's
// compactInstructions), and a document that dropped it leaves the reviewer no entry to write, so
// a compaction with none is refused before anything is sent.
var ErrCompactInstructions = errors.New("a compaction carries custom instructions, which keep the reviewer's entry in the handoff document")

// ErrCompactNotTaken is a compaction nothing was asked for: the claim could not be written as
// working, it lost its process between the take and the ask, its shim is not connected, a
// launch the wake pacing holds waits its turn to replace the process its session runs on, or the
// claim's session is not held to it (holdRecorded), so the daemon had nothing to ask through,
// nothing worth asking or nothing it may ask (compactStart). The claim is where the request found
// it and no task was sent, where every other outcome gives the claim back and sends the task it
// owes (compactEnded). A claim a suspension is held over is not one of these: it is refused in
// its state, as every other action refuses such a claim (RefusedError, compactStart).
var ErrCompactNotTaken = errors.New("the claim was not taken for a compaction, so nothing was asked of its session")

// ErrCompactNotEnded is a compaction whose end did not finish: Oh My Pi answered and a step of
// the hand-back failed, so the task the claim owes is unsent. It is the daemon's own failure
// and not a compaction that did not run, whose answer promises the claim is back and its task
// has gone again (api's compact).
//
// Two shapes reach it, and the claim is in a different place in each. The write that gives the
// claim back failed, and the claim is left working, which is where the compaction took it. Or
// that write landed and what follows it failed — the stale-plugin relaunch held for this end, or
// the send of the owed task itself (afterTurn) — and the claim is back with its agent, as a claim
// whose turn ended is, with the task still to go. The error says the hand-back did not finish,
// which is true of both, rather than naming one of them.
//
// What a daemon that stops here leaves behind is a shape it already knows: a claim stored
// working, whose agent's own answer to "are you streaming" ends it (askTurnOver), or a ready
// or idle claim holding a task, which the next thing that reaches that claim sends — its
// agent's hello, its ready, the end of a turn it takes of its own (sendPending's callers).
var ErrCompactNotEnded = errors.New("the compaction ended and the claim could not be given back, so the task it owes was not sent")

// ErrCompactProcessGone is a compaction whose end found it was no longer the claim's own
// (ownsCompaction): the process it ran on was found gone while Oh My Pi wrote the summary
// (judge's gone verdict, compactionLostProcess), it was let go for a suspension or a failure
// (letGo), or a relaunch has moved the claim past the generation the compaction was taken at.
// So compactEnded never ran: the claim was not given back and the task it owes was not sent.
//
// What happens to the claim next is its own path's, and that path is not always a relaunch. A
// process found gone that a later verdict finds alive, before anything let it go and where no
// turn started or ended over the claim since the drop, did not die: that verdict gives the claim
// back with the end this answered, as compactEnded would have, and sends the task it owes
// (judge, ReadProcess, returnDroppedCompaction); one found at a stale address is relaunched
// instead, at the sweep's report of it, and the relaunch's ready sends the task (repoint). A turn
// that starts or ends over the claim clears the dropped compaction first (turnStarted,
// turnStartedWhileBusy, turnEnded), so no verdict gives that compaction back, and the end of such
// a turn gives the claim back itself. A claim whose death the daemon relaunches is sent the owed
// task when its agent is ready again (sendPending). An agent whose death failed its claim runs
// again only on a retry, the workflow's or one the operator or the controller asks (retry,
// askedRetry), and an agent a held suspension stopped runs again only on a resume that may lift
// it: the operator's lifts every one, and the controller's every one but the operator's own
// (Claim.HeldAgainst). The task waits for that.
var ErrCompactProcessGone = errors.New("the claim lost its process while its session was being compacted, so it was not given back and the task it owes was not sent")

// ErrCompactSuspended is a compaction whose end found a suspension held over the claim: one
// that arrived while Oh My Pi wrote the summary, which the machine holds as it holds a
// suspension that arrives in a turn (holdSuspension). The compaction ran and its end was the
// claim's own, so this is neither ErrCompactProcessGone nor a store that would not write
// (ErrCompactNotEnded); what it is is a claim the end did not give back. The hold runs there
// and the claim is suspended, or the claim is working for a turn Oh My Pi started under the
// compaction and the hold runs at that turn's end instead (compactEnded). Either way the task
// the claim owes was not sent.
//
// What becomes of that task is the hold's own, and settle is what decides it. A suspension by
// a source whose resume restarts this same agent in the same phase — one that holds, and a
// release — keeps the task through the suspension, and it goes when the agent runs
// again (SuspendSource.RetiresPhaseTask, settle). The daemon's own suspension ends the
// claim's phase, so settle retires the task queued for that phase with it and nothing sends
// it; the claim's next phase brings a task of its own. A hold of the daemon's that a start
// drops before it runs is neither: the claim runs on, and the turn this answer left it
// working for ends as any other turn does and sends the task (StartedBy, dropHeld,
// turnEnded).
//
// It is the end's answer rather than a failure of it, as ErrSuspendHeld is the answer of a
// suspension the machine holds: nothing of the claim is left half written, and the caller is
// told what the claim is rather than that the compaction worked (api's compact).
var ErrCompactSuspended = errors.New("a suspension held over the claim ended its compaction, so the claim was not given back and the task it owes was not sent")

type compacting struct {
	conn       runtime.Conn
	generation uint64
	back       ClaimState
	inTurn     bool
	ended      *CompactEnded
}

// Compact compacts the claim's Oh My Pi session and sends the task it owes again. It is no event
// of its own, as ReleaseUncertainLaunch and PodUpdateTold are none: the compaction is a model
// call over the whole transcript, up to runtime.CompactTimeout, and a decision that waited it out
// would hold the machine's lock for ten minutes — every other request on the claim, a
// fresh_session's read of its state among them, would wait rather than be answered. So it is
// three steps: the claim is taken under the lock (RequestCompact), Oh My Pi is asked with no lock
// held, and the claim is given back under the lock (CompactEnded).
//
// While it runs the claim is working, which is the daemon's one record of a busy agent: the
// ladder's re-send waits, a newer task waits, a second compaction and a fresh session are
// refused, and the idle release does not take the pod — each because the site that decides it
// already asks whether the claim is working, and none of them has learned a second word for busy
// (compactStart).
//
// Nil is a session shortened and the claim given back. A handoff Oh My Pi refused — one asked
// for in a turn, a session with nothing to hand off, a model call that failed — carries its
// words, and one it answered with no document the daemon's (runtime.RefusalReason); a wait that
// ran out, or a transport that failed, is an error of its own. The claim is given back in every
// one of those cases, and the task it owes goes with it —
// or waits for the turn of a launch the pacing parked over its process, where every send of
// such a claim waits (sendPending) — and only a compaction that ran puts the claim's run of
// provider-error turns back to zero (compactEnded). A take that did not happen at all is
// ErrCompactNotTaken or a *RefusedError, and leaves the claim where it was with its task unsent.
//
// A compaction that ran and did not end is none of those, and the end's own answer is what
// tells them apart: ErrCompactNotEnded is the end the store would not write,
// ErrCompactProcessGone the end the machine judged no longer the claim's own — the process it
// ran over found gone under it, or the claim moved past the generation it was taken at
// (ownsCompaction) — and ErrCompactSuspended the end that found a suspension held over the
// claim and gave it back to that hold rather than to its agent. That judgement is made under
// the machine's lock, where the claim cannot move under it, and it is the whole of what is
// read here: nothing of the claim is read from this side of the lock, where a relaunch the end
// itself raises would be taken for the process the compaction lost (afterTurn's
// refreshPlugin). Each leaves the owed task unsent, and each says so in the daemon's own
// words: what Oh My Pi answered such a compaction goes to the log rather than to the caller,
// which no model's words reach through (api's reasonBound).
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
