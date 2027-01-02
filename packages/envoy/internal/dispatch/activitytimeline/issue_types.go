package activitytimeline

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
)

// IssueRoles is the answer of GET /api/v2/issues/{key}/activity/roles: one page of the roles
// whose sessions worked on the issue inside the window, by active effort, highest first, then by
// name; Total over every role; the bucket the window is divided into, in which every role counts
// its activity; and the issue's hours, split between its own agents and their subagents. Each
// role and the hours measure all of their sessions, on every page. Where the store cannot prove
// which sessions worked on the issue, Items is empty and Total is null beside an Unknown.
type IssueRoles struct {
	ObservedAt        time.Time           `json:"observed_at"`
	Items             []RoleRow           `json:"items" nullable:"false"`
	Total             *int                `json:"total"`
	TotalUnknown      *activity.Unknown   `json:"total_unknown"`
	Limit             int                 `json:"limit"`
	Offset            int                 `json:"offset"`
	Window            activity.Window     `json:"window"`
	BucketMs          int64               `json:"bucket_ms"`
	Buckets           int                 `json:"buckets"`
	IssueHours        *IssueHours         `json:"issue_hours"`
	IssueHoursUnknown *activity.Unknown   `json:"issue_hours_unknown"`
	Telemetry         activity.Telemetry  `json:"telemetry"`
	Coverage          []activity.Coverage `json:"coverage" nullable:"false"`
}

// RoleRow is one role of an issue inside the window: the role's name, how many of the issue's
// sessions worked in it, the time they spent by part and by the classifier's state, how many of
// them the store measured only in part, the instant through which the store holds their
// activity, and their activity in each bucket of the window.
type RoleRow struct {
	Role                       string                    `json:"role"`
	Sessions                   *int                      `json:"sessions"`
	SessionsUnknown            *activity.Unknown         `json:"sessions_unknown"`
	ActiveMs                   *int64                    `json:"active_ms"`
	ActiveMsUnknown            *activity.Unknown         `json:"active_ms_unknown"`
	TimeByPart                 *activity.TimelineParts   `json:"time_by_part"`
	TimeByPartUnknown          *activity.Unknown         `json:"time_by_part_unknown"`
	TimeByState                map[string]int64          `json:"time_by_state"`
	TimeByStateUnknown         *activity.Unknown         `json:"time_by_state_unknown"`
	PartialWorkSessions        *int                      `json:"partial_work_sessions"`
	PartialWorkSessionsUnknown *activity.Unknown         `json:"partial_work_sessions_unknown"`
	ActivityThrough            *time.Time                `json:"activity_through"`
	ActivityThroughUnknown     *activity.Unknown         `json:"activity_through_unknown"`
	Activity                   []activity.TimelineBucket `json:"activity" nullable:"false"`
	ActivityUnknown            *activity.Unknown         `json:"activity_unknown"`
}

// IssueHours is the active time of an issue's sessions inside the window, split between the
// agents that worked on it and the subagents below them, and the time that sessions shared with
// another issue hold of it. Own or Subagents is null when no session of that kind worked on it.
type IssueHours struct {
	Own             *AgentHours `json:"own"`
	Subagents       *AgentHours `json:"subagents"`
	SharedSessionMs int64       `json:"shared_session_ms"`
}

// AgentHours is the active time of one kind of session of an issue inside the window, and how
// many sessions of that kind worked on it.
type AgentHours struct {
	ActiveMs int64 `json:"active_ms"`
	Sessions int   `json:"sessions"`
}

