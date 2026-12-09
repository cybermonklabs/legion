package sim

import (
	"fmt"
	"slices"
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
	// Questions is the optional merge rule's account of the Git questions it planned at the
	// moments it judged, and of its merge list (QuestionReport.Listing), one for each repository
	// it observes, in the order of their names. Report keeps the first seed's.
	Questions []QuestionReport `json:"questions,omitempty"`
	// RuleJudgement is the optional merge rule's judgement of the verdicts it observed against
	// assertions of the merge window's rules over the recorded facts (RuleJudge), nil for a
	// rule that judges none. Report keeps the first seed's.
	RuleJudgement *RuleJudgement `json:"ruleJudgement,omitempty"`
}

// QuestionReport is one repository's Git questions over the snapshots a run judged. Steps is the
// judgements (RuleJudgement.Judgements, of this repository), and Unplanned those with no read
// moment or no base commit, at which no conflict question is listed. Asked is the conflict
// questions listed over the judgements, a question listed at several counted at each, and
// MaxPerStep the most listed at one; Distinct is the different questions among them. Between is
// the judgements at a recorded moment rather than at a step of the queue (RuleJudgement's
// Between and AfterSteps), and BetweenAsked the conflict questions listed at those, so that the
// steps' own judgements and questions are Steps less Between and Asked less BetweenAsked; the
// distinct counts cover both. Covered is the listed questions a recorded Git gap makes unknown,
// and Unanswered the others that had no answer, or an error answer, once the run had asked its
// source of Git answers. CarryAsked and CarryDistinct count the forward-merge carry questions
// likewise. A distinct count past the observer's bound stops growing, and its Capped field says
// the count is then a lower bound. Every count but Listing's is of the entry-base family of
// questions; Listing is the merge lister's account, its second family counted apart.
type QuestionReport struct {
	Repo                string        `json:"repo"`
	Steps               int           `json:"steps"`
	Between             int           `json:"between"`
	Unplanned           int           `json:"unplanned"`
	Asked               int           `json:"asked"`
	BetweenAsked        int           `json:"betweenAsked"`
	Distinct            int           `json:"distinct"`
	DistinctCapped      bool          `json:"distinctCapped"`
	Covered             int           `json:"covered"`
	Unanswered          int           `json:"unanswered"`
	MaxPerStep          int           `json:"maxPerStep"`
	CarryAsked          int           `json:"carryAsked"`
	CarryDistinct       int           `json:"carryDistinct"`
	CarryDistinctCapped bool          `json:"carryDistinctCapped"`
	Listing             ListingReport `json:"listing"`
}

// MaxListedMerges is the most merges a run lists (ListingReport.Merges, over every repository),
// each printed whole. An observer that would list one more fails the run through its
// ObservationErr (ObservationError), naming the bound and the repository and moment where it was
// reached: the run is refused and gives no result, so no listed merge is dropped unseen.
const MaxListedMerges = 10000

// ListingReport is one repository's historical merge list: at the queue entry of each pull request
// M whose recorded stay ended in a merge, each other pull request H of that moment's snapshot is a
// pair (Considered). A pair is excluded, which asks Git nothing, where the record shows H merged at
// or before M's merge, or where the rule judge reads H not ready or M not strictly below H by the
// spec's effective delivery rank (Excluded, and ExcludedBy by reason). It qualifies where the rule
// judge reads H ready and M below H (Qualified). A pair whose readiness or rank the facts leave
// open, read at a moment that is not M's recorded entry, or whose two Git answers are not both
// read, is unjudged under its reason (Unjudged), never excluded and never listed. Each qualified
// pair asks Git two questions, whether H's head lands on the base just before M's merge (the parent
// of M's squash commit) and on the squash commit itself: Answered counts the pairs whose two
// answers were read, Clean those of them whose head landed before the merge, and Listed those of
// them whose head no longer lands after it, each kept whole in Merges. Complete is true only where
// no pair is unjudged. Asked counts the listing questions listed, a question listed at several
// pairs counted at each, Distinct the different ones, capped as the entry-base count is
// (DistinctCapped), and Overlap the distinct listing questions the entry-base family lists too, a
// lower bound where either family's distinct count stopped growing (OverlapCapped). Bound is
// MaxListedMerges.
type ListingReport struct {
	Considered     int           `json:"considered"`
	Excluded       int           `json:"excluded"`
	ExcludedBy     []ListingGap  `json:"excludedBy"`
	Qualified      int           `json:"qualified"`
	Unjudged       []ListingGap  `json:"unjudged"`
	Answered       int           `json:"answered"`
	Clean          int           `json:"clean"`
	Listed         int           `json:"listed"`
	Complete       bool          `json:"complete"`
	Asked          int           `json:"asked"`
	Distinct       int           `json:"distinct"`
	DistinctCapped bool          `json:"distinctCapped"`
	Overlap        int           `json:"overlap"`
	OverlapCapped  bool          `json:"overlapCapped"`
	Merges         []ListedMerge `json:"merges"`
	Bound          int           `json:"bound"`
}

