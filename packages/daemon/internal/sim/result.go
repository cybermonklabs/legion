package sim

import (
	"strconv"
	"time"
)

// Result is what a run answers: the rules it took, each with the parameters its name gave, the
// seed its draws read, what became of each issue of the window, and the measures of the spec's
// R4 over its own work (Scorecard). It is a value that marshals to JSON.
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
	// Scorecard is the measures of R4 read from the run's own work, by the code a window's
	// record is read by (Measure).
	Scorecard Scorecard `json:"scorecard"`
	// Distributions is each distribution the run drew a length from (R2).
	Distributions []Distribution `json:"distributions,omitempty"`
	// EntryVerdicts holds the optional merge rule's own verdict of each pull request entering a
	// queue: one row for each waiting entry of each entry step. EntryVerdictCounts counts those
	// rows by kind, and OtherVerdictCounts counts by kind every other pull request's verdict at
	// those steps, which no row keeps. EntryVerdictBound is the most rows a run keeps
	// (MaxEntryVerdicts). Report keeps the first seed's values.
	EntryVerdicts      []EntryVerdict `json:"entryVerdicts,omitempty"`
	EntryVerdictCounts map[string]int `json:"entryVerdictCounts,omitempty"`
	OtherVerdictCounts map[string]int `json:"otherVerdictCounts,omitempty"`
	EntryVerdictBound  int            `json:"entryVerdictBound,omitempty"`
	// Questions is the optional merge rule's account of the Git questions it planned at those
	// steps, one for each repository it observes, in the order of their names. Report keeps the
	// first seed's.
	Questions []QuestionReport `json:"questions,omitempty"`
}

// QuestionReport is one repository's Git questions over a run's entry steps. Steps is the
// entry steps observed, and Unplanned those with no read moment or no base commit, at which no
// conflict question is listed. Asked is the conflict questions listed over the steps, a
// question listed at several steps counted at each, and MaxPerStep the most listed at one step;
// Distinct is the different questions among them. Covered is the listed questions a recorded
// Git gap makes unknown, and Unanswered the others that had no answer, or an error answer, once
// the run had asked its source of Git answers. CarryAsked and CarryDistinct count the
// forward-merge carry questions likewise. A distinct count past the observer's bound stops
// growing, and its Capped field says the count is then a lower bound.
type QuestionReport struct {
	Repo                string `json:"repo"`
	Steps               int    `json:"steps"`
	Unplanned           int    `json:"unplanned"`
	Asked               int    `json:"asked"`
	Distinct            int    `json:"distinct"`
	DistinctCapped      bool   `json:"distinctCapped"`
	Covered             int    `json:"covered"`
	Unanswered          int    `json:"unanswered"`
	MaxPerStep          int    `json:"maxPerStep"`
	CarryAsked          int    `json:"carryAsked"`
	CarryDistinct       int    `json:"carryDistinct"`
	CarryDistinctCapped bool   `json:"carryDistinctCapped"`
}

// MaxEntryVerdicts is the most entry verdict rows a run keeps (Result.EntryVerdicts). An observer
// that would keep one more fails the run through its ObservationErr, naming the bound and the
// repository and moment where it was reached: no row is dropped and none is cut short.
const MaxEntryVerdicts = 50000

// EntryVerdict is the verdict of the pull request Entry when it asks to enter Repo's queue, so
// PullRequest is Entry; Kind "no-verdict" marks an entering pull request the evaluation gave
// no verdict. At is the run's moment in RFC3339Nano. Kind, Unread and Line are otherwise the
// evaluator's own words; Missing names feed fields unavailable for this reading.
// QueueCap 0 means no cap; ApprovalMode "review" reads reviews, not an approval check.
type EntryVerdict struct {
	Repo         string   `json:"repo"`
	At           string   `json:"at"`
	Entry        int      `json:"entry"`
	PullRequest  int      `json:"pullRequest"`
	Head         string   `json:"head"`
	Kind         string   `json:"kind"`
	Unread       []string `json:"unread,omitempty"`
	Missing      []string `json:"missing,omitempty"`
	Line         string   `json:"line"`
	QueueCap     uint     `json:"queueCap"`
	ApprovalMode string   `json:"approvalMode"`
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

// Moment is a moment as the simulator writes one for a person to read: the record's own
// format, and "none" for a moment no run reached.
func Moment(at time.Time) string {
	if at.IsZero() {
		return "none"
	}
	return at.UTC().Format(time.RFC3339)
}

// Number is a value as the simulator writes one for a person to read: its shortest form that
// reads back as the same number.
func Number(value float64) string {
	return strconv.FormatFloat(value, 'g', -1, 64)
}
