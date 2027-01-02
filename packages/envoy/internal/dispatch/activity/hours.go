package activity

import (
	"context"
	"errors"
	"time"
)

// ReasonNoAgentData is the reason of an agent figure of an issue or a scope that the store holds no
// hour row for in the window: the figure is null, never 0.
const ReasonNoAgentData = "no_agent_data"

// ReasonPrivateProject is the reason of every agent figure of a private project's chart: the
// store's view gives the hours of public projects alone.
const ReasonPrivateProject = "private_project"

// ReasonHoursMissing is the reason of the agent figures of an issue with no hour row in the hours
// the store gave while some hours of the chart are missing (HoursPage.MissingHours): its agents may
// have worked in those hours.
const ReasonHoursMissing = "hours_missing"

// ErrHoursTooLarge is what a HoursStore's error wraps when the store refuses a read because its
// answer would pass the limit on result rows or bytes. The chart reads that window again in
// halves, down to one hour, and an hour the store refuses alone is missing from the answer
// (HoursPage.MissingHours).
var ErrHoursTooLarge = errors.New("activity: the store refused the read of hour rows for its size")

// HoursNowSpan is how far back from the chart's cut the agents at work now are counted: every hour
// that touches the last HoursNowSpan before the cut.
const HoursNowSpan = 3 * time.Hour

// HoursPage is the part of a Page that the chart adds with view=hours. The chart covers whole UTC
// hours: index i of every Agents list is the hour that starts at FirstHour plus i hours, from the
// hour that holds the window's start to the hour that holds the cut, the earlier of the window's
// end and the request's clock. Count is the number of those hours. NowFrom is the start of the
// span whose agents count as at work now. Through is the newest time the store wrote a row the
// answer used, or null when it used none. MissingHours holds the start of each hour of the chart
// that the store did not give (ErrHoursTooLarge even alone, or past the chart's limit on reads),
// and every hour of the chart when every figure is null beside store_refused. A missing hour is
// null in every Agents list; Now is null when a missing hour touches its span, and LastWorkAt when
// a missing hour comes after it; the other figures count only the hours the store gave. While an
// hour is missing, or while no agent figure is known, the Page's Total is null beside TotalUnknown
// when the scope holds a done issue that is not listed: its agent data may lie only in that hour. A page draws a gap at a missing hour, never a 0, and says
// beside each other figure how many hours it leaves out.
// Coverage is always CoverageListedSessions, whatever the scope, the reader or the data; a page
// shows it as "not all agents are counted". Scope holds the figures of the whole scope.
type HoursPage struct {
	HourMs       int64       `json:"hour_ms"`
	FirstHour    time.Time   `json:"first_hour"`
	Count        int         `json:"count"`
	NowFrom      time.Time   `json:"now_from"`
	Through      *time.Time  `json:"through"`
	MissingHours []time.Time `json:"missing_hours" nullable:"false"`
	Coverage     string      `json:"coverage" enum:"listed_sessions"`
	Scope        HoursTotals `json:"scope"`
}

// HoursTotals are the agent figures of the whole scope, each session counted once also when it
// works on two issues of the scope, with the agent hours of each role for the time card. Agents,
// Peak and AgentHours count work (GroupWork) alone. WaitingAgents and UnknownAgents are the agents
// at once waiting (GroupWaiting) and of unknown state (GroupUnknown) in each hour, and
// WaitingHours and UnknownHours their agent hours; a page draws the unknown part as its own band,
// never as work. Every figure is null beside Unknown when the store gives none. An hour of
// HoursPage.MissingHours is null in each list.
type HoursTotals struct {
	Agents           []*float64  `json:"agents"`
	WaitingAgents    []*float64  `json:"waiting_agents"`
	UnknownAgents    []*float64  `json:"unknown_agents"`
	Peak             *float64    `json:"peak"`
	AgentHours       *float64    `json:"agent_hours"`
	WaitingHours     *float64    `json:"waiting_hours"`
	UnknownHours     *float64    `json:"unknown_hours"`
	LastWorkAt       *time.Time  `json:"last_work_at"`
	Now              *HoursNow   `json:"now"`
	AgentHoursByRole []RoleHours `json:"agent_hours_by_role"`
	Unknown          *Unknown    `json:"unknown"`
}

