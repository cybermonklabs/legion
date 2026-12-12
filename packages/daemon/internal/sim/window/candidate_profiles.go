package window

import "time"

// EntryNativeNextChange names an entry opened by the committed native transition.
const EntryNativeNextChange = "native-next-change"

// TaskPhaseMove preserves a multi-task emitter's task phase separately from the
// issue's physical phase. Aggregate work segments never substitute task.To for IssuePhase.
type TaskPhaseMove struct {
	At         time.Time `json:"at"`
	Task       string    `json:"task"`
	From       string    `json:"from"`
	To         string    `json:"to"`
	IssuePhase string    `json:"issuePhase"`
	Trigger    string    `json:"trigger"`
}

// RunRetroLine is a persisted run's retro line, or a native opening that proves that line for
// the issue/run it explicitly names. Absence is not false: carried and legacy runs can differ
// from a release's default for newly started runs (4803fa09 and fca92741 record.RunRetro).
// Evidence identifies the retained source, never a source-code citation standing in for data.
type RunRetroLine struct {
	At          time.Time `json:"at"`
	Generation  uint64    `json:"generation"`
	BesideMerge bool      `json:"besideMerge"`
	Evidence    string    `json:"evidence"`
}

// RankRead is independently retained native rank state whose currentness is established over
// [From, To); zero To means open-ended. The interval includes event/read-set and boot fences, not just a read time.
// The fca92741 native logs do not contain successful decision payloads. The delivery-rank lines
// of a later build do, and the raw reader reads each state from them (raw.RankTaken,
// raw.RankUnread, raw.RankAtStart); a fixture can supply one too, and a build never fabricates one
// from grants or silence.
type RankRead struct {
	From     time.Time     `json:"from"`
	To       time.Time     `json:"to,omitzero"`
	Evidence string        `json:"evidence"`
	Decision *RankDecision `json:"decision,omitempty"`
	Unread   string        `json:"unread,omitempty"`
}

// RankDecision is the frozen fca92741 record.RankDecision payload. Waiting and Returned are
// the request's exact inputs retained by the daemon, not inferred from the response's order.
type RankDecision struct {
	Project      string       `json:"project"`
	Setting      string       `json:"rank_order"`
	Bands        []RankBand   `json:"bands"`
	First        string       `json:"first"`
	Holders      []RankHolder `json:"holders"`
	ReadSet      RankReadSet  `json:"read_set"`
	HiddenInputs bool         `json:"hidden_inputs"`
	ReadAt       time.Time    `json:"read_at"`
	RequestedAt  time.Time    `json:"requested_at"`
	Waiting      []string     `json:"waiting"`
	Returned     []string     `json:"returned"`
}

// RankBand holds the two parts of a band in a retained fca92741 delivery-rank decision.
type RankBand struct {
	Band     string   `json:"band"`
	Returned []string `json:"returned"`
	Starting []string `json:"starting"`
}

// RankHolder says whether the decision's First ranks above a slot holder.
type RankHolder struct {
	Issue      string `json:"issue"`
	BelowFirst bool   `json:"below_first"`
}

// RankReadSet gives the last Dispatch sequence read for each visible input.
type RankReadSet struct {
	Issues   map[string]int64 `json:"issues"`
	Projects map[string]int64 `json:"projects"`
}

// ConflictRead is the retained native input of one ConflictNeedsMerge evaluation.
// Evidence identifies its source. HeadSHA, BaseSHA and ReadAt bind it to the exact
// merge-state answer, never to an Actions history or another head/base/read.
// Within a matched input nil Rules means native rules unread; a nil HeadChecks,
// Green or Results instead means that particular historical fact was not retained.
type ConflictRead struct {
	Evidence        string            `json:"evidence"`
	ReadAt          time.Time         `json:"readAt"`
	HeadSHA         string            `json:"headSha"`
	BaseSHA         string            `json:"baseSha"`
	Rules           *ConflictRules    `json:"rules,omitempty"`
	HeadChecks      *string           `json:"headChecks,omitempty"`
	Green           *[]string         `json:"green,omitempty"`
	Results         *[]string         `json:"results,omitempty"`
	State           *ConflictState    `json:"state,omitempty"`
	Reviewer        *ConflictReviewer `json:"reviewer,omitempty"`
	HeldFrom        string            `json:"heldFrom,omitempty"`
	HeldForChildren bool              `json:"heldForChildren,omitempty"`
}

