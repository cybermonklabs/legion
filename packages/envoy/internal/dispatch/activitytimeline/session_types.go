// Package activitytimeline reads the Timeline of GET /api/v2/activity?by=issue&view=timeline and
// the activity of one session of GET /api/v2/sessions/{host_ref}/{id}/activity.
//
// The rows reader answers one activity.Page of activity.IssueRow with the TimelineRow of each
// issue of the viewer's scope. The session reader answers the SessionDetail of one session that
// the viewer reaches through an issue of a scope it may read. Both follow the rules of package
// activity: a figure that is not known is null beside an Unknown that says why, never 0; the
// window is half-open and at most activity.MaxWindow; the viewer's access is read again before
// each further read of the store and before the answer.
//
// The reads that a row of the Timeline opens (an issue's roles, a role's sessions, an issue's
// marks and a session's detail) take the query keys from, to and root of the Timeline, and cut,
// the ObservedAt of the Timeline answer whose row they open; without cut they read through the
// request's own clock. Each answers the cut it read through as ObservedAt, and a cut after the
// request's clock is refused. A session whose rows the store replaced or still loads after the
// cut carries a CutCoverage that says so, as the prototype's generations did.
package activitytimeline

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
)

const (
	// ReachLink is the Reach of a session that a link of an issue of the scope ties.
	ReachLink = "link"
	// ReachVisit is the Reach of a session that no link ties and a stage visit of an issue of the
	// scope names.
	ReachVisit = "visit"
	// IncludeToolCalls asks the session reader for the session's tool calls.
	IncludeToolCalls = "tool_calls"
	// IncludeIntervals asks the session reader for the session's time by activity.
	IncludeIntervals = "intervals"
	// IncludeCompactions asks the session reader for the session's compactions.
	IncludeCompactions = "compactions"
	// IncludeTranscript asks the session reader for the session's transcript, which is the only
	// part that holds content.
	IncludeTranscript = "transcript"
)

// SessionDetail is the activity of one session inside the window: who it is, the issues of the
// viewer's scope it is tied to, what it does now and its last step, the sessions below it, its
// activity by bucket, the time it spent by part and by state, its longest tool calls, its events
// with their author, and the parts the request asked for. A part the request did not ask for is null; a part the store cannot give is
// an empty list beside an Unknown of the same name. The viewer reaches a session through a link
// of an issue of its scope, or through a stage visit of such an issue inside the window that
// names the session when no link ties it; Reach says which, and Issues holds those issues. A
// session that the viewer reaches neither way is refused, never answered in part. ObservedAt is
// the cut the answer is read through, the request's cut or else its clock.
type SessionDetail struct {
	HostRef                 string                    `json:"host_ref"`
	SessionID               string                    `json:"session_id"`
	Reach                   string                    `json:"reach" enum:"link,visit"`
	ObservedAt              time.Time                 `json:"observed_at"`
	ParentSession           *string                   `json:"parent_session"`
	Role                    *string                   `json:"role"`
	WorkerRole              string                    `json:"worker_role"`
	Title                   *string                   `json:"title"`
	StartedAt               *time.Time                `json:"started_at"`
	EndedAt                 *time.Time                `json:"ended_at"`
	Issues                  []string                  `json:"issues" nullable:"false"`
	Window                  activity.Window           `json:"window"`
	ActiveMs                *int64                    `json:"active_ms"`
	ActiveMsUnknown         *activity.Unknown         `json:"active_ms_unknown"`
	TimeByPart              *SessionParts             `json:"time_by_part"`
	TimeByPartUnknown       *activity.Unknown         `json:"time_by_part_unknown"`
	Subagents               []SessionAgent            `json:"subagents" nullable:"false"`
	SubagentsUnknown        *activity.Unknown         `json:"subagents_unknown"`
	Compactions             []SessionEvent            `json:"compactions"`
	CompactionsUnknown      *activity.Unknown         `json:"compactions_unknown"`
	ToolCalls               []SessionToolCall         `json:"tool_calls"`
	ToolCallsUnknown        *activity.Unknown         `json:"tool_calls_unknown"`
	Intervals               []SessionInterval         `json:"intervals"`
	IntervalsUnknown        *activity.Unknown         `json:"intervals_unknown"`
	Transcript              []SessionEntry            `json:"transcript"`
	TranscriptUnknown       *activity.Unknown         `json:"transcript_unknown"`
	TranscriptNext          *TranscriptCursor         `json:"transcript_next"`
	Skills                  []SessionSkillRead        `json:"skills"`
	SkillsUnknown           *activity.Unknown         `json:"skills_unknown"`
	LastEventAt             *time.Time                `json:"last_event_at"`
	LastEventAtUnknown      *activity.Unknown         `json:"last_event_at_unknown"`
	Now                     *SessionNow               `json:"now"`
	NowUnknown              *activity.Unknown         `json:"now_unknown"`
	Events                  []activity.TimelineMark   `json:"events" nullable:"false"`
	EventsUnknown           *activity.Unknown         `json:"events_unknown"`
	BucketMs                int64                     `json:"bucket_ms"`
	Buckets                 int                       `json:"buckets"`
	Activity                []activity.TimelineBucket `json:"activity" nullable:"false"`
	ActivityUnknown         *activity.Unknown         `json:"activity_unknown"`
	TimeByState             map[string]int64          `json:"time_by_state"`
	TimeByStateUnknown      *activity.Unknown         `json:"time_by_state_unknown"`
	LongestToolCalls        []SessionToolCall         `json:"longest_tool_calls" nullable:"false"`
	LongestToolCallsUnknown *activity.Unknown         `json:"longest_tool_calls_unknown"`
	CutCoverage             *CutCoverage              `json:"cut_coverage"`
	Telemetry               activity.Telemetry        `json:"telemetry"`
	Coverage                []activity.Coverage       `json:"coverage" nullable:"false"`
}

