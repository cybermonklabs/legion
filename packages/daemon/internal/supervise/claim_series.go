package supervise

import (
	"time"

	"github.com/sjawhar/legion/daemon/internal/metrics"
)

func (m *Machine) metrics() *metrics.Registry { return metrics.From(m.ctx) }

// seedHelloHistory uses only states a first hello must already have reached.
func (m *Machine) seedHelloHistory(c Claim) {
	m.helloGeneration = c.Generation
	switch c.State {
	case StateShimConnected, StateRegistered, StateReady, StateWorking, StateIdle:
		m.helloSeen = true
	}
}

// noteHello counts only an accepted hello after the first of its generation.
// It runs before the transition table so even a hello that state ignores is remembered.
func (m *Machine) noteHello(generation uint64) {
	if m.helloGeneration != generation {
		m.helloGeneration, m.helloSeen = generation, false
	}
	if m.helloSeen { m.metrics().StreamReconnect("shim") }
	m.helloSeen = true
}

// OnTurnStart installs the callback for the start of a turn.
func (m *Machine) OnTurnStart(fn func(Claim, time.Time)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.onTurnStart = fn
}

// RecordsContract reports whether the claim records a pod process's plugin contract.
func (c Claim) RecordsContract() bool {
	return c.Locator != nil && c.Locator.Sandbox != nil && c.PluginContract != 0
}

// ClaimSeries reads published claims without waiting for a machine's decision lock.
func ClaimSeries(machines func() []*Machine) metrics.ClaimSource {
	return func() []metrics.ClaimSnapshot {
		all := machines()
		claims := make([]metrics.ClaimSnapshot, 0, len(all))
		for _, m := range all {
			c := m.Published()
			_, open := c.OpenTurn()
			claims = append(claims, metrics.ClaimSnapshot{
				Role: string(c.Role), State: string(c.State), Retired: c.State == StateRetired,
				OpenTurn: c.State == StateWorking && open, RecordsContract: c.RecordsContract(), PluginContract: c.PluginContract,
			})
		}
		return claims
	}
}
