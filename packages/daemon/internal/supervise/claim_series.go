package supervise

import (
	"time"

	"github.com/sjawhar/legion/daemon/internal/metrics"
)

// RecordsContract is whether c holds a process in a pod and records the contract
// that process's plugin speaks. It is the one test both readings of the claims
// make, so a caller's pod and the fleet count the same claims.
//
// A claim with no locator, and one whose locator names no pod, holds no such
// process: suspending, failing or retiring a claim ends what the machine had
// with its process, and the claim gives up its locator with it (letGo), so
// such a claim calls nothing and no shape is owed to it. A claim recording no
// contract reports nothing either.
func (c Claim) RecordsContract() bool {
	return c.Locator != nil && c.Locator.Sandbox != nil && c.PluginContract != 0
}

func (m *Machine) metrics() *metrics.Registry { return metrics.From(m.ctx) }

type claimTransitionCounts struct {
	retired, refused, held int
}

type claimTransition uint8

const (
	transitionRetired claimTransition = iota
	transitionRefusedTurn
	transitionHeldWake
)

// countClaimTransition delays a count for an owed write until the write lands.
// A refused repair drops the owed mark, including its counts.
func (m *Machine) countClaimTransition(err error, transition claimTransition) {
	if err != nil && SortClaimWriteFailure(err) != WriteOwed {
		return
	}
	if m.owedWrite != nil {
		switch transition {
		case transitionRetired:
			m.owedWrite.counts.retired++
		case transitionRefusedTurn:
			m.owedWrite.counts.refused++
		case transitionHeldWake:
			m.owedWrite.counts.held++
		}
		return
	}
	if err == nil {
		switch transition {
		case transitionRetired:
			m.metrics().ClaimRetired()
		case transitionRefusedTurn:
			m.metrics().TurnRefused(metrics.Role(m.claim.Role))
		case transitionHeldWake:
			m.metrics().Wake(metrics.WakeHeld)
		}
	}
}

func (m *Machine) emitClaimTransitions(counts claimTransitionCounts) {
	for range counts.retired {
		m.metrics().ClaimRetired()
	}
	for range counts.refused {
		m.metrics().TurnRefused(metrics.Role(m.claim.Role))
	}
	for range counts.held {
		m.metrics().Wake(metrics.WakeHeld)
	}
}

// OnTurnStart installs a callback for turns started by this machine.
func (m *Machine) OnTurnStart(fn func(int64, time.Time)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.onTurnStart = fn
}

// ClaimSeries reads published claims without taking their machine locks.
func ClaimSeries(machines func() []*Machine) metrics.ClaimSource {
	return func() []metrics.ClaimSnapshot {
		all := machines()
		claims := make([]metrics.ClaimSnapshot, 0, len(all))
		for _, machine := range all {
			c := machine.Published()
			_, open := c.OpenTurn()
			claims = append(claims, metrics.ClaimSnapshot{
				Role: string(c.Role), State: string(c.State), Retired: c.State == StateRetired,
				OpenTurn: c.State == StateWorking && open, RecordsContract: c.RecordsContract(), PluginContract: c.PluginContract,
			})
		}
		return claims
	}
}