// ConflictRules is the native base-rule reading, not merge-queue settings.
type ConflictRules struct {
	Unread   string   `json:"unread,omitempty"`
	Strict   bool     `json:"strict,omitempty"`
	Required []string `json:"required,omitempty"`
}

// ConflictReviewer retains the phase row used by ReviewedConflictingHead. A nil
// row in a matched ConflictRead is a source-proven absence of a technical handoff.
type ConflictReviewer struct {
	HandoffRecord string `json:"handoffRecord"`
	HandoffCommit string `json:"handoffCommit"`
	Decision      string `json:"decision,omitempty"`
}

// ConflictState is independently retained native state at this read or entry.
// A present state asserts the stored ConflictHead, First and Ask: nil First/Ask
// means the native record held none, not absence inferred from the log.
type ConflictState struct {
	Issue        string             `json:"issue"`
	Generation   uint64             `json:"generation"`
	Task         string             `json:"task,omitempty"`
	CurrentHead  string             `json:"currentHead"`
	Base         string             `json:"base"`
	PullState    string             `json:"pullState"`
	ConflictHead string             `json:"conflictHead,omitempty"`
	First        *ConflictFirstRead `json:"first,omitempty"`
	Ask          *ConflictAsk       `json:"ask,omitempty"`
	StateReadAt  time.Time          `json:"stateReadAt,omitzero"`
	TaskLine     []string           `json:"taskLine"`
	Place        *ConflictPlace     `json:"place,omitempty"`
	Lingers      *bool              `json:"lingers,omitempty"`
}

// ConflictFirstRead names the pending native confirmation by head and base
// branch name, not base commit.
type ConflictFirstRead struct {
	Head string    `json:"head"`
	Base string    `json:"base"`
	At   time.Time `json:"at"`
}

// ConflictAsk retains the native ask, including its landed/withdrawn state.
// Empty Role is the native legacy implementer default.
type ConflictAsk struct {
	Head      string    `json:"head"`
	Base      string    `json:"base"`
	Role      string    `json:"role,omitempty"`
	Phase     string    `json:"phase"`
	AskedAt   time.Time `json:"askedAt"`
	Landed    string    `json:"landed,omitempty"`
	Withdrawn bool      `json:"withdrawn,omitempty"`
}

// ConflictPlace is the task's native act: step (one-based Position), retro or
// merge. A phase name cannot locate one of several deployment-defined steps.
type ConflictPlace struct {
	Kind     string `json:"kind"`
	Position int    `json:"position,omitempty"`
}

// ConflictEntry qualifies an actual phase entry, independently of worker end.
// At and Phase must match its PhaseMove, whose Task must match State.Task.
// No later read is synthesized from it.
// NoPullRequest is an entry whose own task has no pull request while another task of the issue
// has one: the daemon reads only the entered task's pull request at an entry
// (PullRequestOfTask) and acts on nothing there. Such an entry holds no Repo, PullRequest or
// State. A window built before the field holds none, and every entry it holds names its PR.
type ConflictEntry struct {
	Evidence        string         `json:"evidence"`
	At              time.Time      `json:"at"`
	Phase           string         `json:"phase"`
	NoPullRequest   bool           `json:"noPullRequest,omitempty"`
	Repo            string         `json:"repo"`
	PullRequest     int            `json:"pullRequest"`
	State           *ConflictState `json:"state,omitempty"`
	HeldFrom        string         `json:"heldFrom,omitempty"`
	HeldForChildren bool           `json:"heldForChildren,omitempty"`
}
