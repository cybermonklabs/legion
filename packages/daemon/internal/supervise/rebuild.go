package supervise

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/wait"
)

// RereadLine is the line of a claim read again after a refused claim write, at Info
// (settleRefusal, reread): the refused write's own line (RefusedWriteLine) says what was refused,
// and this one what the machine holds now, the state of the row it was built again over, the
// pending delivery that row holds and the end of the window its writes wait out
// (Machine.writesWaitUntil); a read that lands after one that failed adds the events the wait
// dropped (Machine.rereadDropped). It is pinned as a constant for the reason RefusedWriteLine
// is: an operator and a production check read the pair of lines whole. It is exported for the
// reason RefusedWriteLine is: the claim-write-refused notice names both lines whole.
const RereadLine = "supervise: the claim was read again from the store after a refused write"

// AwaitsResultLine is the line of a pending task whose confirmation rests on no result of its
// prompt, at Info: logged at each build of the machine from the store that finds the stored
// delivery confirmed with no successful result recorded (Delivery.Ran), a daemon start's
// (NewMachine) and the read after a refused claim write (reread), at each confirmation the
// question a restart leaves makes on the agent's word alone (confirmByQuestion), and at each turn
// taken for a prompt whose frame was written and never answered (turnByUnansweredPrompt, and an
// unanswered send that keeps the confirmation a turn took while it was out, refused). It names the
// delivery and the event that left the confirmation in doubt (event: "refused claim write",
// "daemon restart", "restart question" or "unanswered prompt"); the claim is the machine logger's
// own attribute. Such a task waits for its own result, and goes out again when none comes within
// the bound (ResentInDoubtLine). It is exported for the reason RereadLine is: a production check
// reads it whole, and counts it to tell a rebuild that found no doubt from a doubt its result
// ended.
const AwaitsResultLine = "supervise: the task's confirmation rests on no result of its prompt; it waits for that result, and the task goes out again if none comes"

// ResentInDoubtLine is the line of the decision to send a task in doubt again (AwaitsResultLine),
// at Info, once for each take-back the bound decides: no result of the task's prompt came within
// the bound after the turn's end, so the task is taken back to go out again rather than retired as
// served. It names the delivery in doubt (delivery), which keeps its id across the take-back, and
// the event that left it in doubt (event); the claim is the machine logger's own attribute. It
// records the decision, not the send: the send that follows keeps its own rules (a pause holds
// it), and a refused write of the take-back builds the machine again with the doubt, so the line
// can come a second time for the same delivery. It is exported for the reason RereadLine is: a
// production check reads it whole.
const ResentInDoubtLine = "supervise: no result came for a task whose confirmation was in doubt; it is taken back and goes out again"

const rereadFailedLine = "supervise: the claim could not be read again from the store after a refused write"

type claimRefusal struct {
	store string
	err   error
}

func (m *Machine) refused() error {
	if m.refusal == nil {
		return nil
	}
	return m.refusal.err
}

func (m *Machine) withheld() error {
	if err := m.refused(); err != nil {
		return err
	}
	if _, waits := m.writesWait(); waits && !asksAnEnd(m.Deciding()) {
		return errWritesWait
	}
	return nil
}

func asksAnEnd(ev Event) bool {
	switch r := ev.(type) {
	case RequestStop:
		return r.Asked
	case RequestSuspend:
		return r.Asked
	case RequestOperatorClose:
		return true
	}
	return false
}

func (m *Machine) writeClaim(ctx context.Context, call func(context.Context) error) error {
	if err := m.withheld(); err != nil {
		return err
	}
	return m.write(ctx, call)
}

func (m *Machine) writesWait() (time.Time, bool) {
	until := m.writesWaitUntil
	if until.IsZero() {
		return until, false
	}
	if m.deps.Clock.Now().Before(until) {
		return until, true
	}
	m.writesWaitUntil = time.Time{}
	return time.Time{}, false
}

func (m *Machine) armWindowEnd() {
	if m.owedWrite == nil {
		return
	}
	until, waits := m.writesWait()
	if !waits {
		return
	}
	if _, armed := m.timers[TimerWindowEnd]; armed {
		return
	}
	m.armAt(TimerWindowEnd, until, "")
}

func (m *Machine) windowEnded(timer Timer) {
	if a, armed := m.timers[TimerWindowEnd]; armed && a.seq == timer.Seq {
		delete(m.timers, TimerWindowEnd)
	}
}

func (m *Machine) settleRefusal(ctx context.Context) {
	refusal := m.refusal
	if refusal == nil {
		return
	}
	m.refusal = nil
	m.giveBackHeld()
	m.reread(ctx, refusal.store)
}

