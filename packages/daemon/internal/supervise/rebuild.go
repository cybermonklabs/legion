package supervise

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

const RereadLine = "supervise: the claim was read again from the store after a refused write"

const AwaitsResultLine = "supervise: the task's confirmation rests on no result of its prompt; it waits for that result, and the task goes out again if none comes"

const ResentInDoubtLine = "supervise: no result came for a task whose confirmation was in doubt; it is taken back and goes out again"

const rereadFailedLine = "supervise: the claim could not be read again from the store after a refused write"

var rereadFailed = storeFailureLines{
	failed:  rereadFailedLine,
	stopped: "supervise: the daemon's stop cut short the read of the claim after a refused write",
}

type claimRefusal struct {
	store string
	err   error
}

func (m *Machine) refused() error {
	if m.rereadOwed == socketClaimWrite {
		return m.rereadWait()
	}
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
	case RequestOperatorClose:
		return true
	}
	return false
}

func (m *Machine) writeClaim(ctx context.Context, call func(context.Context) (bool, error)) error {
	if err := m.withheld(); err != nil {
		return err
	}
	var over bool
	ctx = m.withOwedTaskStartRefusal(ctx)
	ctx = m.ownerWrite(ctx)
	err := m.write(ctx, m.withPauseOwed(func(ctx context.Context) (err error) {
		over, err = call(ctx)
		return err
	}))
	m.checkOwnerWrite(ctx, err)
	if err == nil {
		m.claim.Over = over
		m.claim.BootRelaunchCancelled = false
	}
	return err
}

func (m *Machine) writeDelivery(ctx context.Context, call func(context.Context) error) error {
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
	hold := m.deps.Timeouts.Probe
	if supersededBy(refusal.err) != nil {
		hold = 0
	}
	m.reread(ctx, refusal.store, hold)
}

const socketClaimWrite = "socket claim write"

type claimCommitBarrier struct{}

// AwaitingClaimCommit indicates that an earlier write may still be committing.
// The store must wait for its row lock before taking a new read snapshot.
func AwaitingClaimCommit(ctx context.Context) bool {
	pending, _ := ctx.Value(claimCommitBarrier{}).(bool)
	return pending
}

// ReadAfterSocketWrite waits for the preceding claim transaction. Restore
// also needs this barrier before it can normalize or write a boot snapshot.
func ReadAfterSocketWrite(ctx context.Context, deps *Deps, c Claim) (Claim, bool, error) {
	reading, cancel := boundClaimWrite(ctx, deps)
	defer cancel()
	return deps.Store.ReadClaim(context.WithValue(reading, claimCommitBarrier{}, true), c.Token)
}

func (m *Machine) readSocketOutcome(ctx context.Context) (Claim, bool, error) {
	row, found, err := ReadAfterSocketWrite(ctx, &m.deps, m.claim)
	if err != nil || !found {
		return row, found, err
	}
	if known := m.retryEnrollmentResult; known != nil {
		// Only this exact intent can still need the buffered result. A
		// different attempt or a stored answer is reconciled from the row.
		prior := row.PendingEnrollment
		if prior != nil && *prior == known.WithResult(EnrollmentResult{}) && (known.BrokerID != "" || known.Refused) {
			if m.deps.EnrollmentReceipt == nil {
				return Claim{}, false, runtime.ErrHarnessUnconfirmed
			}
			if err := m.recordEnrollmentAttempt(ctx, *known); err != nil {
				return Claim{}, false, err
			}
			row, found, err = ReadAfterSocketWrite(ctx, &m.deps, m.claim)
			if err != nil || !found {
				return row, found, err
			}
		}
		m.retryEnrollmentResult = nil
	}
	if pending := row.PendingEnrollment; pending != nil {
		if err := m.clearEnrollmentReceipt(ctx, *pending); err != nil {
			return Claim{}, false, err
		}
		row, found, err = ReadAfterSocketWrite(ctx, &m.deps, m.claim)
		if err != nil || !found || row.PendingEnrollment != nil {
			return Claim{}, false, err
		}
	}
	return row, true, nil
}

