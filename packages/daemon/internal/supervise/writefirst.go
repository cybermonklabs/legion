package supervise

import (
	"context"
	"errors"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

type afterRecord struct {
	stops         []processStop
	stopPrevious  bool
	revoke        []Enrollment
	forgetProcess bool
	lost          *lostSession
	told          *providerErrorNotice
	failures      []RoleFailure
	architectExit bool
}

type lostSession struct {
	claim  Claim
	cause  SessionLoss
	detail string
}

func (a afterRecord) join(b afterRecord) afterRecord {
	a.stops = append(a.stops, b.stops...)
	a.stopPrevious = a.stopPrevious || b.stopPrevious
	a.revoke = append(a.revoke, b.revoke...)
	a.forgetProcess = a.forgetProcess || b.forgetProcess
	if b.lost != nil {
		a.lost = b.lost
	}
	if b.told != nil {
		a.told = b.told
	}
	a.failures = append(a.failures, b.failures...)
	a.architectExit = a.architectExit || b.architectExit
	return a
}

func (a afterRecord) empty() bool {
	return a.emptyButFailures() && len(a.failures) == 0
}

// emptyButFailures holds nothing to do after the write but report its role failures, which change nothing.
func (a afterRecord) emptyButFailures() bool {
	return len(a.stops) == 0 && !a.stopPrevious && len(a.revoke) == 0 && !a.forgetProcess && a.lost == nil && a.told == nil &&
		!a.architectExit
}

type processStop struct {
	loc                  *runtime.Locator
	generation           uint64
	release              bool
	made                 bool
	inPlaceRelaunch      bool
	session, sessionFile string
	scope                *runtime.ExecutionScope
}

func (s processStop) incarnation() string {
	if s.loc == nil {
		return ""
	}
	return s.loc.Incarnation
}

const stopRefusedLine = "supervise: the runtime refused the suspend or the release of a process whose claim's record is written; the record stands"

func (m *Machine) awaitRecord(after afterRecord) {
	m.awaitingRecord = m.awaitingRecord.join(after)
}

func (m *Machine) recorded(ctx context.Context, err error) {
	after := m.awaitingRecord
	m.awaitingRecord = afterRecord{}
	switch {
	case err == nil:
		m.act(ctx, after)
	case errors.Is(err, errWritesWait):
		m.holdAfterRecord(after)
	case writeFailureOf(err) == WriteOwed:
		m.actOnHeld(ctx)
		if after.architectExit {
			m.holdAfterRecord(afterRecord{architectExit: true})
			after.architectExit = false
		}
		m.act(ctx, after)
	}
}

func (m *Machine) holdAfterRecord(after afterRecord) {
	if after.empty() {
		return
	}
	if m.owedWrite == nil {
		m.owedWrite = &owedClaimWrite{}
	}
	m.owedWrite.after = m.owedWrite.after.join(after)
}

func (m *Machine) actOnHeld(ctx context.Context) {
	if w := m.owedWrite; w != nil {
		held := w.after
		w.after = afterRecord{architectExit: held.architectExit}
		held.architectExit = false
		m.act(ctx, held)
	}
}

func (m *Machine) act(ctx context.Context, a afterRecord) {
	for _, s := range a.stops {
		m.stopRecorded(ctx, s)
	}
	if a.stopPrevious {
		if err := m.stopPrevious(ctx); err != nil {
			m.log.Warn("supervise: the runtime did not stop the process a launch let go once the launch's write was made; the launch's next try waits it out",
				"generation", m.claim.Generation, "error", err)
		}
	}
	for _, e := range a.revoke {
		m.revoke(e)
	}
	if a.forgetProcess {
		m.identity, m.enrollmentSent, m.helloKey = nil, false, helloKey{}
		m.stopRegistration()
	}
	if l := a.lost; l != nil && m.deps.SessionLost != nil {
		m.deps.SessionLost(l.claim, l.cause, l.detail)
	}
	if n := a.told; n != nil {
		m.tellProviderErrorRun(*n)
	}
	if a.architectExit {
		m.resumeArchitectExit()
	}
	for _, f := range a.failures {
		m.deps.RoleFailed(f)
	}
}

func (m *Machine) stopRecorded(ctx context.Context, s processStop) {
	if s.made {
		m.sessionGoneOf(ctx, s.session, s.sessionFile)
		return
	}
	err := m.makeStop(ctx, s)
	if err == nil {
		return
	}
	if s.loc != nil {
		m.stopUnconfirmed = true
		debt := &infrastructureStop{Locator: *s.loc, Generation: m.stopScope(s).Generation,
			Release: s.release, Session: s.session, SessionFile: s.sessionFile}
		err = m.recordStopFailure(ctx, err, debt, true)
	} else {
		err = m.stopInfrastructureFailure(ctx, err)
	}
	m.log.Error(stopRefusedLine, "incarnation", s.incarnation(), "release", s.release, "state", m.claim.State, "error", err)
}

func (m *Machine) makeStop(ctx context.Context, s processStop) error {
	if !s.inPlaceRelaunch {
		defer m.stoppingProcess()()
	}
	if st := m.scopeStore(); st != nil {
		if err := m.stopExactScope(ctx, st, s); err != nil {
			return err
		}
		if s.session != "" {
			m.sessionGoneOf(ctx, s.session, s.sessionFile)
		}
		return nil
	}
	var err error
	if s.release {
		err = m.deps.Runtime.Release(ctx, runtime.Known{Claim: m.claim.Token, Locator: cloneLocator(s.loc)})
	} else {
		err = m.deps.Runtime.Stop(ctx, *s.loc)
	}
	if err != nil {
		return err
	}
	if s.session != "" {
		m.sessionGoneOf(ctx, s.session, s.sessionFile)
	}
	return nil
}