// RoleSessions is the answer of GET /api/v2/issues/{key}/activity/sessions?role=…: one page of the
// agents that worked on the issue inside the window, in the role the request names or in every role
// when it names none, by their first recorded event, then by host reference and session ID; Total
// over every such agent; and the bucket the window is divided into. A subagent is not an item: it
// counts in its agent's activity. A named role with no agent of the issue in the window is refused,
// not answered empty.
type RoleSessions struct {
	ObservedAt   time.Time           `json:"observed_at"`
	Items        []RoleSession       `json:"items" nullable:"false"`
	Total        *int                `json:"total"`
	TotalUnknown *activity.Unknown   `json:"total_unknown"`
	Limit        int                 `json:"limit"`
	Offset       int                 `json:"offset"`
	Window       activity.Window     `json:"window"`
	BucketMs     int64               `json:"bucket_ms"`
	Buckets      int                 `json:"buckets"`
	Telemetry    activity.Telemetry  `json:"telemetry"`
	Coverage     []activity.Coverage `json:"coverage" nullable:"false"`
}

// RoleSession is one session of an issue's role inside the window: its identity and title, its
// recorded span clipped to the window, the ways the store tied it to the issue, the same measures
// as a role, whether the store is measuring its work again, and why its figures at the cut are
// approximate, held or unknown, when they are.
type RoleSession struct {
	HostRef                string                    `json:"host_ref"`
	SessionID              string                    `json:"session_id"`
	Title                  *string                   `json:"title"`
	Role                   string                    `json:"role"`
	LastEventAt            *time.Time                `json:"last_event_at"`
	LastEventAtUnknown     *activity.Unknown         `json:"last_event_at_unknown"`
	Now                    *SessionNow               `json:"now"`
	NowUnknown             *activity.Unknown         `json:"now_unknown"`
	StartedAt              time.Time                 `json:"started_at"`
	EndedAt                time.Time                 `json:"ended_at"`
	Evidence               []string                  `json:"evidence" nullable:"false"`
	ActiveMs               *int64                    `json:"active_ms"`
	ActiveMsUnknown        *activity.Unknown         `json:"active_ms_unknown"`
	TimeByPart             *activity.TimelineParts   `json:"time_by_part"`
	TimeByPartUnknown      *activity.Unknown         `json:"time_by_part_unknown"`
	TimeByState            map[string]int64          `json:"time_by_state"`
	TimeByStateUnknown     *activity.Unknown         `json:"time_by_state_unknown"`
	PartialWork            bool                      `json:"partial_work"`
	ActivityThrough        *time.Time                `json:"activity_through"`
	ActivityThroughUnknown *activity.Unknown         `json:"activity_through_unknown"`
	Activity               []activity.TimelineBucket `json:"activity" nullable:"false"`
	ActivityUnknown        *activity.Unknown         `json:"activity_unknown"`
	WorkBeingMeasuredAgain bool                      `json:"work_being_measured_again"`
	CutCoverage            *CutCoverage              `json:"cut_coverage"`
}

// CutCoverage says why a session's figures at the cut are not whole: approximate, held or
// unknown, with the words that explain it.
type CutCoverage struct {
	State  string `json:"state" enum:"approximate,held,unknown"`
	Detail string `json:"detail"`
}

// IssueMarks is the answer of GET /api/v2/issues/{key}/activity/marks: one page of every event of
// the issue inside the window, or of one of its sessions when the request names its host
// reference and session ID, by time and then identity, and Total over every such event. A lane of the Timeline
// draws at most one of them in each bucket; a reader opens this list to see the others.
type IssueMarks struct {
	ObservedAt time.Time               `json:"observed_at"`
	Items      []activity.TimelineMark `json:"items" nullable:"false"`
	Total      int                     `json:"total"`
	Limit      int                     `json:"limit"`
	Offset     int                     `json:"offset"`
	Window     activity.Window         `json:"window"`
	BucketMs   int64                   `json:"bucket_ms"`
	Buckets    int                     `json:"buckets"`
	Telemetry  activity.Telemetry      `json:"telemetry"`
}

// ReasonSessionNotInScope is the reason of a figure of a session below this one that no issue of
// the viewer's scope ties: the answer names the session and says nothing more of it.
const ReasonSessionNotInScope = "session_not_in_scope"
