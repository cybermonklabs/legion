package activitytimeline

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
)

// MaxViewPairs is the most sessions one read of a store view names. A page of session ties can
// hold more pairs than distinct session IDs, so a reader splits a page into reads of this size.
const MaxViewPairs = 6000

// RowViews reads the store views that the Timeline's rows need beside the session ties of
// activity.Store: the session rows of the tied sessions, their activity by the minute, their
// compactions, their hours and the stage visits of the scope's issues. Every read takes the
// scope, which binds the projects the viewer sees against the issue keys each row carries, and
// names the sessions it reads, which the caller took from the ties. A read the store refuses for
// its memory limit answers an error that activity.Store.IsReadLimit reports, and the caller
// splits the page at activity.Store.SessionMidpoint and reads each half after a recheck of the
// viewer's access. The implementation is the telemetry reader of the store's public activity
// views; the stand-ins answer the same cases from the same SQL.
type RowViews interface {
	Sessions(ctx context.Context, scope activity.Scope, sessions []SessionKey, children bool) ([]SessionRow, error)
	ActivityMinutes(ctx context.Context, scope activity.Scope, sessions []SessionKey, window activity.Window) ([]SessionMinute, error)
	Compactions(ctx context.Context, scope activity.Scope, sessions []SessionKey, window activity.Window) ([]SessionCompaction, error)
	SessionHours(ctx context.Context, scope activity.Scope, window activity.Window, page activity.SessionPage, host string) ([]SessionHour, error)
	StageVisits(ctx context.Context, scope activity.Scope, window activity.Window) ([]StageVisit, error)
}

// SessionViews reads the store views that one session's detail needs: the session and the
// sessions below it, its compactions, its tool calls, its classifier sets and its transcript.
// Each read names the sessions it reads, which the caller has proved the viewer reaches through
// an issue of its scope, and binds the projects the viewer sees as every other store read does.
// TranscriptEntries is the only read that answers content, and the only one whose view the
// store's owners may refuse: where it is refused, the detail answers every other part and says
// why beside the transcript.
type SessionViews interface {
	Sessions(ctx context.Context, scope activity.Scope, sessions []SessionKey, children bool) ([]SessionRow, error)
	Compactions(ctx context.Context, scope activity.Scope, sessions []SessionKey, window activity.Window) ([]SessionCompaction, error)
	ToolCalls(ctx context.Context, scope activity.Scope, sessions []SessionKey, window activity.Window) ([]ToolCallRow, error)
	StateSets(ctx context.Context, scope activity.Scope, sessions []SessionKey) ([]StateSetRow, error)
	TranscriptEntries(ctx context.Context, scope activity.Scope, sessions []SessionKey, window activity.Window, after TranscriptCursor, limit int) ([]TranscriptEntry, error)
}

// SessionKey is one session of the transcript store: the store keys a session by its host and its
// ID together, and every read of a store view names the pairs it reads.
type SessionKey struct {
	Host      string `json:"host"`
	SessionID string `json:"session_id"`
}

// SessionRow is one row of the session view: the session as one batch of the store wrote it, with
// the title and role of the transcript, the session that started it, when it ran, the issue keys
// its working folder names, and the issue keys the viewer is checked against. A session has one
// row for each batch that rewrote it until the store merges them, so a reader takes the row of
// the newest batch. A nil StartedAt is a state the readers test, not an error.
type SessionRow struct {
	Host          string     `json:"host"`
	SessionID     string     `json:"session_id"`
	Batch         int32      `json:"batch"`
	Title         *string    `json:"title"`
	Role          *string    `json:"role"`
	ParentSession *string    `json:"parent_session"`
	StartedAt     *time.Time `json:"started_at"`
	EndedAt       *time.Time `json:"ended_at"`
	CwdIssues     []string   `json:"cwd_issues"`
	IssueKeys     []string   `json:"issue_keys"`
}

// SessionMinute is one minute of one session in which the store holds a record of it: the
// messages the agent wrote, the compactions it recorded, the tool calls that began, and the first
// and last record of the minute. The store publishes no minutes: the read groups the message
// facts and the tool-call starts by the minute they fall in, as the prototype's activity points
// do, so that a bucket of the Timeline, which is at least one minute, counts each session once.
type SessionMinute struct {
	Host              string    `json:"host"`
	SessionID         string    `json:"session_id"`
	Minute            time.Time `json:"minute"`
	AssistantMessages uint32    `json:"assistant_messages"`
	Compactions       uint32    `json:"compactions"`
	ToolStarts        uint32    `json:"tool_starts"`
	FirstEventAt      time.Time `json:"first_event_at"`
	LastEventAt       time.Time `json:"last_event_at"`
}

// SessionCompaction is one compaction of one session: the message row the store holds for it,
// with the identity the prototype gives it, its place in the session and when it happened.
type SessionCompaction struct {
	Host      string    `json:"host"`
	SessionID string    `json:"session_id"`
	ID        string    `json:"id"`
	Seq       int64     `json:"seq"`
	At        time.Time `json:"at"`
}