// HoursRow is the part of an IssueRow that the chart adds with view=hours: the agents at work at
// once in each hour of the chart, rounded to two decimals, the largest of them, the agent hours of
// the chart's hours, the end of the last hour with work (at most the cut), the agents at work now,
// and the events the row's strip draws. WaitingAgents, UnknownAgents, WaitingHours and UnknownHours
// are the same figures for the waiting part and the unknown part, as in HoursTotals. An issue with
// no hour row in the store has each agent figure null beside Unknown; an issue with hour rows has a
// known 0 in an hour without that part, and null in an hour of HoursPage.MissingHours. Marks come
// from Dispatch's own records and are there also when Unknown is set.
type HoursRow struct {
	Agents        []*float64  `json:"agents"`
	WaitingAgents []*float64  `json:"waiting_agents"`
	UnknownAgents []*float64  `json:"unknown_agents"`
	Peak          *float64    `json:"peak"`
	AgentHours    *float64    `json:"agent_hours"`
	WaitingHours  *float64    `json:"waiting_hours"`
	UnknownHours  *float64    `json:"unknown_hours"`
	LastWorkAt    *time.Time  `json:"last_work_at"`
	Now           *HoursNow   `json:"now"`
	Unknown       *Unknown    `json:"unknown"`
	Marks         []HoursMark `json:"marks" nullable:"false"`
}

// HoursNow counts the sessions at work now: those with work time (GroupWork) in an hour that
// touches the last HoursNowSpan before the cut. A session whose time there is all waiting or of
// unknown state is not known to work, and is not counted. Agents is their number, and Roles
// splits them by the role of their issue worker, a root session in Agents and a subagent in
// Subagents, the largest first.
type HoursNow struct {
	Agents int       `json:"agents"`
	Roles  []RoleNow `json:"roles" nullable:"false"`
}

// RoleNow is one role's sessions at work now: its root sessions and its subagents. Role is empty
// when the store names no role.
type RoleNow struct {
	Role      string `json:"role"`
	Agents    int    `json:"agents"`
	Subagents int    `json:"subagents"`
}

// RoleHours is the agent hours of one role's sessions, subagents included, in the chart's hours.
type RoleHours struct {
	Role       string  `json:"role"`
	AgentHours float64 `json:"agent_hours"`
}

// The kinds of a HoursMark.
const (
	MarkMerged = "merged"
	MarkClosed = "closed"
	MarkAsk    = "ask"
)

// HoursMark is one event of an issue inside the window that the row's strip draws: a pull request
// credited to the issue merged, the issue's status changed to done, or an ask of the issue opened.
type HoursMark struct {
	Kind string    `json:"kind" enum:"merged,closed,ask"`
	At   time.Time `json:"at"`
}

// HoursStore reads the store's hour rows of the span sessions of issues. ProjectHours answers, for
// scope's project, each hour row of a session tied to an issue of that project whose hour starts in
// [the hour that holds window.From, window.To), once for each issue it is tied to, and each such
// hour row that one of claims ties to its issue, once for each claim. It reads only the issues that
// had agents, so a reader picks the scope's issues from its answer. Its error wraps
// ErrHoursTooLarge when the store refuses the read for its size, also when the text of the claims
// passes the store's own limit. The chart passes a read at most MaxClaimsPerRead claims: it splits
// a part with more before it reads the store.
type HoursStore interface {
	ProjectHours(ctx context.Context, scope Scope, window Window, claims []HoursClaim) ([]IssueHour, error)
}

// MaxClaimsPerRead is the most claims one store read carries; a store also refuses fewer whose
// text passes its own limit. A part of the chart with more is read again in halves like a part the
// store refuses for its size, and one hour with more is missing (HoursPage.MissingHours). No read
// ever passes a part of a part's claims.
const MaxClaimsPerRead = 500

// HoursClaim is a claim of an issue in Dispatch: the session held it from From to before To. A
// chart passes the claims of its scope's issues to its HoursStore, which ties the session's hours
// inside the claim to the issue.
type HoursClaim struct {
	IssueKey  string
	SessionID string
	From      time.Time
	To        time.Time
}

// IssueHour is one hour row of a session tied to an issue: the issue, the session, the role of its
// issue worker, the agent name of a subagent (empty for a root session; both empty for a claim), the
// hour's start, the milliseconds of each state in the hour, when the store wrote the row, and the
// part of the hour the tie covers, [CoverFrom, CoverTo): the whole hour for a span tie and the
// claim's part of the hour for a claim. A reader counts each state's time in proportion to the
// part of the hour that the union of a session's ties covers.
type IssueHour struct {
	IssueKey    string
	SessionID   string
	WorkerRole  string
	AgentName   string
	Hour        time.Time
	States      map[string]int64
	PublishedAt time.Time
	CoverFrom   time.Time
	CoverTo     time.Time
}

// Parts is the time of the hour in each group of states (PartsOf), in milliseconds.
func (h IssueHour) Parts() StateParts {
	return PartsOf(h.States)
}
