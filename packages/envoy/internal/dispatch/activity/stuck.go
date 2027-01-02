package activity

import "time"

// StuckInactivity is how long no record may move an open issue or pull request before the stuck
// list shows it: at least this long before the cut, the item is stuck.
const StuckInactivity = 2 * time.Hour

// ReasonNotRecorded is the reason of a figure that no record of Dispatch or of GitHub gives, such
// as the start of a wait whose opening record is not saved.
const ReasonNotRecorded = "not_recorded"

// The kinds of wait a stuck line names, in StuckWait.Kind.
const (
	WaitBlocker          = "blocker"
	WaitCheck            = "check"
	WaitChangesRequested = "changes_requested"
	WaitQueue            = "queue"
	WaitMerge            = "merge"
	WaitAsk              = "ask"
	WaitReview           = "review"
	WaitAgent            = "agent"
	WaitUnclaimed        = "unclaimed"
	WaitNone             = "none"
)

// The kinds of next actor a stuck line names, in StuckActor.Kind. ActorNone names nobody, and
// the actor's reason then says why the records name nobody.
const (
	ActorSession    = "session"
	ActorPerson     = "person"
	ActorMergeQueue = "merge_queue"
	ActorNone       = "none"
)

// StuckPage is the part of a Page that the stuck list adds with state=stuck. AsOf is the cut the
// list reads as of, the earlier of the window's end and the request's clock. InactivityMs is
// StuckInactivity in milliseconds. Movement says in words which records count as movement, for an
// issue and for a pull request. Lines counts the stuck lines of the whole list before paging:
// each issue line, and each pull request line once, also when it shows under two issues. Notes are
// facts about the whole list that the records lack, which a reader shows beside the count. Counts
// are the figures of the scope a reader shows above the list. When the rows may be incomplete,
// Page.Total is null beside Page.TotalUnknown, whose detail says why.
type StuckPage struct {
	AsOf         time.Time     `json:"as_of"`
	InactivityMs int64         `json:"inactivity_ms"`
	Movement     StuckMovement `json:"movement"`
	Lines        int           `json:"lines"`
	Notes        []string      `json:"notes" nullable:"false"`
	Counts       StuckCounts   `json:"counts"`
}

// StuckCounts are the figures of the scope at the cut: Issues its open issues, Finished its
// issues whose status became done in the window, Pulls the open pull requests of its issues,
// Merged those merged in the window, and AgentsAtWork the sessions that hold the claim on an open
// issue of the scope and wrote a Dispatch record within StuckInactivity before the cut.
type StuckCounts struct {
	Issues       StuckCount `json:"issues"`
	Finished     StuckCount `json:"finished"`
	Pulls        StuckCount `json:"pulls"`
	Merged       StuckCount `json:"merged"`
	AgentsAtWork StuckCount `json:"agents_at_work"`
}

// StuckCount is one figure of StuckCounts. N is what the records give. When Complete is false, the
// true figure may be larger than N and Missing names in a few words what the records lack; Missing
// is null when Complete is true.
type StuckCount struct {
	N        int     `json:"n"`
	Complete bool    `json:"complete"`
	Missing  *string `json:"missing"`
}

// StuckMovement is the rule of movement in words: the records that move an issue, and those that
// move a pull request.
type StuckMovement struct {
	Issues string `json:"issues"`
	Pulls  string `json:"pulls"`
}

// StuckRow is the part of an IssueRow that the stuck list adds with state=stuck. An issue is a
// row when it is stuck itself or an open pull request credited to it is stuck. Line is the
// issue's own line, null when a record moved the issue within StuckInactivity of the cut. Pulls
// are the stuck pull requests credited to the issue, in the list's order, and empty, not null,
// when none is stuck.
type StuckRow struct {
	Line  *StuckLine  `json:"line"`
	Pulls []StuckPull `json:"pulls" nullable:"false"`
}

// StuckPull is a stuck open pull request credited to the row's issue. Issues names every issue
// of the scope it is credited to, in key order. Title is null when no saved record gives it.
type StuckPull struct {
	Repo   string    `json:"repo"`
	Number int       `json:"number"`
	Title  *string   `json:"title"`
	URL    string    `json:"url"`
	Issues []string  `json:"issues" nullable:"false"`
	Line   StuckLine `json:"line"`
}

// StuckLine is what one stuck item waits on and who acts next. LastMovedAt is the time of the
// newest record that counts as movement, and LastMovedBy names that record. LastMovedReason names
// facts the records lack that can make LastMovedAt too early, or is null. BlockedBy is the key of
// the issue that blocks the item exactly when WaitsOn.Kind is WaitBlocker, and null otherwise.
type StuckLine struct {
	LastMovedAt     time.Time  `json:"last_moved_at"`
	LastMovedBy     string     `json:"last_moved_by"`
	LastMovedReason *string    `json:"last_moved_reason"`
	WaitsOn         StuckWait  `json:"waits_on"`
	NextActor       StuckActor `json:"next_actor"`
	BlockedBy       *string    `json:"blocked_by"`
}

// StuckWait is what a stuck item waits on, one of the Wait kinds, with Label in words. Since is
// when the wait began and SinceBasis which record gives that time; Since is null beside
// SinceUnknown when no record gives it. Reason names a fact about the wait that the records lack,
// or is null. The wait links to at most one thing: Issue (a blocking issue, or the item's own
// issue), Ask (an open ask of Issue), Session (the agent that holds the claim) or URL (a pull
// request, check or review on GitHub).
type StuckWait struct {
	Kind         string     `json:"kind" enum:"blocker,check,changes_requested,queue,merge,ask,review,agent,unclaimed,none"`
	Label        string     `json:"label"`
	Since        *time.Time `json:"since"`
	SinceBasis   *string    `json:"since_basis"`
	SinceUnknown *Unknown   `json:"since_unknown"`
	Reason       *string    `json:"reason"`
	Issue        *string    `json:"issue"`
	Ask          *string    `json:"ask"`
	Session      *string    `json:"session"`
	URL          *string    `json:"url"`
}

// StuckActor is who acts next on a stuck item, one of the Actor kinds. Label names the actor in
// words, Session or Login identifies a session or a person, and URL links a merge queue's pull
// request. Basis says why the records name this actor. With ActorNone, Label, Session, Login, URL
// and Basis are null and Reason says why no actor is named; beside a named actor, Reason names a
// fact the records lack, or is null.
type StuckActor struct {
	Kind    string  `json:"kind" enum:"session,person,merge_queue,none"`
	Label   *string `json:"label"`
	Session *string `json:"session"`
	Login   *string `json:"login"`
	URL     *string `json:"url"`
	Basis   *string `json:"basis"`
	Reason  *string `json:"reason"`
}