// ListingGap counts the pairs of a merge list one kind of fact, Reason, excluded, or one kind of
// missing fact left unjudged.
type ListingGap struct {
	Reason string `json:"reason"`
	Count  int    `json:"count"`
}

// ListedMerge is one merge a merge list holds: the pull request Merge (M) of the issue MergeIssue,
// which entered the run's queue at Entered (the record's stay entered at RecordedEntered) and
// merged at Merged as the record shows it, by the squash commit Squash on the base branch, whose
// parent there is Parent; and the pull request Head (H) at HeadSHA, ready at M's entry and above M
// by the spec's effective delivery rank, which landed cleanly on Parent and no longer lands on
// Squash. MergeRanks and HeadRanks are the ranks each counts at by its issue, as the rule judge
// read them. Verdict, Line and Holders are the window's verdict of M at its queue entry, and
// NamesHead whether that verdict names H as a holder. Moments are RFC3339Nano.
type ListedMerge struct {
	Repo            string       `json:"repo"`
	Merge           int          `json:"merge"`
	MergeIssue      string       `json:"mergeIssue"`
	Entered         string       `json:"entered"`
	RecordedEntered string       `json:"recordedEntered"`
	Merged          string       `json:"merged"`
	Squash          string       `json:"squash"`
	Parent          string       `json:"parent"`
	Head            int          `json:"head"`
	HeadSHA         string       `json:"headSha"`
	MergeRanks      []ListedRank `json:"mergeRanks"`
	HeadRanks       []ListedRank `json:"headRanks"`
	Verdict         string       `json:"verdict"`
	Line            string       `json:"line"`
	Holders         []int        `json:"holders"`
	NamesHead       bool         `json:"namesHead"`
}

// ListedRank is one rank a pull request counts at by its issue (R1, R19): the issue, its project,
// its resolved priority ("" for none) and its board rank. A pull request of no issue counts at one
// rank with no issue, which ranks lowest.
type ListedRank struct {
	Issue    string `json:"issue"`
	Project  string `json:"project"`
	Priority string `json:"priority"`
	Board    string `json:"board"`
}

// MaxEntryVerdicts is the most entry verdict rows a run keeps (Result.EntryVerdicts). An observer
// that would keep one more fails the run through its ObservationErr (ObservationError), naming
// the bound and the repository and moment where it was reached: the run is refused and gives no
// result, so no row is dropped or cut short unseen.
const MaxEntryVerdicts = 50000

// EntryVerdict is the verdict of the pull request Entry when it asks to enter Repo's queue, so
// PullRequest is Entry; Kind "no-verdict" marks an entering pull request the evaluation gave
// no verdict. At is the run's moment in RFC3339Nano. Kind, Unread and Line are otherwise the
// evaluator's own words; Missing names feed fields unavailable for this reading.
// QueueCap is the queue cap the snapshot was prepared with, a setting of the run, 0 for none;
// ApprovalMode "review" reads reviews, not an approval check.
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

// MaxRuleBreaks is the most rule breaks a run keeps (RuleJudgement.Breaks), each printed whole.
// An observer that finds one more fails the run through its ObservationErr (ObservationError),
// naming the bound and the repository and moment where it was reached: the run is refused and
// gives no result, so no report is printed, and no break is dropped unseen.
const MaxRuleBreaks = 10000

// RuleJudgement is a merge rule's judgement of the verdicts the canonical evaluator returned at
// the moments it judged, against assertions of the merge window's rules written again from the
// spec over the recorded facts (R24). Checked and Unjudged are kept apart: a predicate the facts
// of a moment settle counts in Checked whatever its answer, and one they leave open counts in
// Unjudged under its reason, never as a pass. A violation one of the four known causes of the
// evaluator's old rank explains counts in Known under its cause, a failure apart and never an
// agreement; every other violation is a rule break, kept whole in Breaks, and fails the run
// (Failure). A count of verdict kinds is never a count of rule breaks.
type RuleJudgement struct {
	// Base is what the run-time probe found of the evaluator's rank, once before the first
	// moment, and OneRank whether it has every feature of the spec's one rank. FullConformance
	// is OneRank: while the evaluator has the old rank, the run does not prove full
	// conformance, whatever it finds.
	Base            RankBase `json:"base"`
	OneRank         bool     `json:"oneRank"`
	FullConformance bool     `json:"fullConformance"`
	// Caps is the queue cap each observed repository's snapshots were prepared with, 0 for
	// none: settings of the run, the window's configured caps (R26), never recorded history.
	Caps []QueueCapSetting `json:"caps"`
	// Moments is the moments judged, one for each observed repository and instant. Between is
	// those of them judged before a step of the queue that fell since the repository's last
	// judged moment: the replay's first moment, each recorded merge boundary and complete read,
	// and each moment R8's give-way begins. AfterSteps is those judged once the run's loop had
	// ended (EndObserver): each such recorded moment after the repository's last step and the
	// end of the window's reach itself, and every moment of a repository whose queue never
	// stepped. Judgements is the evaluations judged, one more than Moments for each further step
	// at an instant judged already that asked to enter the queue.
	Moments    int `json:"moments"`
	Between    int `json:"between"`
	AfterSteps int `json:"afterSteps"`
	Judgements int `json:"judgements"`
	// Checked counts each predicate of each rule the facts settled, whatever the answer;
	// Unjudged counts each one a kind of missing fact left open, by its reason; Known counts
	// the violations of each known cause of the old rank the evaluator lacks.
	Checked  []RuleCheck  `json:"checked"`
	Unjudged []RuleGap    `json:"unjudged"`
	Known    []KnownCause `json:"known"`
	// Breaks is every rule break, in the order found, and BreakBound the most a run keeps
	// (MaxRuleBreaks).
	Breaks     []RuleBreak `json:"breaks"`
	BreakBound int         `json:"breakBound"`
}

