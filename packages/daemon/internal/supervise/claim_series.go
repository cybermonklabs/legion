package supervise

import (
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/metrics"
)

// RecordsContract reports whether the claim holds a pod process whose plugin
// contract it records. Claims without a pod locator or a contract record none.
func (c Claim) RecordsContract() bool {
	return c.Locator != nil && c.Locator.Sandbox != nil && c.PluginContract != 0
}

func (m *Machine) metrics() *metrics.Registry { return metrics.From(m.ctx) }

// OnTurnStart installs a callback for turns started by this machine.
func (m *Machine) OnTurnStart(fn func(string, claim.Role, time.Time)) {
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
