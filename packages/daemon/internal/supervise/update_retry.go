package supervise

import "github.com/sjawhar/legion/daemon/internal/runtime"

type outdatedByUpdate struct {
	delivery string
	revision WorkRevision
}

type retryAfterTurn struct {
	delivery   string
	generation uint64
	sequence   uint64
}

func (m *Machine) markUpdateRetry(d *Delivery, refused uint64) {
	if !d.PhaseAssignment || m.claim.RecordedSessionBackend() != runtime.BackendCodex ||
		m.updateOutdated != (outdatedByUpdate{delivery: d.ID, revision: m.claim.WorkRevision}) {
		return
	}
	revision := m.claim.WorkRevision
	d.UpdateRetryRevision = &revision
	m.retryAfter = retryAfterTurn{delivery: d.ID, generation: m.claim.Generation, sequence: refused}
}

func (m *Machine) updateRetryTurnStands(d *Delivery, sequence uint64) bool {
	after := m.retryAfter
	if after.delivery != d.ID || after.generation != m.claim.Generation || after.sequence == 0 {
		return true
	}
	return sequence > after.sequence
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