// SessionHour is one hour of one session tied to one issue: the milliseconds the session was
// open in the hour, its time by the classifier's states, the time and starts of its tool calls by
// class, how many model calls it made and how many of them carry no price. The hour is the
// store's own sum, which the rows reader adds into the issue's time. It is the experiment hours
// view, which takes any issue keys, not only an experiment's.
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

// ToolCallRow is one version of one tool call of one session: which tool, the class the store's
// own rule puts it in, when it ran and how it ended, the revision and batch that wrote it, and
// what the store's parser read of the skills the call loaded. A call has one row for each version
// the store holds, so a reader takes the newest committed revision and batch of each call. It
// carries no argument, no intent and no result text: those are content, which only the
// transcript view answers.
type ToolCallRow struct {
	Host           string      `json:"host"`
	SessionID      string      `json:"session_id"`
	CallID         string      `json:"call_id"`
	Tool           *string     `json:"tool"`
	Class          string      `json:"class"`
	StartedAt      *time.Time  `json:"started_at"`
	EndedAt        *time.Time  `json:"ended_at"`
	DurationS      *float64    `json:"duration_s"`
	IsError        *bool       `json:"is_error"`
	ExitCode       *int32      `json:"exit_code"`
	IsAsync        *bool       `json:"is_async"`
	Rev            int64       `json:"rev"`
	Batch          int32       `json:"batch"`
	ResultLine     *int64      `json:"result_line"`
	SkillCandidate bool        `json:"skill_candidate"`
	SkillLoads     []SkillLoad `json:"skill_loads"`
	SkillOperands  uint32      `json:"skill_operands"`
	SkillReader    string      `json:"skill_reader"`
	SkillSetup     bool        `json:"skill_setup"`
}

// SkillLoad is one skill that a tool call read, as the store's parser names it: the skill's name,
// the way the call reached it, and whether the call read only a part of it. One call can read
// several skills, one of them whole and another in part, and the store gives no file path for any
// of them.
type SkillLoad struct {
	Name    string `json:"name"`
	Method  string `json:"method"`
	Partial bool   `json:"partial"`
}

// StateSetRow is one set of the store's classifier for one session and one outcome: the version
// and classifier that wrote it, the cuts it was taken at, its intervals and the facts beside
// them. A session has one set for each outcome and version the store holds, so a reader takes the
// newest version of each outcome. The detail's time by activity counts an interval whose clock is
// whole, whose counted flag is set and whose end is after its start.
type StateSetRow struct {
	Host       string          `json:"host"`
	SessionID  string          `json:"session_id"`
	Outcome    string          `json:"outcome"`
	Version    uint64          `json:"version"`
	Classifier string          `json:"classifier"`
	Epoch      uint32          `json:"epoch"`
	CutLoads   int64           `json:"cut_loads"`
	CutInval   int64           `json:"cut_inval"`
	Intervals  []StateInterval `json:"intervals"`
	HasError   bool            `json:"has_error"`
}

// StateInterval is one period of one set in one state of the classifier: when it ran, which clock
// measured it, whether it counts towards the session's time, the kind of wait it was, and the
// calls it waited on. The text of a wait target is content and is not in it.
type StateInterval struct {
	State       string       `json:"state"`
	StartedAt   time.Time    `json:"started_at"`
	EndedAt     time.Time    `json:"ended_at"`
	Clock       string       `json:"clock"`
	Counted     bool         `json:"counted"`
	WaitKind    string       `json:"wait_kind"`
	WaitTargets []WaitTarget `json:"wait_targets"`
}

// WaitTarget is one thing an interval waited on: the kind of target and the tool call it names.
type WaitTarget struct {
	Kind   string `json:"kind"`
	CallID string `json:"call_id"`
}

// TranscriptEntry is one entry of one session's transcript inside the window: a message or a tool
// call as the page shows it, with the identity the store computes for it, when it happened, its
// kind and its text, cut to the length the page reads. It is the only row of any view that holds
// content.
type TranscriptEntry struct {
	Host      string    `json:"host"`
	SessionID string    `json:"session_id"`
	EntryID   string    `json:"entry_id"`
	Source    string    `json:"source"`
	At        time.Time `json:"at"`
	Kind      string    `json:"kind"`
	Text      string    `json:"text"`
	Batch     int32     `json:"batch"`
}

// TranscriptCursor is where a page of the transcript starts: the entry after the one it names, in
// the order the page reads, which is the entry's time and then its identity. A zero cursor starts
// at the first entry of the window.
type TranscriptCursor struct {
	At      time.Time `json:"at"`
	EntryID string    `json:"entry_id"`
}

// FoundByParent is the value of a session tie's FoundBy that says the tie was found through the
// session's parent: such a session is a subagent of the row, and a tied session found any other
// way is an agent of it.
const FoundByParent = "parent"
