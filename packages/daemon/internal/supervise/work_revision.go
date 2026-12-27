package supervise

import (
	"errors"
	"math"
	"slices"
)

var errWorkRevisionPending = errors.New("work invalidation remains to be recorded")

var (
	ErrWorkAdvanceTooLarge = errors.New("work revision does not fit a bigint")
	ErrWorkAdvanceInvalid  = errors.New("invalid work revision operation")
)

func (advance WorkAdvance) Apply(current WorkRevision, last string, proposed WorkRevision) (revision WorkRevision, operation string, changed bool, err error) {
	if len(advance.IDs) == 0 {
		return current, last, false, nil
	}
	if uint64(advance.Base) > math.MaxInt64 || uint64(len(advance.IDs)) > math.MaxInt64-uint64(advance.Base) {
		return 0, "", false, ErrWorkAdvanceTooLarge
	}
	if proposed != advance.Base+WorkRevision(len(advance.IDs)) {
		return 0, "", false, ErrWorkAdvanceInvalid
	}
	for i, id := range advance.IDs {
		if id == "" || slices.Contains(advance.IDs[:i], id) {
			return 0, "", false, ErrWorkAdvanceInvalid
		}
	}
	prefix := 0
	if last != "" {
		if i := slices.Index(advance.IDs, last); i >= 0 {
			prefix = i + 1
		}
	}
	if current != advance.Base+WorkRevision(prefix) {
		return 0, "", false, ErrWorkAdvanceInvalid
	}
	if prefix == len(advance.IDs) {
		return current, last, false, nil
	}
	return proposed, advance.IDs[len(advance.IDs)-1], true, nil
}

func (m *Machine) invalidateWork(id string) {
	if id == "" || id == m.claim.WorkRevisionOp || slices.Contains(m.workAdvance.IDs, id) {
		return
	}
	if len(m.workAdvance.IDs) == 0 {
		m.workAdvance.Base = m.claim.WorkRevision
	}
	m.workAdvance.IDs = append(m.workAdvance.IDs, id)
	m.claim.WorkRevision = m.workAdvance.Base + WorkRevision(len(m.workAdvance.IDs))
	m.claim.CompletedPhase = PhaseCompletion{}
	m.completedTask = ""
}

func (m *Machine) confirmWork(written WorkAdvance) {
	m.clearedAtEpoch = 0
	if len(written.IDs) == 0 || len(written.IDs) > len(m.workAdvance.IDs) ||
		written.Base != m.workAdvance.Base || !slices.Equal(written.IDs, m.workAdvance.IDs[:len(written.IDs)]) {
		return
	}
	m.claim.WorkRevisionOp = written.IDs[len(written.IDs)-1]
	m.workAdvance.IDs = m.workAdvance.IDs[len(written.IDs):]
	if len(m.workAdvance.IDs) == 0 {
		m.workAdvance = WorkAdvance{}
	} else {
		m.workAdvance.Base += WorkRevision(len(written.IDs))
	}
}

func (m *Machine) rereadWork(row *Claim) WorkAdvance {
	advance := m.workAdvance
	if len(advance.IDs) == 0 {
		return WorkAdvance{}
	}
	if i := slices.Index(advance.IDs, row.WorkRevisionOp); i >= 0 && row.WorkRevision == advance.Base+WorkRevision(i+1) {
		advance.IDs = advance.IDs[i+1:]
	}
	if len(advance.IDs) == 0 {
		return WorkAdvance{}
	}
	advance.Base = row.WorkRevision
	row.WorkRevision += WorkRevision(len(advance.IDs))
	row.CompletedPhase = PhaseCompletion{}
	return advance
}
