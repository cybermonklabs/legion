package supervise

import "github.com/sjawhar/legion/daemon/internal/runtime"

type outdatedByUpdate struct {
	delivery string
	revision WorkRevision
}

func (m *Machine) markUpdateRetry(d *Delivery, refused uint64) {
	if !d.PhaseAssignment || m.claim.RecordedSessionBackend() != runtime.BackendCodex ||
		m.updateOutdated != (outdatedByUpdate{delivery: d.ID, revision: m.claim.WorkRevision}) {
		return
	}
	revision := m.claim.WorkRevision
	if d.UpdateRetryRevision == nil || *d.UpdateRetryRevision != revision ||
		d.UpdateRetryAfter.Generation != m.claim.Generation {
		d.UpdateRetryAfter = RetryAfterTurn{Generation: m.claim.Generation, Sequence: refused}
	}
	d.UpdateRetryRevision = &revision
}

func (m *Machine) updateRetryTurnStands(d *Delivery, sequence uint64) bool {
	after := d.UpdateRetryAfter
	if after.Sequence == 0 || after.Generation != m.claim.Generation {
		return true
	}
	return sequence > after.Sequence
}

func (m *Machine) updateRetryOwnsResult(p *Delivery, id string) bool {
	i := m.issuedAt(p.ID, id)
	return i >= 0 && m.issued[i].RetryRevision != nil && *m.issued[i].RetryRevision == *p.UpdateRetryRevision
}

func (m *Machine) retryRevisionMayMove(id string) bool {
	for _, s := range m.issued {
		if s.delivery == id && s.Generation == m.claim.Generation && s.RetryRevision != nil {
			return false
		}
	}
	return true
}
