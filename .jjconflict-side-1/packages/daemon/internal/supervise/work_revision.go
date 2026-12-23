package supervise

import (
	"errors"
	"math"
	"slices"
)

var errWorkRevisionPending = errors.New("work invalidation remains to be recorded")

var (
	// ErrWorkAdvanceTooLarge means the proposed revision does not fit the store's bigint.
	ErrWorkAdvanceTooLarge = errors.New("work revision does not fit a bigint")
	// ErrWorkAdvanceInvalid means an operation sequence or its current revision is invalid.
	ErrWorkAdvanceInvalid = errors.New("invalid work revision operation")
)

// Apply validates the pending operations and returns the revision and last operation they leave.
// changed is false when the full sequence already committed.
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

// invalidateWork records a real loss or an interrupted assignment. The operation's id stays
// unchanged across an owed write, so a committed write whose reply was lost is not counted twice.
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

// confirmWork drops the prefix the successful claim transaction recorded.
func (m *Machine) confirmWork(written WorkAdvance) {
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

// rereadWork keeps later invalidations across a rebuild. Operations already present on the row
// are removed; the rest stay owed and make the local certificate ineligible until written.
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
