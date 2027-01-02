package activitytimeline

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
)

// ErrViewNotGranted is the error a read of Views wraps when the store does not admit a session it
// names, or Dispatch's reader may not read the view: the caller answers that part empty or null
// beside activity.ReasonNotGranted.
var ErrViewNotGranted = errors.New("activity view not granted")

// MaxViewPairs is the most sessions one read of a store view names. A page of session ties can
// hold more pairs than distinct session IDs, so a reader splits a page into reads of this size.
const MaxViewPairs = 6000

// Views reads every public activity view of the store that the Timeline and the session detail
// read beside the session ties of activity.Store, one method for each view of the store's paper
// (V0a-V6, E2, E5), with two reads that group a view in the statement: ActivityMinutes, the
// message facts and tool-call starts by minute, and Compactions, the compaction rows of the
// message facts. Every read takes the scope, whose Visible projects the statement binds against
// the issue keys each row of a view carries, so a read answers only the rows of sessions the
// viewer may see. A read by session names the pairs it reads, at most MaxViewPairs, which the
// caller took from the ties or proved through a stage visit; a read by host reference names them,
// and an empty list reads every one with a public tie. The views give the sessions this reader
// may show, so no answer built from them claims that every session is there. A read the store
// refuses for its memory limit answers an error that activity.Store.IsReadLimit reports, and the
// caller splits its pairs and
// reads each half after a recheck of the viewer's access. TranscriptEntries is the only read that
// answers content, and the only one whose view the store's owners may refuse: where it is
// refused, the detail answers every other part and says why beside the transcript. The
// implementation is the telemetry reader of the store's public activity views; the stand-ins
// answer the same cases from the same SQL.
type Views interface {
	Loads(ctx context.Context, scope activity.Scope, hostRefs []string) ([]LoadRow, error)
	LoadStarts(ctx context.Context, scope activity.Scope, hostRefs []string) ([]LoadStartRow, error)
	HostInvalidations(ctx context.Context, scope activity.Scope, hostRefs []string) ([]HostInvalidationRow, error)
	Sessions(ctx context.Context, scope activity.Scope, sessions []SessionKey, children bool) ([]SessionRow, error)
	SessionBatches(ctx context.Context, scope activity.Scope, sessions []SessionKey) ([]SessionBatchRow, error)
	SessionResets(ctx context.Context, scope activity.Scope, sessions []SessionKey) ([]SessionResetRow, error)
	SessionInvalidations(ctx context.Context, scope activity.Scope, sessions []SessionKey) ([]SessionInvalidationRow, error)
	IssueLinks(ctx context.Context, scope activity.Scope, sessions []SessionKey) ([]IssueLinkRow, error)
	MessageFacts(ctx context.Context, scope activity.Scope, sessions []SessionKey, since time.Time) ([]MessageFactRow, error)
	ActivityMinutes(ctx context.Context, scope activity.Scope, sessions []SessionKey, window activity.Window) ([]SessionMinute, error)
	Compactions(ctx context.Context, scope activity.Scope, sessions []SessionKey, window activity.Window) ([]SessionCompaction, error)
	ToolCalls(ctx context.Context, scope activity.Scope, sessions []SessionKey, window activity.Window) ([]ToolCallRow, error)
	SkillOffers(ctx context.Context, scope activity.Scope, sessions []SessionKey) ([]SkillOfferRow, error)
	StateSets(ctx context.Context, scope activity.Scope, sessions []SessionKey) ([]StateSetRow, error)
	IntervalCuts(ctx context.Context) ([]IntervalCutRow, error)
	IntervalEpochs(ctx context.Context) ([]IntervalEpochRow, error)
	TranscriptEntries(ctx context.Context, scope activity.Scope, sessions []SessionKey, window activity.Window, after TranscriptCursor, limit int) ([]TranscriptEntry, error)
	SessionHours(ctx context.Context, scope activity.Scope, window activity.Window, page activity.SessionPage, hostRef string) ([]SessionHour, error)
	StageVisits(ctx context.Context, scope activity.Scope, window activity.Window) ([]StageVisit, error)
}

// RowViews is the Views that the Timeline's rows, totals and issue reads take.
type RowViews = Views

// SessionViews is the Views that the session detail takes.
type SessionViews = Views

// LoadRow is one load of one host reference's batch into the store: when it was loaded, its place in the
// store's commit order, how many parts it wrote and how many sessions it reset. A row of another
// view is committed at a cut when its batch has a load before the cut.
type LoadRow struct {
	HostRef       string    `json:"host_ref"`
	Batch         int32     `json:"batch"`
	LoadedAt      time.Time `json:"loaded_at"`
	LoadBlock     int64     `json:"load_block"`
	Parts         uint32    `json:"parts"`
	ResetSessions uint32    `json:"reset_sessions"`
}

// LoadStartRow is the start of one host reference's batch load, which holds the batch's rows until the load
// ends.
type LoadStartRow struct {
	HostRef   string    `json:"host_ref"`
	Batch     int32     `json:"batch"`
	StartedAt time.Time `json:"started_at"`
}

