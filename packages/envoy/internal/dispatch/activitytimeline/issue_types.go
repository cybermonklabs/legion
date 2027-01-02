package activitytimeline

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
)

// IssueSessions is the answer of GET /api/v2/issues/{key}/activity/sessions: the agents that worked
// on one issue inside the window, in the role the request names or in every role when it names
// none, by the start of their first span, then by session ID, each with the sum over its
// subagents; and one sum over the issue's subagents whose agent is not known. An agent is a session
// of the issue that Dispatch's record names, or whose spans name the issue with no agent name. A
// subagent is a session whose spans name the issue and an agent; it belongs to the agent its chain
// of parents reaches. SpansUnknown is set when the spans could not be read, and then every figure
// of work is null or empty and SubagentsParentUnknown is null. Whether an agent of Dispatch's record
// has a row depends on Dispatch's rule alone, never on what the store shows.
type IssueSessions struct {
	Issue                  IssueRef          `json:"issue"`
	ObservedAt             time.Time         `json:"observed_at"`
	Window                 activity.Window   `json:"window"`
	BucketMs               int64             `json:"bucket_ms"`
	Buckets                int               `json:"buckets"`
	SpansUnknown           *activity.Unknown `json:"spans_unknown"`
	Items                  []IssueAgent      `json:"items" nullable:"false"`
	SubagentsParentUnknown *SubagentSum      `json:"subagents_parent_unknown"`
}

// IssueAgent is one agent of an issue inside the window, with the figures SessionDetail gives it
// save its events, and the sum over the subagents below it. For an agent of which the store gives
// no span in the window, as when the spans could not be read, every figure of work is null or empty
// beside CostUnknown, and the sum is null.
type IssueAgent struct {
	SessionID        string              `json:"session_id"`
	Role             *string             `json:"role"`
	Title            *string             `json:"title"`
	Alive            *bool               `json:"alive"`
	AliveUnknown     *activity.Unknown   `json:"alive_unknown"`
	ClaimedAt        *time.Time          `json:"claimed_at"`
	Ended            *SessionEnd         `json:"ended"`
	StartedAt        *time.Time          `json:"started_at"`
	LastEventAt      *time.Time          `json:"last_event_at"`
	LastStep         *SessionStep        `json:"last_step"`
	Errors           *int                `json:"errors"`
	TimeByPart       *SpanTime           `json:"time_by_part"`
	Activity         []SpanBucket        `json:"activity" nullable:"false"`
	Compactions      []SessionCompaction `json:"compactions" nullable:"false"`
	LongestToolCalls []SessionToolCall   `json:"longest_tool_calls" nullable:"false"`
	Cost             *SessionCost        `json:"cost"`
	CostUnknown      *activity.Unknown   `json:"cost_unknown"`
	Subagents        *SubagentSum        `json:"subagents"`
}

// SubagentSum is the sum over a set of subagents inside the window: how many there were and
// how many of each agent name, how many were active in each bucket, how many compactions they
// recorded, their time, each subagent's own time added up, and when the newest step that one of
// them ended ended, null when none ended one.
type SubagentSum struct {
	Count       int              `json:"count"`
	ByName      map[string]int   `json:"by_name" nullable:"false"`
	Activity    []SubagentBucket `json:"activity" nullable:"false"`
	Compactions int              `json:"compactions"`
	TimeByPart  SpanTime         `json:"time_by_part"`
	LastStepAt  *time.Time       `json:"last_step_at"`
}

// SubagentBucket is one bucket of the window in which subagents of the issue did something: its
// number and the instant it starts, how many subagents had a span in it, and how many compactions
// they recorded in it. A bucket with nothing in it is left out.
type SubagentBucket struct {
	Bucket      int       `json:"bucket"`
	At          time.Time `json:"at"`
	Active      int       `json:"active"`
	Compactions int       `json:"compactions"`
}
