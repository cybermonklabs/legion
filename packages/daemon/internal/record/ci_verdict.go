package record

import "github.com/sjawhar/envoy/cicase"

// CIState is what the one rule of a check that a CI job runs (CIVerdict) reads of its state at a
// head: what fails there and what passes there. The rule is declared here, below every reader,
// so the workflow's fix and its hold of a task's end, and the held list that names what holds
// that end (EndHoldsOf), read one rule.
type CIState int

const (
	// CIUnknownKind is a check of which the daemon holds no state at the head, so whether a CI
	// job runs it is not known yet.
	CIUnknownKind CIState = iota
	// CINotCI is a check that no CI job runs: its state carries no ci_case.
	CINotCI
	// CIRunning is a check whose CI job has not ended at the head.
	CIRunning
	// CIPassed is a check whose CI job ended at the head and that reads yes there.
	CIPassed
	// CIFailed is a check whose CI job ended at the head without a pass.
	CIFailed
)

// CINotCompleted is the case of a check CI proves whose run at the head has not concluded.
const CINotCompleted = "not_completed"

// CIVerdict is the one rule of a check that a CI job runs, on state, the state the daemon holds
// of it at a head, held false for none: what fails at a head and what passes there. No state held
// is CIUnknownKind, and a state with no ci_case is CINotCI. A case of a job that has not ended, or
// whose end Dispatch could not read (cicase.NotEnded, the list Dispatch writes those cases from),
// is CIRunning, whatever the state reads. Then yes is CIPassed, and every other state is CIFailed:
// the job ended there without a pass, under a case of cicase.Ended. The intake refuses a case
// Dispatch does not publish (cicase.Known), so no other case reaches the rule.
func CIVerdict(state HeldCheckState, held bool) CIState {
	return ciVerdictWaiting(state, held, cicase.NotEnded)
}

// ciVerdictWaiting is CIVerdict with waits saying which cases are of a job that has not ended.
func ciVerdictWaiting(state HeldCheckState, held bool, waits func(ciCase string) bool) CIState {
	switch {
	case !held:
		return CIUnknownKind
	case state.CICase == "":
		return CINotCI
	case waits(state.CICase):
		return CIRunning
	case state.State == StateYes:
		return CIPassed
	default:
		return CIFailed
	}
}

// CIWaits is what of the CI at a head has not passed, head being what the daemon holds of the
// head: each check of the head's set that a CI job may run and that has not passed there
// (CIVerdict's CIUnknownKind, CIRunning or CIFailed), in the set's order. A check that no CI job
// runs waits for nothing, whatever its state, and a set held empty, or not held at all, names
// nothing. It is the one statement of which checks hold a task's end, which the workflow's hold
// of that end waits for and the held list names (EndHoldsOf).
func CIWaits(head HeadStates) []string {
	var waits []string
	for _, check := range head.Checks {
		state, stated := head.States[check]
		switch CIVerdict(state, stated) {
		case CIUnknownKind, CIRunning, CIFailed:
			waits = append(waits, check)
		}
	}
	return waits
}
