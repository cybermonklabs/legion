// Package activitytimeline reads the Timeline of GET /api/v2/activity?by=issue&view=timeline and
// the activity of one session of GET /api/v2/sessions/{host}/{id}/activity.
//
// The rows reader answers one activity.Page of activity.IssueRow with the TimelineRow of each
// issue of the viewer's scope. The session reader answers the SessionDetail of one session that
// the viewer reaches through an issue of a scope it may read. Both follow the rules of package
// activity: a figure that is not known is null beside an Unknown that says why, never 0; the
// window is half-open and at most activity.MaxWindow; the viewer's access is read again before
// each further read of the store and before the answer.
package activitytimeline

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
)

const (
	// IncludeToolCalls asks the session reader for the session's tool calls.
	IncludeToolCalls = "tool_calls"
	// IncludeIntervals asks the session reader for the session's time by activity.
	IncludeIntervals = "intervals"
	// IncludeCompactions asks the session reader for the session's compactions.
	IncludeCompactions = "compactions"
	// IncludeMessages asks the session reader for the session's transcript.
	IncludeMessages = "messages"
)

// SessionDetail is the activity of one session inside the window: who it is, the issues of the
// viewer's scope it is tied to, its agents, the time it spent, and the parts the request asked
// for. A part the request did not ask for is null; a part the store cannot give is an empty list
// beside an Unknown of the same name. Sessions of the store that the viewer reaches through no
// issue of a scope it reads are refused, never answered in part.
type SessionDetail struct {
	Host               string              `json:"host"`
	SessionID          string              `json:"session_id"`
	ParentSessionID    *string             `json:"parent_session_id"`
	RootSessionID      string              `json:"root_session_id"`
	WorkerRole         string              `json:"worker_role"`
	Title              *string             `json:"title"`
	StartedAt          time.Time           `json:"started_at"`
	EndedAt            *time.Time          `json:"ended_at"`
	Issues             []string            `json:"issues" nullable:"false"`
	Window             activity.Window     `json:"window"`
	ActiveMs           *int64              `json:"active_ms"`
	ActiveMsUnknown    *activity.Unknown   `json:"active_ms_unknown"`
	TimeByPart         *SessionParts       `json:"time_by_part"`
	TimeByPartUnknown  *activity.Unknown   `json:"time_by_part_unknown"`
	Subagents          []SessionAgent      `json:"subagents" nullable:"false"`
	SubagentsUnknown   *activity.Unknown   `json:"subagents_unknown"`
	Compactions        []SessionEvent      `json:"compactions"`
	CompactionsUnknown *activity.Unknown   `json:"compactions_unknown"`
	ToolCalls          []SessionToolCall   `json:"tool_calls"`
	ToolCallsUnknown   *activity.Unknown   `json:"tool_calls_unknown"`
	Intervals          []SessionInterval   `json:"intervals"`
	IntervalsUnknown   *activity.Unknown   `json:"intervals_unknown"`
	Messages           []SessionMessage    `json:"messages"`
	MessagesUnknown    *activity.Unknown   `json:"messages_unknown"`
	Skills             []SessionSkillRead  `json:"skills"`
	SkillsUnknown      *activity.Unknown   `json:"skills_unknown"`
	Telemetry          activity.Telemetry  `json:"telemetry"`
	Coverage           []activity.Coverage `json:"coverage" nullable:"false"`
}

// SessionParts is the time of one session inside the window by what it was doing, in
// milliseconds, as the store's classifier names it.
type SessionParts = activity.TimelineParts

// SessionAgent is one session of the tree below this one inside the window: its identity, the
// role it worked in, when it ran, and how many compactions it recorded. A page draws one lane for
// each of them under their agent.
type SessionAgent struct {
	Host        string     `json:"host"`
	SessionID   string     `json:"session_id"`
	WorkerRole  string     `json:"worker_role"`
	Title       *string    `json:"title"`
	StartedAt   time.Time  `json:"started_at"`
	EndedAt     *time.Time `json:"ended_at"`
	Compactions int        `json:"compactions"`
}

// SessionEvent is one moment of the session inside the window: a compaction, with the kind the
// store recorded for it.
type SessionEvent struct {
	At   time.Time `json:"at"`
	Kind string    `json:"kind"`
}

// SessionToolCall is one tool call of the session that touched the window: which tool, the class
// the pipeline puts it in, when it ran, whether it ended in an error, and the skill it read where
// the call names a skill file. EndedAt is null for a call the store has seen no end of.
type SessionToolCall struct {
	CallID    string     `json:"call_id"`
	ToolName  string     `json:"tool_name"`
	ToolClass string     `json:"tool_class"`
	StartedAt time.Time  `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at"`
	IsError   *bool      `json:"is_error"`
	SkillName *string    `json:"skill_name"`
}

// SessionInterval is one half-open period of the session inside the window in one state of the
// store's classifier, with the label the classifier gives it.
type SessionInterval struct {
	From  time.Time `json:"from"`
	To    time.Time `json:"to"`
	State string    `json:"state"`
	Label string    `json:"label"`
}

// SessionMessage is one message of the session's transcript inside the window: its place in the
// session, when it was written, who wrote it, its kind, its text and the tool call it answers.
// It is the only part of the answer that holds message content, and the only part a refusal of
// the store's message view takes away.
type SessionMessage struct {
	Seq        uint64    `json:"seq"`
	At         time.Time `json:"at"`
	Role       string    `json:"role"`
	Kind       string    `json:"kind"`
	Text       string    `json:"text"`
	ToolCallID *string   `json:"tool_call_id"`
}

// SessionSkillRead is one skill the session read inside the window: the skill's name, when the
// call that read it started, and the session that read it, which is this session or one below it.
type SessionSkillRead struct {
	SkillName string    `json:"skill_name"`
	At        time.Time `json:"at"`
	Host      string    `json:"host"`
	SessionID string    `json:"session_id"`
}
