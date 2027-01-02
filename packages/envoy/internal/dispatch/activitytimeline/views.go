package activitytimeline

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
)

// RowViews reads the store views that the Timeline's rows need beside activity.Store: the session
// tree of a page of ties, the minutes of those sessions, their compactions, their hours, and the
// stage visits of the scope's issues. Every read takes the scope, which binds its issue keys and
// the viewer's visible projects, the half-open window, a page of session IDs from
// activity.Store.SessionPages, and a host, or "" for every host. A read the store refuses for its
// memory limit answers an error that activity.Store.IsReadLimit reports, and the caller splits
// the page at activity.Store.SessionMidpoint and reads each half after a recheck of the viewer's
// access. The implementation is the telemetry reader of the store's public views; the stand-ins
// of package telemetry/activitytest answer the same cases from the same SQL.
type RowViews interface {
	SessionTree(ctx context.Context, scope activity.Scope, window activity.Window, page activity.SessionPage, host string) ([]SessionNode, error)
	SessionMinutes(ctx context.Context, scope activity.Scope, window activity.Window, page activity.SessionPage, host string) ([]SessionMinute, error)
	SessionCompactions(ctx context.Context, scope activity.Scope, window activity.Window, page activity.SessionPage, host string) ([]SessionCompaction, error)
	SessionHours(ctx context.Context, scope activity.Scope, window activity.Window, page activity.SessionPage, host string) ([]SessionHour, error)
	StageVisits(ctx context.Context, scope activity.Scope, window activity.Window) ([]StageVisit, error)
}

// SessionViews reads the store views that one session's detail needs: the session and the tree
// below it, its compactions, its tool calls, its intervals and its messages. Each read names the
// sessions it reads, which the caller has proved the viewer reaches through an issue of its
// scope, and binds the scope's visible projects as every other store read does. Messages is the
// only read that answers message content: where the store refuses it, the detail answers without
// that part and says why.
type SessionViews interface {
	SessionTree(ctx context.Context, scope activity.Scope, window activity.Window, sessions []SessionKey) ([]SessionNode, error)
	SessionCompactions(ctx context.Context, scope activity.Scope, window activity.Window, sessions []SessionKey) ([]SessionCompaction, error)
	SessionToolCalls(ctx context.Context, scope activity.Scope, window activity.Window, sessions []SessionKey) ([]ToolCallRow, error)
	SessionIntervals(ctx context.Context, scope activity.Scope, window activity.Window, sessions []SessionKey) ([]IntervalRow, error)
	SessionMessages(ctx context.Context, scope activity.Scope, window activity.Window, sessions []SessionKey, after uint64, limit int) ([]MessageRow, error)
}

// SessionKey is one session of the transcript store: the store keys a session by its host and its
// ID together.
type SessionKey struct {
	Host      string `json:"host"`
	SessionID string `json:"session_id"`
}

// SessionNode is one row of the session tree view: the session, its parent and the root of its
// tree, the role it worked in, its title, when it ran, and the batch and publication the store
// read it through. A nil ParentSessionID is a session that started no other session; RootSessionID
// is the session's own ID where it is the root.
type SessionNode struct {
	Host            string     `json:"host"`
	SessionID       string     `json:"session_id"`
	ParentSessionID *string    `json:"parent_session_id"`
	RootSessionID   string     `json:"root_session_id"`
	WorkerRole      string     `json:"worker_role"`
	Title           *string    `json:"title"`
	StartedAt       time.Time  `json:"started_at"`
	EndedAt         *time.Time `json:"ended_at"`
	SessionBatch    int32      `json:"session_batch"`
	PublishedAt     time.Time  `json:"published_at"`
}

// SessionMinute is one minute of one session that the store has records of: the messages the
// agent wrote in it, the compactions it recorded, the tool calls that began in it, and the first
// and last record of the minute, which give the movement of a session finer than an hour.
type SessionMinute struct {
	Host              string    `json:"host"`
	SessionID         string    `json:"session_id"`
	MinuteUTC         time.Time `json:"minute_utc"`
	AssistantMessages uint32    `json:"assistant_messages"`
	Compactions       uint32    `json:"compactions"`
	ToolStarts        uint32    `json:"tool_starts"`
	FirstEventAt      time.Time `json:"first_event_at"`
	LastEventAt       time.Time `json:"last_event_at"`
	SessionBatch      int32     `json:"session_batch"`
	PublishedAt       time.Time `json:"published_at"`
}

