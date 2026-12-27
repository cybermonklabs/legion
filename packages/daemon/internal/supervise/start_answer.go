package supervise

import (
	"fmt"
	"slices"
)

// carriesStart says whether the request hands the machine an outbox row's start. The boot's
// relaunch of an unfinished launch and an exempt request carry no row, so nothing waits on their
// answer.
func carriesStart(ev Event) bool {
	switch r := ev.(type) {
	case RequestSpawn:
		return !r.Unfinished && !r.Exempt && r.Start != (StartWork{})
	case RequestRetry:
		return r.Start != (StartWork{})
	}
	return false
}

// pausedStart answers a row's start to a claim that runs nothing while a project pause holds its
// launch. The machine takes no launch that the pause would only end with the claim's session; the
// row delivers the start again once the pause is over.
func (m *Machine) pausedStart() error {
	if !slices.Contains(processless, m.claim.State) {
		return nil
	}
	if owed := m.parkedByPause(); owed != nil {
		return owed
	}
	if pause, paused := m.pauseHolds(); paused {
		return m.startOwed(fmt.Sprintf("project pause %d holds every launch", pause))
	}
	return nil
}

func (m *Machine) parkedByPause() error {
	if w := m.wake; w != nil && w.pause != 0 {
		return m.startOwed(fmt.Sprintf("project pause %d holds its launch", w.pause))
	}
	return nil
}

// PausedStart answers StartOwed while a project pause holds the launch the machine parked for the
// claim. A parked launch shows the claim as launching with no process, a state no start reaches, so
// the outbox asks it here of a row it delivers again.
func (m *Machine) PausedStart() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.claim.Locator != nil {
		return nil
	}
	return m.parkedByPause()
}

func (m *Machine) startOwed(reason string) error {
	return &StartOwed{Claim: m.claim.Token, Generation: m.claim.Generation, Reason: reason}
}
