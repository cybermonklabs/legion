package activity

import "time"

// ReasonNotRecorded is the reason of a figure that no record of Dispatch or of GitHub gives, such
// as the start of a wait whose opening record is not saved.
const ReasonNotRecorded = "not_recorded"

// MovingWithin is how recent a record must be for its issue to be moving now: a record on the
// issue, on a pull request credited to it, or of the agent session that holds its claim, within
// this long before the cut.
const MovingWithin = 3 * time.Hour

// QuietAfter is how long no record may move an issue before its words say how long it was quiet.
const QuietAfter = 24 * time.Hour

// StoppedAfter is how long the agent session that holds an issue's claim may write no record
// before the issue's words say that the agent stopped.
const StoppedAfter = 2 * time.Hour

// The groups of the open-issues page, in the page's order: each open issue of the scope stands in
// the first group it fits, and an issue that changed to done in the window in GroupFinished.
const (
	GroupLate       = "late"
	GroupPerson     = "person"
	GroupBlocked    = "blocked"
	GroupMoving     = "moving"
	GroupClose      = "close"
	GroupStill      = "still"
	GroupNotStarted = "not_started"
	GroupFinished   = "finished"
)

// Groups is every group in the page's order.
var Groups = []string{GroupLate, GroupPerson, GroupBlocked, GroupMoving, GroupClose, GroupStill,
	GroupNotStarted, GroupFinished}

// The tones of a row's words: plain, work for an issue that is moving, still for one that stands
// still, and bad for one that is late, waits for a person or has a failed check.
const (
	TonePlain = "plain"
	ToneWork  = "work"
	ToneStill = "still"
	ToneBad   = "bad"
)

// OpenPage is the part of a Page that the open-issues page adds with state=open. AsOf is the cut
// the page reads as of, the earlier of the window's end and the request's clock. Root is the
// scope's root issue with its title, or null for every issue of the project. Below counts the
// issues of the scope but its root, and those of them that are done. NotStarted counts the open
// issues of GroupNotStarted by status, in the lifecycle's order. Notes are facts about the whole
// page that the records lack. When the rows may be incomplete, Page.Total is null beside
// Page.TotalUnknown, whose detail says why. Digest is the same text for two pages of one request
// only when every row and every figure of the whole answer is the same, so a reader that reads the
// pages one by one can tell that they come from one answer.
type OpenPage struct {
	AsOf       time.Time         `json:"as_of"`
	Root       *OpenRoot         `json:"root"`
	Below      OpenProgress      `json:"below"`
	Counts     OpenCounts        `json:"counts"`
	NotStarted []OpenStatusCount `json:"not_started" nullable:"false"`
	Notes      []string          `json:"notes" nullable:"false"`
	Digest     string            `json:"digest"`
}

// OpenRoot is the root issue of a scope: its key and its title.
type OpenRoot struct {
	Key   string `json:"key"`
	Title string `json:"title"`
}

// OpenProgress counts issues and those of them that are done.
type OpenProgress struct {
	Done  int `json:"done"`
	Total int `json:"total"`
}

// OpenStatusCount is the number of issues with one status.
type OpenStatusCount struct {
	Status string `json:"status" closedset:"issue_status"`
	Count  int    `json:"count"`
}

// OpenCounts are exact figures of the scope from Dispatch's database at the cut. Open counts its
// open issues and Dated those of them with a due date. Questions counts the open asks of its open
// issues whose turn is a person's. AgentsAtWork counts, once each, the agent sessions that hold the
// claim or a role on an open issue of the scope at the cut, a role by the one session Dispatch
// publishes for it, and wrote a Dispatch record, in a project the viewer reads, within MovingWithin
// before the cut.
// Finished counts the issues below the root whose status changed to done in the window, and
// Earlier the other issues below the root that are done. Each group member counts the open issues
// of that group, before paging.
type OpenCounts struct {
	Open         int `json:"open"`
	Dated        int `json:"dated"`
	Questions    int `json:"questions"`
	AgentsAtWork int `json:"agents_at_work"`
	Finished     int `json:"finished"`
	Earlier      int `json:"earlier"`
	Late         int `json:"late"`
	Person       int `json:"person"`
	Blocked      int `json:"blocked"`
	Moving       int `json:"moving"`
	Close        int `json:"close"`
	Still        int `json:"still"`
	NotStarted   int `json:"not_started"`
}

// OpenRow is the part of an IssueRow that the open-issues page adds with state=open. Group is the
// first group the issue fits, and Words its state in a few words in that group, in Tone. MovedAt
// is the newest record that moved the issue, or null when none is dated. Due is the issue's due
// date, or null. ClosedAt is when an issue of GroupFinished changed to done, and null for an open
// issue. Questions are the open asks of the issue whose turn is a person's, oldest first.
// Blockers are the issues that block it and are not done, each in a project the viewer reads.
type OpenRow struct {
	Group     string        `json:"group" enum:"late,person,blocked,moving,close,still,not_started,finished"`
	Words     string        `json:"words"`
	Tone      string        `json:"tone" enum:"plain,work,still,bad"`
	MovedAt   *time.Time    `json:"moved_at"`
	Due       *string       `json:"due" format:"date"`
	ClosedAt  *time.Time    `json:"closed_at"`
	Questions []string      `json:"questions" nullable:"false"`
	Blockers  []OpenBlocker `json:"blockers" nullable:"false"`
}

// OpenBlocker is an issue that blocks a row's issue and is not done: its key, title and status.
type OpenBlocker struct {
	Key    string `json:"key"`
	Title  string `json:"title"`
	Status string `json:"status" closedset:"issue_status"`
}