// HostInvalidationRow is one invalidation of one host reference's records, without the session it names.
type HostInvalidationRow struct {
	HostRef    string    `json:"host_ref"`
	At         time.Time `json:"at"`
	InvalBlock int64     `json:"inval_block"`
}

// SessionBatchRow is one batch that wrote a session: a committed one names the session.
type SessionBatchRow struct {
	HostRef   string `json:"host_ref"`
	SessionID string `json:"session_id"`
	Batch     int32  `json:"batch"`
}

// SessionResetRow is one reset of one file of a session by one batch: a reset with no scope is the
// file's floor, and a later reset of another scope than usage replaces or changes the session.
type SessionResetRow struct {
	HostRef     string  `json:"host_ref"`
	SessionID   string  `json:"session_id"`
	Batch       int32   `json:"batch"`
	RawFileHash uint64  `json:"raw_file_hash"`
	Scope       *string `json:"scope"`
}

// SessionInvalidationRow is one invalidation of a session's records: when, by which source, and
// its place in the store's commit order.
type SessionInvalidationRow struct {
	HostRef    string    `json:"host_ref"`
	SessionID  string    `json:"session_id"`
	At         time.Time `json:"at"`
	Source     string    `json:"source"`
	InvalBlock int64     `json:"inval_block"`
}

// IssueLinkRow is one version of one link between an issue and a session, deleted and shared
// versions included, so that a reader takes the newest version of each link. The viewer is
// checked against the link's own issue key.
type IssueLinkRow struct {
	IssueKey      string        `json:"issue_key"`
	HostRef       string        `json:"host_ref"`
	SessionID     string        `json:"session_id"`
	ParentSession string        `json:"parent_session"`
	Depth         uint8         `json:"depth"`
	FoundBy       string        `json:"found_by"`
	WorkerRole    string        `json:"worker_role"`
	Role          string        `json:"role"`
	StartedAt     time.Time     `json:"started_at"`
	EndedAt       *time.Time    `json:"ended_at"`
	Version       uint64        `json:"version"`
	IsDeleted     bool          `json:"is_deleted"`
	IsShared      bool          `json:"is_shared"`
	ClaimPeriods  []ClaimPeriod `json:"claim_periods"`
}

// ClaimPeriod is one period in which a link's issue was claimed. ReleasedAt is null while the
// claim stands.
type ClaimPeriod struct {
	ClaimedAt  time.Time  `json:"claimed_at"`
	ReleasedAt *time.Time `json:"released_at"`
}

// MessageFactRow is one message of a session without its text: its place and time, its role and
// kind, the call it answers, the batch and file line that wrote it, and the facts the store reads
// from the text: the kind of a tool result, the digest of a read's path list, the background job
// it launched, and whether it is a relaunch notice. Ts is null for a message with no time.
type MessageFactRow struct {
	HostRef       string     `json:"host_ref"`
	SessionID     string     `json:"session_id"`
	Seq           int64      `json:"seq"`
	Ts            *time.Time `json:"ts"`
	Role          string     `json:"role"`
	Kind          string     `json:"kind"`
	ToolCallID    *string    `json:"tool_call_id"`
	Batch         int32      `json:"batch"`
	RawFileHash   uint64     `json:"raw_file_hash"`
	RawLine       int64      `json:"raw_line"`
	ResultKind    *string    `json:"result_kind"`
	ListDigest    string     `json:"list_digest"`
	BackgroundJob *string    `json:"background_job"`
	Relaunch      bool       `json:"relaunch"`
}

// SkillOfferRow is one capture of the skills a session was offered: the capture, its place and
// time, the batch and file that wrote it, and the offered names. OffersParsed is false when the
// store could not read the capture's list, which is not the same as an empty list.
type SkillOfferRow struct {
	HostRef      string     `json:"host_ref"`
	SessionID    string     `json:"session_id"`
	EntryID      string     `json:"entry_id"`
	BlockIndex   int32      `json:"block_index"`
	Ts           *time.Time `json:"ts"`
	Kind         string     `json:"kind"`
	Batch        int32      `json:"batch"`
	RawFileHash  uint64     `json:"raw_file_hash"`
	HasSkills    bool       `json:"has_skills"`
	Offered      []string   `json:"offered"`
	OffersParsed bool       `json:"offers_parsed"`
}

// IntervalCutRow is one cut the store's classifier was taken at: when, and the commit order of
// the loads and invalidations it covers.
type IntervalCutRow struct {
	TakenAt  time.Time `json:"taken_at"`
	CutLoads int64     `json:"cut_loads"`
	CutInval int64     `json:"cut_inval"`
}

// IntervalEpochRow is one epoch of the store's classifier and when it began.
type IntervalEpochRow struct {
	Epoch uint32    `json:"epoch"`
	At    time.Time `json:"at"`
}

// SessionKey is one session of the transcript store: the views key a session by a host reference
// and its ID together, and every read of a store view names the pairs it reads. A host reference
// is an opaque, stable string that names no machine; an answer carries it only to address the
// session again, and a page never shows it. The session route is addressed by both, since an ID
// alone can name sessions of two host references.
type SessionKey struct {
	HostRef   string `json:"host_ref"`
	SessionID string `json:"session_id"`
}

