package supervise

import (
	"context"
	"fmt"
	"log/slog"
	"time"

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
	if m.refusal == nil {
		return nil
	}
	return m.refusal.err
}

func (m *Machine) withheld() error {
	if err := m.refused(); err != nil {
		return err
	}
	if _, waits := m.writesWait(); waits && !asksAnEnd(m.Deciding()) && !(m.hasPromptResults() && m.takesPromptResults(m.Deciding())) {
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
	err := m.write(ctx, func(ctx context.Context) (err error) {
		over, err = call(ctx)
		return err
	})
	if err == nil {
		m.claim.Over = over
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
	if m.owedWrite == nil && !m.hasPromptResults() {
		return
	}
	until, waits := m.writesWait()
	if !waits {
		if !m.hasPromptResults() {
			return
		}
		until = m.deps.Clock.Now().Add(m.deps.Timeouts.Probe)
	}
	if _, armed := m.timers[TimerWindowEnd]; armed {
		return
	}
	m.armAt(TimerWindowEnd, until, "")
}

func (m *Machine) oweRead(store string) {
	if m.rereadOwed == "" {
		m.readEpisode++
		view := *m.view.Load()
		view.readEpisode = m.readEpisode
		m.view.Store(&view)
	}
	m.rereadOwed = store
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

func (m *Machine) deferRefusal() {
	refusal := m.refusal
	if refusal == nil {
		return
	}
	m.refusal = nil
	m.giveBackHeld()
	m.oweRead(refusal.store)
	m.arm(TimerReread, 0, "")
}

func (m *Machine) reread(ctx context.Context, store string) {
	reading, cancel := m.bounded(ctx)
	row, found, err := m.deps.Store.ReadClaim(reading, m.claim.Token)
	cancel()
	probe := m.deps.Timeouts.Probe
	if err != nil || !found {
		m.oweRead(store)
		m.arm(TimerReread, probe, "")
		m.logStoreFailure(ctx, err, slog.LevelWarn, rereadFailed, "store", store, "found", found, "retry", probe)
		return
	}
	owed, dropped := m.rereadOwed != "", m.rereadDropped
	if owed {
		m.readEpisode++
	}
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

func (m *Machine) awaitRead(ctx context.Context, ev Event, matchedEnd bool) error {
	if timer, ok := ev.(Timer); ok && timer.Kind == TimerReread {
		if pass, err := m.fence(ctx, ev); !pass {
			return err
		}
		m.reread(ctx, m.rereadOwed)
		if m.rereadOwed == "" {
			_, err := m.settlePromptResults(ctx, true)
			return err
		}
		return nil
	}
	switch ev.(type) {
	case StreamPromptResult:
		return nil
	case StreamTurnEnd:
		if matchedEnd {
			return nil
		}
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
	m.staleRelaunch, m.turnRepoint, m.pluginRelaunch = nil, nil, nil
	early := m.refusedEarly
	m.forgetSend()
	m.refusedEarly = early
	m.forgetOutstanding()
	m.awaitingRecord = afterRecord{}
}

func (m *Machine) rebuild(ctx context.Context, row Claim) {
	process, enrollment := m.claim.Locator, m.claim.Enrollment
	m.rebuildPromptResults(row)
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
	}
}