// SessionCompaction is one compaction of one session: when it happened and the kind the store
// recorded for it.
type SessionCompaction struct {
	Host      string    `json:"host"`
	SessionID string    `json:"session_id"`
	At        time.Time `json:"at"`
	Kind      string    `json:"kind"`
}

// SessionHour is one hour of one session tied to one issue: the milliseconds the session was
// open in the hour, its time by the classifier's states, the time and starts of its tool calls by
// class, what its model calls cost, and how many of them carry no price. The hour is the store's
// own sum, which the rows reader adds into the issue's time.
type SessionHour struct {
	IssueKey    string      `json:"issue_key"`
	Host        string      `json:"host"`
	SessionID   string      `json:"session_id"`
	HourUTC     time.Time   `json:"hour_utc"`
	TieVersion  uint64      `json:"tie_version"`
	OpenMs      int64       `json:"open_ms"`
	States      []StateTime `json:"states"`
	Tools       []ToolTime  `json:"tools"`
	ModelCalls  uint64      `json:"model_calls"`
	Unpriced    uint64      `json:"unpriced"`
	PublishedAt time.Time   `json:"published_at"`
}

// StateTime is the milliseconds one session spent in one state of the classifier in one hour.
type StateTime struct {
	State string `json:"state"`
	Ms    int64  `json:"ms"`
}

// ToolTime is the milliseconds one session's tool calls of one class held in one hour, and the
// calls of that class that began in it.
type ToolTime struct {
	Class  string `json:"class"`
	Ms     int64  `json:"ms"`
	Starts uint64 `json:"starts"`
}

// StageVisit is one visit of an issue of the scope to a stage of its work inside the window: the
// issue, the visit's identity, the stage and what it ended in. A row of the Timeline draws it as
// a mark beside Dispatch's own events.
type StageVisit struct {
	IssueKey  string    `json:"issue_key"`
	VisitID   string    `json:"vid"`
	Stage     string    `json:"stage"`
	StartedAt time.Time `json:"started_at"`
	Result    *string   `json:"result"`
}

// ToolCallRow is one tool call of one session as the store's tool-call view gives it: which
// session made it, its identity, the tool, the class the pipeline puts the tool in, when it ran,
// whether it ended in an error, the skill it read where its path names a skill file, and the
// version of the view the row came from. It carries no argument and no result.
type ToolCallRow struct {
	Host        string     `json:"host"`
	SessionID   string     `json:"session_id"`
	CallID      string     `json:"call_id"`
	ToolName    string     `json:"tool_name"`
	ToolClass   string     `json:"tool_class"`
	StartedAt   time.Time  `json:"started_at"`
	EndedAt     *time.Time `json:"ended_at"`
	IsError     *bool      `json:"is_error"`
	SkillName   *string    `json:"skill_name"`
	ToolVersion uint64     `json:"tool_version"`
}

// IntervalRow is one half-open period of one session in one state of the classifier, in UTC
// nanoseconds, with the label the classifier gives it and the version of the set it came from.
type IntervalRow struct {
	Host       string `json:"host"`
	SessionID  string `json:"session_id"`
	FromNs     int64  `json:"from_ns"`
	ToNs       int64  `json:"to_ns"`
	State      string `json:"state"`
	Label      string `json:"label"`
	SetVersion uint64 `json:"set_version"`
}

// MessageRow is one message of one session's transcript as the store's message view gives it.
// It is the only row of any view that holds message content.
type MessageRow struct {
	Host         string    `json:"host"`
	SessionID    string    `json:"session_id"`
	Seq          uint64    `json:"seq"`
	At           time.Time `json:"at"`
	Role         string    `json:"role"`
	Kind         string    `json:"kind"`
	Text         string    `json:"text"`
	ToolCallID   *string   `json:"tool_call_id"`
	SessionBatch int32     `json:"session_batch"`
}