// SessionRow is one row of the session view: the session as one batch of the store wrote it, with
// the title and role of the transcript, the session that started it, when it ran, the issue keys
// its working folder names, and the issue keys the viewer is checked against. A session has one
// row for each batch that rewrote it until the store merges them, so a reader takes the row of
// the newest batch. A nil StartedAt is a state the readers test, not an error.
type SessionRow struct {
	HostRef       string     `json:"host_ref"`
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
	HostRef           string    `json:"host_ref"`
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
	HostRef     string    `json:"host_ref"`
	SessionID   string    `json:"session_id"`
	ID          string    `json:"id"`
	Seq         int64     `json:"seq"`
	At          time.Time `json:"at"`
	Batch       int32     `json:"batch"`
	RawFileHash uint64    `json:"raw_file_hash"`
}

// SessionHour is one hour of one session tied to one issue: the milliseconds the session was
// open in the hour, its time by the classifier's states, the time and starts of its tool calls by
// class, how many model calls it made and how many of them carry no price. The hour is the
// store's own sum, which the rows reader adds into the issue's time. It is the experiment hours
// view, which takes any issue keys, not only an experiment's.
type SessionHour struct {
	IssueKey    string      `json:"issue_key"`
	HostRef     string      `json:"host_ref"`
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

// StageVisit is one visit of an issue of the scope to a stage of its work that touches the
// window: the issue, the visit's identity, the stage, when it ran, what it ended in, and the
// session IDs the visit names, which the store gives without their host reference. A row of the Timeline
// draws it as a mark beside Dispatch's own events, and the session detail reaches a session that
// a visit names and no link ties.
type StageVisit struct {
	IssueKey  string     `json:"issue_key"`
	VisitID   string     `json:"vid"`
	Stage     string     `json:"stage"`
	StartedAt time.Time  `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at"`
	Result    *string    `json:"result"`
	Session   string     `json:"session"`
	Sessions  []string   `json:"sessions"`
}

// ToolCallRow is one version of one tool call of one session: which tool, the class the store's
// own rule puts it in, when it ran and how it ended, the revision and batch that wrote it, and
// what the store's parser read of the skills the call loaded. A call has one row for each version
// the store holds, so a reader takes the newest committed revision and batch of each call. It
// carries no argument, no intent and no result text: those are content, which only the
// transcript view answers.
type ToolCallRow struct {
	HostRef        string       `json:"host_ref"`
	SessionID      string       `json:"session_id"`
	CallID         string       `json:"call_id"`
	Tool           *string      `json:"tool"`
	Class          string       `json:"class"`
	StartedAt      *time.Time   `json:"started_at"`
	EndedAt        *time.Time   `json:"ended_at"`
	DurationS      *float64     `json:"duration_s"`
	IsError        *bool        `json:"is_error"`
	ExitCode       *int32       `json:"exit_code"`
	IsAsync        *bool        `json:"is_async"`
	Rev            int64        `json:"rev"`
	Batch          int32        `json:"batch"`
	RawFileHash    uint64       `json:"raw_file_hash"`
	ResultLine     *int64       `json:"result_line"`
	SkillCandidate bool         `json:"skill_candidate"`
	SkillLoads     []SkillLoad  `json:"skill_loads"`
	SkillOperands  uint32       `json:"skill_operands"`
	SkillReader    string       `json:"skill_reader"`
	SkillSplits    []SkillSplit `json:"skill_splits"`
	SkillSetup     bool         `json:"skill_setup"`
}

// SkillSplit is one way the store's parser can split the paths of a read call: the digest of the
// path list it gives, how many operands, and the skills it reads. A reader keeps the split whose
// digest equals the ListDigest of the call's result.
type SkillSplit struct {
	Digest   string      `json:"digest"`
	Operands uint32      `json:"operands"`
	Loads    []SkillLoad `json:"loads"`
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
	HostRef    string          `json:"host_ref"`
	SessionID  string          `json:"session_id"`
	Outcome    string          `json:"outcome"`
	Version    uint64          `json:"version"`
	Classifier string          `json:"classifier"`
	Epoch      uint32          `json:"epoch"`
	CutLoads   int64           `json:"cut_loads"`
	CutInval   int64           `json:"cut_inval"`
	Intervals  []StateInterval `json:"intervals"`
	Facts      []StateFact     `json:"facts"`
	HasError   bool            `json:"has_error"`
}

// StateFact is one fact the classifier recorded beside a set's intervals: its kind, its class and
// when it held.
type StateFact struct {
	Kind      string    `json:"kind"`
	Class     string    `json:"class"`
	StartedAt time.Time `json:"started_at"`
	EndedAt   time.Time `json:"ended_at"`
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
	HostRef     string    `json:"host_ref"`
	SessionID   string    `json:"session_id"`
	EntryID     string    `json:"entry_id"`
	Source      string    `json:"source"`
	At          time.Time `json:"at"`
	Kind        string    `json:"kind"`
	Text        string    `json:"text"`
	Batch       int32     `json:"batch"`
	RawFileHash uint64    `json:"raw_file_hash"`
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
