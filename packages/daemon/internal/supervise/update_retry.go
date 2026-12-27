package supervise

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func updateAnswerOp(round string, d *Delivery) string {
	return fmt.Sprintf("update:%d:%d:%s%s", d.Generation, len(round), round, d.ID)
}

func updateAnswerOutdated(operation string, d *Delivery) bool {
	rest, named := strings.CutPrefix(operation, fmt.Sprintf("update:%d:", d.Generation))
	if !named {
		return false
	}
	size, round, split := strings.Cut(rest, ":")
	length, err := strconv.Atoi(size)
	return split && err == nil && length >= 0 && length <= len(round) && round[length:] == d.ID
}

func (m *Machine) workRevisionOp() string {
	if unwritten := m.workAdvance.IDs; len(unwritten) > 0 {
		return unwritten[len(unwritten)-1]
	}
	return m.claim.WorkRevisionOp
}

func (m *Machine) markUpdateRetry(d *Delivery) {
	if !d.PhaseAssignment || d.PhaseAssignmentRevision+1 != m.claim.WorkRevision ||
		m.claim.RecordedSessionBackend() != runtime.BackendCodex ||
		!updateAnswerOutdated(m.workRevisionOp(), d) {
		return
	}
	revision := m.claim.WorkRevision
	d.UpdateRetryRevision = &revision
}

func (m *Machine) updateRetryTurnStands(sequence uint64) bool {
	window, generation := m.claim.TurnOutcomes, m.claim.Generation
	if sequence == 0 {
		return false
	}
	for i := len(window) - 1; i >= 0 && window[i].Generation == generation; i-- {
		if window[i].Refused {
			return sequence > window[i].Sequence
		}
	}
	if len(window) >= m.turnOutcomeWindow() && window[0].Generation == generation {
		return sequence > window[0].Sequence
	}
	return true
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
