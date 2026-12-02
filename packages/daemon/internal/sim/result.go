package sim

import "time"

// Result is what a run answers: the rules it took, each with the parameters its name gave, the
// seed its draws read, and what became of each issue of the window. The measures of the spec's
// R4 come with the step that builds them; this is the run itself, as a value that marshals to
// JSON.
type Result struct {
	// Rules is the name each kind of rule was picked by, parameters and all.
	Rules map[Kind]string `json:"rules"`
	// Seed is the seed the run's draws read.
	Seed uint64 `json:"seed"`
	// Issues is what became of each issue the window holds, by key.
	Issues map[string]IssueResult `json:"issues"`
	// Conflicts is what the run decided of each conflict question it met, with the count of
	// each kind of decision (R2).
	Conflicts ConflictReport `json:"conflicts"`
	// UnrecordedSignals names each signal of R11 that the window records nowhere, in R11's
	// order: a signal with no record gives no reading at any pass, and a reading the window
	// does not hold holds no start, whatever limit a rule sets on it. A window collected over a
	// span whose deployment kept no record of the provider's minutes names the provider here.
	UnrecordedSignals []string `json:"unrecordedSignals,omitempty"`
}

// IssueResult is one issue's run: when it first started, each of the cap's slots it took and
// gave back, and when it was done. A moment the run never reached is the zero time.
type IssueResult struct {
	FirstStart time.Time  `json:"firstStart,omitzero"`
	Slots      []SlotSpan `json:"slots,omitempty"`
	Done       time.Time  `json:"done,omitzero"`
}

// SlotSpan is one of the cap's slots an issue held, from the moment it took it to the moment it
// gave it back; Given is the zero time for a slot the issue still held at the window's end.
type SlotSpan struct {
	Taken time.Time `json:"taken"`
	Given time.Time `json:"given,omitzero"`
}
