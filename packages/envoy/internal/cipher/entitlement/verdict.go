package entitlement

import "strconv"

// Kind is what the view answers for one person (View.Check).
type Kind int

const (
	// Entitled is a person a roster group lists by a membership that has not ended, and every
	// Google service account, which is no person and which the roster does not judge.
	Entitled Kind = iota
	// NotEntitled is a person, of the Workspace or outside it, whom no roster group lists, or
	// whose every membership of one has reached its end time.
	NotEntitled
	// Unknown is every person while the view cannot tell: before its first good full read, from
	// the moment its last good full read is as old as the maximum age, and from the moment it has
	// had neither a live notification channel nor a good full read for the fail-closed span.
	Unknown
)

// String is the kind's name, as a log line or a test's failure prints it.
func (k Kind) String() string {
	switch k {
	case Entitled:
		return "Entitled"
	case NotEntitled:
		return "NotEntitled"
	case Unknown:
		return "Unknown"
	}
	return "Kind(" + strconv.Itoa(int(k)) + ")"
}

// Verdict is the view's answer for one person.
type Verdict struct {
	Kind Kind
	// Reason is why the view cannot tell, for Unknown alone: fixed words, which never carry a
	// Google answer's text.
	Reason string
}