func (m *Machine) reread(ctx context.Context, store string) {
	reading, cancel := m.bounded(ctx)
	row, found, err := m.deps.Store.ReadClaim(reading, m.claim.Token)
	cancel()
	probe := m.deps.Timeouts.Probe
	if err != nil || !found {
		m.rereadOwed = store
		m.arm(TimerReread, probe, "")
		m.log.Warn(rereadFailedLine, "store", store, "found", found, "error", err, "retry", probe)
		return
	}
	owed, dropped := m.rereadOwed != "", m.rereadDropped
	m.rereadOwed, m.rereadDropped = "", nil
	advance := m.rereadWork(&row)
	m.rebuild(ctx, row)
	m.writesWaitUntil = m.deps.Clock.Now().Add(probe)
	m.workAdvance = advance
	if len(advance.IDs) > 0 {
		m.oweWrite("WorkRevision", errWorkRevisionPending)
	}
	attrs := []any{"store", store, "state", row.State, "generation", row.Generation, "delivery", pendingID(row.Pending),
		"writesWaitUntil", m.writesWaitUntil}
	if owed {
		total := 0
		for _, n := range dropped {
			total += n
		}
		attrs = append(attrs, "dropped", total, "droppedEvents", dropped)
	}
	m.log.Info(RereadLine, attrs...)
}

func (m *Machine) awaitRead(ctx context.Context, ev Event) error {
	if timer, ok := ev.(Timer); ok && timer.Kind == TimerReread {
		if pass, err := m.fence(ctx, ev); !pass {
			return err
		}
		m.reread(ctx, m.rereadOwed)
		return nil
	}
	_, request := requestName(ev)
	if _, ending := ev.(CompactEnded); request || ending {
		return m.rereadWait()
	}
	if m.rereadDropped == nil {
		m.rereadDropped = map[eventKind]int{}
	}
	m.rereadDropped[kindOf(ev)]++
	return nil
}

func (m *Machine) rereadWait() error {
	if m.evicted.Load() {
		return ErrEvicted
	}
	if m.rereadOwed == "" {
		return nil
	}
	next := m.timers[TimerReread].due
	return wait.Until(next, fmt.Sprintf("claim %s decides nothing until its row is read again after a refused claim write; the read is tried again at %s",
		m.claim.Token, next.UTC().Format(time.RFC3339)))
}

func (m *Machine) giveBackHeld() {
	m.disarmAll()
	m.wake, m.relaunch = nil, nil
	m.held, m.heldLaunch = nil, false
	m.staleRelaunch, m.turnRepoint, m.pluginRelaunch = nil, nil, nil
	m.forgetSend()
	m.forgetOutstanding()
	m.awaitingRecord = afterRecord{}
}

func (m *Machine) rebuild(ctx context.Context, row Claim) {
	process, enrollment := m.claim.Locator, m.claim.Enrollment
	m.keepRowsProcess(row)
	if enrollment != nil && (row.Enrollment == nil || *row.Enrollment != *enrollment) {
		m.revoke(*enrollment)
	}
	if p := m.previous; p != nil && row.Locator != nil && p.Incarnation == row.Locator.Incarnation {
		m.previous, m.stopUnconfirmed = nil, false
	}
	m.build(row, doubtEventRefusedWrite)
	if process != nil && (row.Locator == nil || row.Locator.Incarnation != process.Incarnation) {
		m.previous = process
		if err := m.stopPrevious(ctx); err != nil {
			m.log.Error("supervise: after a refused claim write, the runtime did not stop the process the claim's row does not record",
				"incarnation", process.Incarnation, "error", err)
		}
	}
	if row.UnfinishedLaunch() {
		m.relaunchLater(m.deps.Timeouts.Probe, WakeLaunch, m.launchFromTop(launchTry{}))
		m.publish()
	}
}

func (m *Machine) keepRowsProcess(row Claim) {
	records := func(incarnation string) bool {
		return incarnation != "" && row.Locator != nil && row.Locator.Incarnation == incarnation
	}
	if hold := m.podLoad; hold != nil && (row.Locator == nil || row.Generation != hold.line.generation) {
		m.endLoad(podEndFor(row.State, podProcessEnded))
	}
	if r := m.registration; r != nil && !records(r.incarnation) {
		m.stopRegistration()
	}
	if !records(m.registrationRefused.incarnation) {
		m.registrationRefused = registrationKey{}
	}
	if m.identity != nil && !records(m.identity.incarnation) {
		m.identity = nil
	}
	if !records(m.helloKey.incarnation) {
		m.helloKey = helloKey{}
	}
	last := m.claim.Locator
	if last == nil {
		last = m.previous
	}
	if last == nil || !records(last.Incarnation) {
		m.enrollmentSent = false
	}
}