// SessionParts is the time of one session inside the window by what it was doing, in
// milliseconds, as the store's classifier names it.
type SessionParts = activity.TimelineParts

// SessionAgent is one session of the tree below this one inside the window: its identity, the
// role it worked in, when it ran, and how many compactions it recorded. A page draws one lane for
// each of them under their agent. A session that no issue of the viewer's scope ties carries its
// identity alone: its role, title and times are null, and its compactions are null beside an
// Unknown with ReasonSessionNotInScope.
type SessionAgent struct {
	HostRef            string                    `json:"host_ref"`
	SessionID          string                    `json:"session_id"`
	Role               *string                   `json:"role"`
	Title              *string                   `json:"title"`
	StartedAt          *time.Time                `json:"started_at"`
	EndedAt            *time.Time                `json:"ended_at"`
	Compactions        *int                      `json:"compactions"`
	CompactionsUnknown *activity.Unknown         `json:"compactions_unknown"`
	LastEventAt        *time.Time                `json:"last_event_at"`
	Now                *SessionNow               `json:"now"`
	NowUnknown         *activity.Unknown         `json:"now_unknown"`
	Activity           []activity.TimelineBucket `json:"activity" nullable:"false"`
	ActivityUnknown    *activity.Unknown         `json:"activity_unknown"`
}

// SessionNow is what a session does at the cut: the classifier's state of its newest interval and
// since when it holds, and the tool of a call that is still open. A session whose newest record is
// older than its newest interval's end is idle since its LastEventAt.
type SessionNow struct {
	State string    `json:"state"`
	Since time.Time `json:"since"`
	Tool  *string   `json:"tool"`
}

// LongestToolCallsShown is how many of a session's tool calls the detail always answers, longest
// first.
const LongestToolCallsShown = 10

// SessionEvent is one moment of the session inside the window: a compaction, with the identity
// the store's records give it.
type SessionEvent struct {
	ID string    `json:"id"`
	At time.Time `json:"at"`
}

// SessionToolCall is one tool call of the session that touched the window: which tool, the class
// the store puts it in, when it ran, whether it ended in an error and how it exited, and the
// skills it read. EndedAt is null for a call the store has seen no end of. It carries no
// argument and no result text.
type SessionToolCall struct {
	CallID     string      `json:"call_id"`
	HostRef    string      `json:"host_ref"`
	SessionID  string      `json:"session_id"`
	Tool       *string     `json:"tool"`
	Class      string      `json:"class"`
	StartedAt  *time.Time  `json:"started_at"`
	EndedAt    *time.Time  `json:"ended_at"`
	IsError    *bool       `json:"is_error"`
	ExitCode   *int32      `json:"exit_code"`
	IsAsync    *bool       `json:"is_async"`
	DurationMs *int64      `json:"duration_ms"`
	SkillLoads []SkillLoad `json:"skill_loads" nullable:"false"`
}

// SessionInterval is one period of the session inside the window in one state of the store's
// classifier, with the kind of wait it was and the calls it waited on. Only an interval that the
// classifier counts is in the answer, and the time by activity sums exactly these.
type SessionInterval struct {
	From        time.Time    `json:"from"`
	To          time.Time    `json:"to"`
	State       string       `json:"state"`
	WaitKind    string       `json:"wait_kind"`
	WaitTargets []WaitTarget `json:"wait_targets" nullable:"false"`
}

// SessionEntry is one entry of the session's transcript inside the window: a message or a tool
// call as the page shows it, with the identity the store computes for it, when it happened, its
// kind and its text. It is the only part of the answer that holds content, and the only part
// that a refusal of the store's transcript view takes away.
type SessionEntry struct {
	EntryID string    `json:"entry_id"`
	Source  string    `json:"source"`
	At      time.Time `json:"at"`
	Kind    string    `json:"kind"`
	Text    string    `json:"text"`
}

// SessionSkillRead is one skill that the session or a session below it read inside the window:
// the skill's name, the way the call reached it, whether only a part of it was read, when the
// call started, and the session that made the call.
type SessionSkillRead struct {
	Name      string    `json:"name"`
	Method    string    `json:"method"`
	Partial   bool      `json:"partial"`
	At        time.Time `json:"at"`
	HostRef   string    `json:"host_ref"`
	SessionID string    `json:"session_id"`
}
