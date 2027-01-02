// Package activitytimeline reads the activity of the agents of an issue for the detail pages of
// Activity: GET /api/v2/sessions/{id}/activity answers one session, and
// GET /api/v2/issues/{key}/activity/sessions answers the agents of one issue with one sum for their
// subagents.
//
// Every figure of work comes from the spans the store records of a session (SpanSource), keyed by
// the session's ID alone, save the spans that name an issue out of the viewer's scope, which count
// for nothing. A span is stored when its work ends, so a reader knows the last step a
// session ended and never the step it runs now; a session with no span in the window has no record
// there, which the answer says with a null StartedAt, never with 0. A subagent's parent is the
// session of the span that the subagent's first span names as its parent; where that span is not
// in the read, the subagent is counted under its issue with no parent. Who a session is, the
// issues it worked on, whether it still holds them and the events it wrote come from Dispatch's
// own record (Record). A figure that is not known is null beside an Unknown that says why, the
// window is half-open and at most activity.MaxWindow, and the viewer's access is read again before
// the answer.
package activitytimeline

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
)

// SessionDetail is the answer of GET /api/v2/sessions/{id}/activity: one session inside the
// window. SessionID, AgentName, Role, Title and Issues say who it is: AgentName is the name of a
// subagent's agent, empty for an agent of Legion and null when no figure of work is known,
// ParentSessionID is a subagent's parent when
// its first span names it, and Issues are the issues of the viewer's scope that it worked on.
// Alive and Ended say whether Dispatch's record shows it still holding one of them, and ClaimedAt
// is when it last claimed one of them, null where the record shows no claim. Every figure
// of work comes from its spans: StartedAt and LastEventAt are the start of its first span and the
// end of its newest one. Subagents are the sessions below it, at any depth, each with its own
// parent; a session the viewer may not know by name is none of them, and its spans place no other.
// SpansUnknown is set when the spans could not be read at all, or when the store gives no span of
// the session in the window (ReasonNoSpans), and then no figure of work is known. Events are the
// events of the scope's issues that it wrote.
type SessionDetail struct {
	SessionID        string                  `json:"session_id"`
	AgentName        *string                 `json:"agent_name"`
	ParentSessionID  *string                 `json:"parent_session_id"`
	Role             *string                 `json:"role"`
	Title            *string                 `json:"title"`
	Issues           []IssueRef              `json:"issues" nullable:"false"`
	ObservedAt       time.Time               `json:"observed_at"`
	Window           activity.Window         `json:"window"`
	BucketMs         int64                   `json:"bucket_ms"`
	Buckets          int                     `json:"buckets"`
	Alive            *bool                   `json:"alive"`
	AliveUnknown     *activity.Unknown       `json:"alive_unknown"`
	ClaimedAt        *time.Time              `json:"claimed_at"`
	Ended            *SessionEnd             `json:"ended"`
	SpansUnknown     *activity.Unknown       `json:"spans_unknown"`
	StartedAt        *time.Time              `json:"started_at"`
	LastEventAt      *time.Time              `json:"last_event_at"`
	LastStep         *SessionStep            `json:"last_step"`
	Errors           *int                    `json:"errors"`
	TimeByPart       *SpanTime               `json:"time_by_part"`
	Activity         []SpanBucket            `json:"activity" nullable:"false"`
	Compactions      []SessionCompaction     `json:"compactions" nullable:"false"`
	LongestToolCalls []SessionToolCall       `json:"longest_tool_calls" nullable:"false"`
	Cost             *SessionCost            `json:"cost"`
	CostUnknown      *activity.Unknown       `json:"cost_unknown"`
	Subagents        []SessionSubagent       `json:"subagents" nullable:"false"`
	Events           []activity.TimelineMark `json:"events" nullable:"false"`
}

// SessionSubagent is one session below another inside the window: its ID, its parent, its agent's
// name, the figures of work of its own spans, and ActiveBuckets, the buckets that one of its spans
// of any kind touches, by number in order, which is how the issue read counts a subagent active in
// a bucket.
type SessionSubagent struct {
	SessionID       string              `json:"session_id"`
	ParentSessionID string              `json:"parent_session_id"`
	AgentName       string              `json:"agent_name"`
	ActiveBuckets   []int               `json:"active_buckets" nullable:"false"`
	StartedAt       *time.Time          `json:"started_at"`
	LastEventAt     *time.Time          `json:"last_event_at"`
	LastStep        *SessionStep        `json:"last_step"`
	Errors          *int                `json:"errors"`
	TimeByPart      *SpanTime           `json:"time_by_part"`
	Activity        []SpanBucket        `json:"activity" nullable:"false"`
	Compactions     []SessionCompaction `json:"compactions" nullable:"false"`
}

// IssueRef is an issue of the viewer's scope: its key and its title.
type IssueRef struct {
	Key   string `json:"key"`
	Title string `json:"title"`
}

// SessionEnd is how a session that holds none of the scope's issues any more stopped, by Dispatch's
// record: released, when it gave the issue's claim back, or closed, when the issue closed while it
// held it; At is when.
type SessionEnd struct {
	How string    `json:"how" enum:"released,closed"`
	At  time.Time `json:"at"`
}

// SessionStep is the newest step a session ended inside the window: a tool call or a model call,
// the tool's or the model's name, when it ended, and whether it ended in an error and of which
// type. A step that still runs has no span, so it is never the last step.
type SessionStep struct {
	Kind      string    `json:"kind" enum:"tool,model"`
	Name      string    `json:"name"`
	At        time.Time `json:"at"`
	IsError   bool      `json:"is_error"`
	ErrorType string    `json:"error_type"`
}