// RankBase is which features of the spec's one rank (R1, R19) the evaluator has, as the run-time
// probe found them: two projects' issues of one priority not tied (CrossProject), board rank
// before priority (BoardFirst), two issues at one board place ordered (TieBreak), and an
// unfinished blocked_by prerequisite raised to the rank of each issue it blocks (BlockedBy).
type RankBase struct {
	CrossProject bool `json:"crossProject"`
	BoardFirst   bool `json:"boardFirst"`
	TieBreak     bool `json:"tieBreak"`
	BlockedBy    bool `json:"blockedBy"`
}

// QueueCapSetting is the queue cap a repository's snapshots were prepared with, 0 for none.
type QueueCapSetting struct {
	Repo string `json:"repo"`
	Cap  uint   `json:"cap"`
}

// RuleCheck counts the evaluations of one predicate of one rule that the facts settled.
type RuleCheck struct {
	Rule      string `json:"rule"`
	Predicate string `json:"predicate"`
	Count     int    `json:"count"`
}

// RuleGap counts the evaluations of one predicate of one rule that one kind of missing fact,
// Reason, left open.
type RuleGap struct {
	Rule      string `json:"rule"`
	Predicate string `json:"predicate"`
	Reason    string `json:"reason"`
	Count     int    `json:"count"`
}

// KnownCause counts the violations one known cause of the evaluator's old rank explains, each a
// known failure counted apart: Cause is one of the causes whose feature the probe found the
// evaluator lacks (RankBase).
type KnownCause struct {
	Cause string `json:"cause"`
	Count int    `json:"count"`
}

// RuleBreak is one verdict that breaks a predicate of a rule and that no known cause explains:
// the repository and the moment (RFC3339Nano), the head the verdict is at, the pull request whose
// verdict it is, the other pull request the predicate read (Holder, 0 for none), and Line, what
// is wrong in plain words.
type RuleBreak struct {
	Rule        string `json:"rule"`
	Predicate   string `json:"predicate"`
	Repo        string `json:"repo"`
	At          string `json:"at"`
	Head        string `json:"head"`
	PullRequest int    `json:"pullRequest"`
	Holder      int    `json:"holder"`
	Line        string `json:"line"`
}

// Failure is the error a run whose judgement holds a rule break ends with once its whole report
// is out (RuleBreaksError), and nil for a judgement with none and for no judgement.
func (j *RuleJudgement) Failure() error {
	if j == nil || len(j.Breaks) == 0 {
		return nil
	}
	return &RuleBreaksError{Breaks: len(j.Breaks)}
}

// clone is a copy of j that shares no slice with it, nil for nil.
func (j *RuleJudgement) clone() *RuleJudgement {
	if j == nil {
		return nil
	}
	out := *j
	out.Caps, out.Checked, out.Unjudged = slices.Clone(j.Caps), slices.Clone(j.Checked), slices.Clone(j.Unjudged)
	out.Known, out.Breaks = slices.Clone(j.Known), slices.Clone(j.Breaks)
	return &out
}

// RuleBreaksError is the failure of a run whose rule judge found Breaks rule breaks.
type RuleBreaksError struct{ Breaks int }

func (e *RuleBreaksError) Error() string {
	if e.Breaks == 1 {
		return "the rule judge found 1 rule break, printed whole in the run's report"
	}
	return fmt.Sprintf("the rule judge found %d rule breaks, each printed whole in the run's report", e.Breaks)
}

// ObservationError is the failure of a run whose merge rule's observation failed once the run
// had begun (EntryObserver's ObservationErr): a bound on its rows or its rule breaks reached, a
// moment it could not judge, or a source of Git answers that failed. The run gives no result. It
// is no call the command line could not run as written.
type ObservationError struct{ Err error }

func (e *ObservationError) Error() string { return "sim: observe merge rule: " + e.Err.Error() }

func (e *ObservationError) Unwrap() error { return e.Err }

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
