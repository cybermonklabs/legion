package cievidence

// Conclusion is a conclusion GitHub gives a check run, a check suite, a job or a workflow run: the
// union of the `conclusion` enums of GitHub's OpenAPI description. The empty Conclusion is a check
// that has none yet.
type Conclusion string

const (
	ConclusionSuccess        Conclusion = "success"
	ConclusionFailure        Conclusion = "failure"
	ConclusionTimedOut       Conclusion = "timed_out"
	ConclusionStartupFailure Conclusion = "startup_failure"
	ConclusionActionRequired Conclusion = "action_required"
	ConclusionStale          Conclusion = "stale"
	ConclusionNeutral        Conclusion = "neutral"
	ConclusionSkipped        Conclusion = "skipped"
	ConclusionCancelled      Conclusion = "cancelled"
	ConclusionPending        Conclusion = "pending"
	ConclusionWaiting        Conclusion = "waiting"
)

// ConclusionClass is what a conclusion proves. Every reader of a conclusion in Envoy classes it by
// this table (Conclusion.Class): the listener's settlement groups, Dispatch's measures and its
// results read, so no two of them can read one conclusion two ways. A reader that only stores a
// conclusion, as Dispatch's delivery intake stores the ones its columns take, classes none.
type ConclusionClass int

const (
	ClassNotCompleted ConclusionClass = iota
	ClassPass
	ClassFail
	ClassNoResult
	ClassCancelled
)

func (c ConclusionClass) String() string {
	switch c {
	case ClassPass:
		return "pass"
	case ClassFail:
		return "fail"
	case ClassNoResult:
		return "no result"
	case ClassCancelled:
		return "cancelled"
	default:
		return "not completed"
	}
}

// conclusionClasses is the one table of classes. A fail is any conclusion that says the work did
// not do what it should: action_required is a run that waits for a person, and startup_failure
// and stale never ran their work. A neutral run, like a skipped one, proves nothing: no result.
var conclusionClasses = map[Conclusion]ConclusionClass{
	ConclusionSuccess:        ClassPass,
	ConclusionFailure:        ClassFail,
	ConclusionTimedOut:       ClassFail,
	ConclusionStartupFailure: ClassFail,
	ConclusionActionRequired: ClassFail,
	ConclusionStale:          ClassFail,
	ConclusionNeutral:        ClassNoResult,
	ConclusionSkipped:        ClassNoResult,
	ConclusionCancelled:      ClassCancelled,
	ConclusionPending:        ClassNotCompleted,
	ConclusionWaiting:        ClassNotCompleted,
	"":                       ClassNotCompleted,
}

// Class is c's class. A conclusion GitHub does not document is a fail, so a new kind of failure
// is never read as a pass.
func (c Conclusion) Class() ConclusionClass {
	if class, known := conclusionClasses[c]; known {
		return class
	}
	return ClassFail
}

// IsExactFailure reports the failure kind required by execution evidence.
// Other members of ClassFail, including timeouts and unknown conclusions, do
// not prove that the work ran and failed.
func (c Conclusion) IsExactFailure() bool { return c == ConclusionFailure }

// IsExactTimeout identifies the timeout kind separately from other failures.
// Recovery uses this distinction to retain its own-timeout evidence rather
// than treating it as an outside cancellation.
func (c Conclusion) IsExactTimeout() bool { return c == ConclusionTimedOut }

// Ended says whether c is the conclusion of a check that has ended: a conclusion the table holds
// whose class is not ClassNotCompleted. It reads the table's own keys rather than Class, which
// reads a conclusion the table does not hold as a fail: that keeps an unknown conclusion from
// passing, and says nothing of whether the check ended. So "", pending, waiting and any
// conclusion the table does not hold are not ended, and a reader that asks whether a word names an
// ended check asks this table rather than a list of its own.
func (c Conclusion) Ended() bool {
	class, known := conclusionClasses[c]
	return known && class != ClassNotCompleted
}

// RanNothing reports whether the run did no work: GitHub concluded it skipped. This is narrower
// than ClassNoResult, which also includes neutral: a neutral run ran and its job chose that
// conclusion. A skipped run says nothing of its check's verdict beside a run of the same name that
// did run, so readers that keep that verdict use this test rather than the no-result class.
func (c Conclusion) RanNothing() bool {
	return c == ConclusionSkipped
}