// SpanTime is where a session's time inside the window went, in milliseconds, each part counted once
// where calls overlap and clipped to the window: ActiveMs is the union of its model and tool calls,
// ModelMs the union of its model calls and ToolMs the union of its tool calls. ActiveMs is divided
// into WorkMs, WaitingMs, StalledMs and UnknownMs, which do not overlap and sum to it. Each tool
// call has one state of a session's hour, and its part is that state's group (activity.StateGroup),
// as on every other Activity page: a shell call (bash, Bash, exec_command, shell) that names no wait
// kind is unknown_tool_kind; a shell call of wait kind mixed_poll is stalled where it ran longer than
// 15 seconds as a background job (async true), unknown_async where it ran longer and async is not
// known, and else tool_work; a shell call of wait kind sleep or poll_loop that was not such a
// background job is unknown_async where it ran longer and async is not known, and else poll_loop;
// another call longer than 15 seconds that ran as a background job is stalled; a wait tool (wait,
// collab.wait, clock.sleep, Monitor) is poll_loop; another call longer than 15 seconds whose async
// is not known is unknown_async; a call of wait kind poll is poll_loop; every other call is
// tool_work. Time in a call of the work group is work, then time in an unknown call is unknown, then
// time in a stalled call is stalled, then time in a waiting call is waiting, and time in a model call
// that none of these holds is work. SpanMs is the time from the start of its first span to the end
// of its newest, clipped the same way; the rest of SpanMs is between steps. ByTool holds each tool's
// union and count of calls. Time after the newest span is not known, and no part counts it.
type SpanTime struct {
	ActiveMs  int64               `json:"active_ms"`
	WorkMs    int64               `json:"work_ms"`
	ModelMs   int64               `json:"model_ms"`
	ToolMs    int64               `json:"tool_ms"`
	WaitingMs int64               `json:"waiting_ms"`
	StalledMs int64               `json:"stalled_ms"`
	UnknownMs int64               `json:"unknown_ms"`
	SpanMs    int64               `json:"span_ms"`
	ByTool    map[string]ToolTime `json:"by_tool" nullable:"false"`
}

// ToolTime is the time of one tool's calls in milliseconds, counted once where they overlap, and
// how many calls started inside the window.
type ToolTime struct {
	Ms    int64 `json:"ms"`
	Calls int   `json:"calls"`
}

// SpanBucket is one bucket of the window in which a session did something: its number from the
// window's start and the instant it starts, the time of model calls, tool calls, waits, stalled
// calls, unknown calls, work and activity inside it, each as SpanTime counts it, and how many
// compactions. A bucket with nothing in it is left out.
type SpanBucket struct {
	Bucket      int       `json:"bucket"`
	At          time.Time `json:"at"`
	ActiveMs    int64     `json:"active_ms"`
	WorkMs      int64     `json:"work_ms"`
	ModelMs     int64     `json:"model_ms"`
	ToolMs      int64     `json:"tool_ms"`
	WaitingMs   int64     `json:"waiting_ms"`
	StalledMs   int64     `json:"stalled_ms"`
	UnknownMs   int64     `json:"unknown_ms"`
	Compactions int       `json:"compactions"`
}

// SessionCompaction is one compaction a session recorded inside the window: the span's ID and when
// it started.
type SessionCompaction struct {
	ID string    `json:"id"`
	At time.Time `json:"at"`
}

// SessionToolCall is one ended tool call of a session: the span's ID, the tool, when it started and
// ended, how long it took, whether it ended in an error and of which type, and the kind of wait it
// was, empty for a call that did not wait. It carries no argument and no result.
type SessionToolCall struct {
	CallID     string    `json:"call_id"`
	Tool       string    `json:"tool"`
	StartedAt  time.Time `json:"started_at"`
	EndedAt    time.Time `json:"ended_at"`
	DurationMs int64     `json:"duration_ms"`
	IsError    bool      `json:"is_error"`
	ErrorType  string    `json:"error_type"`
	WaitKind   string    `json:"wait_kind"`
}

// LongestToolCallsShown is how many of a session's tool calls the detail answers, longest first.
const LongestToolCallsShown = 10

// SessionCost is what the gateway recorded for an agent's model calls that started inside the
// window: the dollars it priced, how many calls it recorded, and how many of them it did not price.
// It is a floor: a call that did not go through the gateway is not in it.
type SessionCost struct {
	USDRecorded   float64 `json:"usd_recorded"`
	Calls         int     `json:"calls"`
	UnpricedCalls int     `json:"unpriced_calls"`
}

const (
	// ReasonSpansNotConfigured is the reason of the figures of work where the deployment sets no
	// reader of the store's spans.
	ReasonSpansNotConfigured = activity.ReasonNotConfigured
	// ReasonSpansRefused is the reason of the figures of work where the store refused or failed the
	// read of the spans.
	ReasonSpansRefused = activity.ReasonStoreRefused
	// ReasonNoHold is the reason of Alive for a session that Dispatch's record never shows holding an
	// issue, such as a subagent, which works under an agent's claim.
	ReasonNoHold = "no_hold_recorded"
	// ReasonCostInAgent is the reason of the cost of a subagent: the gateway records its calls under
	// its agent's session.
	ReasonCostInAgent = "cost_in_agent"
	// ReasonNoSpans is the reason of the figures of work of a session of which the store gives no
	// span in the window: the session may have none there, or the store may not show it.
	ReasonNoSpans = "no_spans"
	// ReasonSpansTooMany is the reason of the figures of work where the read would hold more than
	// MaxSpanSessions sessions or MaxSpans spans.
	ReasonSpansTooMany = "too_many_spans"
)

const (
	// MaxSpanSessions is the most sessions one answer reads the spans of.
	MaxSpanSessions = 3000
	// MaxSpans is the most spans one answer holds.
	MaxSpans = 150000
)
