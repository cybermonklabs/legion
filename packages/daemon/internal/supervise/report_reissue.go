package supervise

import (
	"context"

	"github.com/sjawhar/legion/daemon/internal/wait"
)

const endReportReissue = "its report binding was retired during downgrade preparation and the downgrade was cancelled"

// RelaunchForReportReissue replaces only the exact live process whose task needs a new report binding.
func (m *Machine) RelaunchForReportReissue(ctx context.Context, issue, session string, generation, replacement uint64, start StartWork, prepare func(context.Context, Claim) error) error {
	if !m.mu.TryLock() {
		return ErrMachineBusy
	}
	defer m.unlock()
	m.section = "RelaunchForReportReissue"
	if !m.reportReissueOwnsProcess(issue, session, generation) {
		return nil
	}
	if err := m.waitForReportReissue(); err != nil {
		return err
	}
	m.claim.Start = start
	return m.launchGated(ctx, false, true, true, nil, endReportReissue, replacement, func(ctx context.Context) (bool, error) {
		if !m.reportReissueOwnsProcess(issue, session, generation) {
			return true, nil
		}
		next := m.current()
		next.Generation = replacement
		return false, prepare(ctx, next)
	}, false)
}

// DeliverReportReissue gives the exact replacement process its existing task through the normal delivery queue.
func (m *Machine) DeliverReportReissue(ctx context.Context, issue, session string, generation uint64, request RequestDeliver) error {
	if !m.mu.TryLock() {
		return ErrMachineBusy
	}
	defer m.unlock()
	m.section = "DeliverReportReissue"
	if m.reportReissueMatchesClaim(issue, session, generation) && m.claim.HoldsSuspendedSession() {
		return wait.New("the report reissue waits for the held worker to resume")
	}
	if !m.reportReissueOwnsProcess(issue, session, generation) {
		return nil
	}
	if err := m.waitForReportReissue(); err != nil {
		return err
	}
	return deliverNow(m, ctx, request)
}

func (m *Machine) reportReissueMatchesClaim(issue, session string, generation uint64) bool {
	c := m.claim
	return !m.evicted.Load() && c.Issue == issue && c.Session == session && c.Generation == generation
}

func (m *Machine) reportReissueOwnsProcess(issue, session string, generation uint64) bool {
	c := m.claim
	return m.reportReissueMatchesClaim(issue, session, generation) && !c.Gone() &&
		!m.processGone && c.ProcessEndedAt().IsZero()
}

func (m *Machine) waitForReportReissue() error {
	if m.rereadOwed != "" || m.compacting != nil || m.held != nil || m.wake != nil || m.relaunch != nil ||
		m.claim.Locator == nil || (m.claim.State != StateReady && m.claim.State != StateIdle) {
		return wait.New("the report reissue waits for the worker to be ready between turns")
	}
	if _, held := m.pauseHolds(); held {
		return wait.New("the report reissue waits for the project to resume")
	}
	return nil
}
