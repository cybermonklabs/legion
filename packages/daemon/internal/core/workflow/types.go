package workflow

// Time is the runner's monotone time in milliseconds.
type Time int64

// EffectID names one effect; 0 names none.
type EffectID uint64

// Phase is a phase word, spelled as internal/phase spells it.
type Phase string

const (
	Admitted     Phase = "admitted"
	Planning     Phase = "planning"
	Implementing Phase = "implementing"
	Testing      Phase = "testing"
	Reviewing    Phase = "reviewing"
	StepPhase    Phase = "step"
	Accepting    Phase = "accepting"
	Retro        Phase = "retro"
	Merging      Phase = "merging"
	Verifying    Phase = "verifying"
	Done         Phase = "done"
	Held         Phase = "held"
)

// Role words Step reads.
const (
	Architect   = "architect"
	Planner     = "planner"
	Implementer = "implementer"
	Tester      = "tester"
	Reviewer    = "reviewer"
	Merger      = "merger"
)

// TaskState is where a task is in its line.
type TaskState string

const (
	TaskRunning   TaskState = "running"
	TaskPassed    TaskState = "passed"
	TaskStopped   TaskState = "stopped"
	TaskVerifying TaskState = "verifying"
	TaskDone      TaskState = "done"
)

// Pull request states the record holds.
const (
	PullRequestOpen   = "open"
	PullRequestMerged = "merged"
	PullRequestClosed = "closed"
)

// Review decisions the reviewer's row holds.
const (
	DecisionApproved         = "approved"
	DecisionChangesRequested = "changes_requested"
)

// Verdicts a report carries.
const (
	VerdictPass = "pass"
	VerdictFail = "fail"
)

type State struct {
	Issue       string
	Tree        string
	Generation  uint64
	Owner       string
	Lingers     bool
	MergerOwed  bool
	Attests     bool
	PullRequest PullRequest
	MovedAt     Time
	Tasks       []Task
	Runs        []Run
	Rows        []Row
	Applied     []Applied
	Owed        []Owed
	LastEffect  EffectID
}

type PullRequest struct {
	State string
	Head  string
}

type Task struct {
	ID            string
	Line          []LineStep
	At            int
	State         TaskState
	StoppedReason string
	Pass          int
}

type LineStep struct {
	Phase      Phase
	Role       string
	Claim      string
	Implements bool
}

type Run struct {
	Task      string
	Place     int
	Role      string
	Claim     string
	Entry     int64
	MovedBack bool
	Given     bool
}

type Row struct {
	Task         string
	Place        int
	Role         string
	Claim        string
	Commit       string
	Verdict      string
	Summary      string
	Record       string
	Version      int
	Report       string
	Session      string
	Completed    Time
	FailedTasks  []string
	Decision     string
	DecisionHead string
	Rating       int
	Reason       string
}

type Applied struct {
	Key    string
	Report string
}

type Owed struct {
	Effect EffectID
	Claim  string
	Task   string
	Place  int
	Entry  int64
}

// EventKind names the kind of an Event; the field of that kind carries its payload.
type EventKind string

const (
	EventReport    EventKind = "report"
	EventDelivered EventKind = "delivered"
	EventRestart   EventKind = "restart"
)

type Event struct {
	Kind   EventKind
	At     Time
	Report Report
	Effect EffectID
}

// Write is the outcome of the runner's write of a report's handoff record.
type Write string

const (
	WriteNone      Write = ""
	WriteWritten   Write = "written"
	WriteKeyReused Write = "key_reused"
	WriteFailed    Write = "failed"
)

type Report struct {
	Key          string
	Claim        string
	Role         string
	Task         string
	Generation   uint64
	Serving      uint64
	Entry        int64
	Commit       string
	Verdict      string
	Summary      string
	ReturnTo     int
	FailedTasks  []string
	Body         string
	Write        Write
	Record       string
	Version      int
	Session      string
	GitHubUnread bool
	Rating       int
	Reason       string
	MustRate     bool
}

func NewReport(at Time, r Report) Event {
	return Event{Kind: EventReport, At: at, Report: r}
}

func NewDelivered(at Time, effect EffectID) Event {
	return Event{Kind: EventDelivered, At: at, Effect: effect}
}

func NewRestart(at Time) Event {
	return Event{Kind: EventRestart, At: at}
}

// EffectKind names the kind of an Effect; the field of that kind carries its payload.
type EffectKind string

const (
	EffectOweTask  EffectKind = "owe_task"
	EffectOweEntry EffectKind = "owe_entry"
	EffectStop     EffectKind = "stop"
	EffectNotice   EffectKind = "notice"
	EffectRefuse   EffectKind = "refuse"
)

type Effect struct {
	ID     EffectID
	Kind   EffectKind
	Owe    Owe
	Notice Notice
	Refuse Refusal
}

type Owe struct {
	Claim     string
	Role      string
	Task      string
	Place     int
	Phase     Phase
	Entry     int64
	MovedBack bool
	Report    Handoff
}

// Handoff is the report a next task carries: the record's word and version, its author's role and
// session, the head, the verdict, the summary and the body.
type Handoff struct {
	Word    string
	Version int
	Role    string
	Session string
	Head    string
	Verdict string
	Summary string
	Body    string
}

// Notice kinds.
const (
	NoticeTaskStopped        = "task-stopped"
	NoticeLateReport         = "late-report"
	NoticePullRequestAtOther = "pull-request-at-another-head"
	NoticeReviewStuck        = "review-stuck"
)

type Notice struct {
	To    string
	Kind  string
	Task  string
	Place int
	Why   string
}

type Refusal struct {
	Status int
	Code   string
	Words  string
}
