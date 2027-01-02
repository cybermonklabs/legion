package activity

import (
	"context"
	"time"
)

// Store is the client of the store's public session views that the readers share. Every read is a
// constant statement with bound parameters, binds the Scope's exact issue keys and its Visible
// projects, and answers nothing for an empty key list. The readers page the sessions of a window:
// SessionPages answers consecutive SessionPage bounds that cover each tied session ID once, and
// SessionTies answers the ties of one page. host binds one host, or "" for every host.
// A read the store refuses for its memory limit answers an error that IsReadLimit reports; the
// reader splits that page at SessionMidpoint and reads each half after a Recheck. The ties come
// from the activity link view of the store's own set (every version of a link, with its claim
// periods) joined to the activity session view for each session's span, and from no view of the
// experiment set: the experiment views wait on the store's access proof, and a read by issue
// never waits with them. It also holds CutViews, the rows that Cut reads, because every reader of
// transcript rows takes its committed set from Cut.
type Store interface {
	CutViews
	SessionPages(ctx context.Context, scope Scope, window Window, host string) ([]SessionPage, error)
	SessionMidpoint(ctx context.Context, scope Scope, window Window, page SessionPage, host string) (string, error)
	SessionTies(ctx context.Context, scope Scope, window Window, page SessionPage, host string) ([]SessionTie, error)
	IsReadLimit(err error) bool
}

// SessionPage is a half-open range [FirstID, EndID) of session IDs. An empty FirstID starts at the
// first ID, and an empty EndID ends after the last.
type SessionPage struct {
	FirstID string
	EndID   string
}

// SessionTie is one current tie of a session to an issue of the scope in the window: the issue,
// the session's host and ID, the role it worked in, how the store found the tie, when the session
// started and ended (nil while it is open), the tie's version, and the periods of the tie inside
// the window. A tie with no period still counts its session. PeriodsUnknown is a reason code when
// the store cannot give the periods, such as no_covering_build for an open session whose newest
// build does not cover the window's start, and empty otherwise.
type SessionTie struct {
	IssueKey       string     `json:"issue_key"`
	Host           string     `json:"host"`
	SessionID      string     `json:"session_id"`
	WorkerRole     string     `json:"worker_role"`
	FoundBy        string     `json:"found_by"`
	StartedAt      time.Time  `json:"started_at"`
	EndedAt        *time.Time `json:"ended_at"`
	Version        uint64     `json:"version"`
	Periods        []Period   `json:"periods"`
	PeriodsUnknown string     `json:"periods_unknown,omitempty"`
}

// ContentStore reads the store's content views, which stand in a migration of their own: the
// text of a message, the arguments of a tool call, the text of a wait target and of a skill read.
// A deployment that is not granted them has no ContentStore, and then every figure that needs
// content is null beside an Unknown with ReasonNotGranted, never 0. Entries answers the entries
// of the pairs in the window, in session and sequence order, and nothing for an empty pair list.
type ContentStore interface {
	Entries(ctx context.Context, scope Scope, pairs []Pair, window Window) ([]ContentEntry, error)
}

// ContentEntry is one entry of a session's transcript with its text: which session and batch it
// came from, named by the host reference the views carry, where it stands in the session, when it
// was written, its role and kind, the call it answers and the text itself.
type ContentEntry struct {
	HostRef      string
	SessionID    string
	Seq          int64
	At           time.Time
	Role         string
	Kind         string
	Text         string
	ToolCallID   *string
	SessionBatch int32
}

// Period is a half-open period [From, To) of a tie.
type Period struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}