func (m *Machine) reread(ctx context.Context, store string, hold time.Duration) {
	var row Claim
	var found bool
	var err error
	if store == socketClaimWrite {
		row, found, err = m.readSocketOutcome(ctx)
	} else {
		reading, cancel := m.bounded(ctx)
		row, found, err = m.deps.Store.ReadClaim(reading, m.claim.Token)
		cancel()
	}
	probe := m.deps.Timeouts.Probe
	if err != nil || !found {
		m.rereadOwed = store
		m.arm(TimerReread, probe, "")
		m.logStoreFailure(ctx, err, slog.LevelWarn, rereadFailed, "store", store, "found", found, "retry", probe)
		return
	}
	owed, dropped := m.rereadOwed != "", m.rereadDropped
	m.rereadOwed, m.rereadDropped = "", nil
	advance := m.rereadWork(&row)
	if m.owner != ownerOf(row) || store == socketClaimWrite && !sameSocketOwner(m.claim, row) {
		// A reread can skip intermediate revisions. Only our own confirmed
		// write can move an existing permit across a revision change.
		m.retireSocket(m.owner)
	}
	m.rebuild(ctx, row)
	if hold > 0 {
		m.writesWaitUntil = m.deps.Clock.Now().Add(hold)
	}
	m.workAdvance = advance
	if len(advance.IDs) > 0 {
		m.oweWrite("WorkRevision", errWorkRevisionPending)
	}
	if r := m.registration; r != nil && r.verifiedUntil.After(m.deps.Clock.Now()) &&
		m.claim.PodSessionRegistered != r.incarnation {
		if err := m.savePodRegistration(ctx, r); err != nil {
			m.log.Warn("supervise: could not save the verified pod registration after rereading the claim", "error", err)
		}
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
		hold := m.deps.Timeouts.Probe
		if m.rereadOwed == socketClaimWrite {
			// A settled socket outcome can accept a fresh authenticated peer
			// immediately. The ordinary refusal backoff would lose its hello.
			hold = 0
		}
		m.reread(ctx, m.rereadOwed, hold)
		return nil
	}
	_, request := requestName(ev)
	switch ev.(type) {
	case CompactEnded, ReportSettled:
		request = true
	}
	if taken, ok := ev.(PodSessionTaken); ok {
		m.notePodRegistration(taken)
	}
	if end, numbered := ev.(StreamTurnEnd); request || (numbered && end.Number != 0) {
		return m.rereadWait()
	}
	if m.rereadOwed == socketClaimWrite {
		switch incoming := ev.(type) {
		case StreamClosed:
			m.rereadHello = nil
			m.identity = nil
		case StreamHello:
			if incoming.Claim == m.claim.Token && incoming.Generation == m.claim.Generation {
				if m.claim.acceptsHelloPermit(incoming.Permit) && incoming.Permit.Use(m.claim.Token, m.claim.Generation, func() {
					if incoming.AgentSecrets != nil {
						identity := *incoming.AgentSecrets
						incoming.AgentSecrets = &identity
					}
					m.rereadHello = &incoming
				}) {
					return nil
				}
			}
			incoming.Permit.Retire()
		}
	}
	if hello, ok := ev.(StreamHello); ok && m.rereadOwed != socketClaimWrite && hello.Generation == m.claim.Generation {
		// The hello decides nothing until the read, but what it says of its shim stays: its shim
		// says hello once per connection, and the rebuild keeps it where the row records the process.
		m.unnumberedShim = !hello.TurnEnds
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
	m.staleRelaunch, m.turnRepoint, m.pluginRelaunch = nil, nil, nil
	early := m.refusedEarly
	m.forgetSend()
	m.refusedEarly = early
	m.forgetOutstanding()
	m.awaitingRecord = afterRecord{}
}

func (m *Machine) rebuild(ctx context.Context, row Claim) {
	process, enrollment := m.claim.Locator, m.claim.Enrollment
	m.keepRowsProcess(row)
	if enrollment != nil && (row.Enrollment == nil || row.Enrollment.ID != enrollment.ID) && m.owner == ownerOf(row) {
		m.revoke(*enrollment)
	}
	if p := m.previous; p != nil && row.Locator != nil && p.Incarnation == row.Locator.Incarnation {
		m.previous, m.stopUnconfirmed = nil, false
	}
	m.build(row, doubtEventRefusedWrite)
	m.confirmPodRegistration()
	if process != nil && (row.Locator == nil || row.Locator.Incarnation != process.Incarnation) {
		m.previous = process
		if err := m.stopPrevious(ctx); err != nil {
			m.log.Error("supervise: after a refused claim write, the runtime did not stop the process the claim's row does not record",
				"incarnation", process.Incarnation, "error", err)
		}
	}
	if row.UnfinishedLaunch() && !m.bootReleaseRefused {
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
		m.unnumberedShim = false
	}
}
