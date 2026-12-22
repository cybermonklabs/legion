package admit

import "github.com/sjawhar/legion/daemon/internal/intake"

// sourcedAt is fact as a listing's preparation leaves it once it has taken the author of the
// status change at seq from the issue's event log (intake.DispatchIssue.TakeStatusSource).
func sourcedAt(fact intake.DispatchIssue, seq int64) intake.DispatchIssue {
	fact.StatusSourced, fact.StatusSourceSeq = true, seq
	return fact
}
