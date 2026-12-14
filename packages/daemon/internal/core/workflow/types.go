package workflow

import "github.com/sjawhar/legion/daemon/internal/core"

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
	Generation  int64
	Owner       string
	Lingers     bool
	MergerOwed  bool
	Attests     bool
	Evidence    []Attestation
	Told        []Told
	PullRequest PullRequest
	MovedAt     core.Time
	Tasks       []Task
	Runs        []Run
	Rows        []Row
	Applied     []Applied
	Owed        []Owed
	LastEffect  core.EffectID
	PlanRoles   []string
	RoundCap    int64
	Linked      []PullRequest
}

type PullRequest struct {
	State string
	Head  string

	Repo         string
	Number       int64
	Task         string
	MergeForward MergeForward

	Pushes             []Push
	MergeState         string
	Mergeability       string
	HeadChecks         string
	Checks             string
	ReviewRequests     int64
	ReviewRequestsRead bool
	NullMergeableReads int64
	NullMergeableSince core.Time
	StateReadAt        core.Time
	EvidenceReadAt     core.Time
	ConflictRead       string
	ConflictingHead    string
	Decision           ReviewDecision
}

type Task struct {
	ID            string
	Line          []LineStep
	At            int64
	State         TaskState
	StoppedReason string
	Pass          int64
	Needs         []string
	PassedHead    string
	JoinedHead    string
	JoinedInputs  []Input
	JoinAttempt   int64
	Wait          string
	JoinBlocked   bool
	PullState     string
	PullHead      string

	Rounds         int64
	ConflictRounds int64
	CapTold        int64
}

type LineStep struct {
	Phase      Phase
	Role       string
	Claim      string
	Implements bool
	Attests    bool
	Type       string
	Owner      bool
}

type Run struct {
	Task      string
	Place     int64
	Role      string
	Claim     string
	Entry     int64
	MovedBack bool
	Given     bool
	Reviewed  string
}

type Row struct {
	Task         string
	Place        int64
	Role         string
	Claim        string
	Commit       string
	Verdict      string
	Summary      string
	Record       string
	Version      int64
	Report       string
	Session      string
	Completed    core.Time
	FailedTasks  []string
	Decision     ReviewDecision
	ReviewedHead string
	Reviews      []ReviewRead
	Rating       int64
	Reason       string
}

type Applied struct {
	Key    string
	Report string
}

// Owed is a task owed to a claim and not yet delivered: the run it is for, and the effect that owed
// it, whose id is also the episode of its obligation.
type Owed struct {
	Effect core.EffectID
	Claim  string
	Task   string
	Place  int64
	Role   string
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
	At     core.Time
	Report Report
	Effect core.EffectID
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
	Generation   int64
	Serving      int64
	Entry        int64
	Commit       string
	Verdict      string
	Summary      string
	ReturnTo     int64
	FailedTasks  []string
	Body         string
	Write        Write
	Record       string
	Version      int64
	Session      string
	GitHubUnread bool
	Rating       int64
	Reason       string
	MustRate     bool
	Read         AttestationRead
}

func NewReport(at core.Time, r Report) Event {
	return Event{Kind: EventReport, At: at, Report: r}
}

func NewDelivered(at core.Time, effect core.EffectID) Event {
	return Event{Kind: EventDelivered, At: at, Effect: effect}
}

func NewRestart(at core.Time) Event {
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
	EffectOpen     EffectKind = "open"
	EffectClose    EffectKind = "close"
	EffectMoot     EffectKind = "moot"

	EffectPost        EffectKind = "post"
	EffectRoleMessage EffectKind = "role_message"
	EffectCapPrompt   EffectKind = "cap_prompt"
)

type Effect struct {
	ID     core.EffectID
	Kind   EffectKind
	Owe    Owe
	Notice Notice
	Refuse Refusal
	Open   core.Open
	Close  core.Close
	Moot   core.Moot

	Message Message
}

type Owe struct {
	Claim     string
	Role      string
	Task      string
	Place     int64
	Phase     Phase
	Entry     int64
	MovedBack bool
	Report    Handoff
	Reason    string
}

// Handoff is the report a next task carries: the record's word and version, its author's role and
// session, the head, the verdict, the summary and the body.
type Handoff struct {
	Word    string
	Version int64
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
	NoticePullRequestBlocked = "pr-blocked"
)

type Notice struct {
	To    string
	Kind  string
	Task  string
	Place int64
	Why   string

	Summary string
	Topic   string
}

type Refusal struct {
	Status int64
	Code   string
	Words  string
}

// The obligation words the composed step reads: the two kinds of wait this core opens, its two
// outcomes and its two withdrawals.
const (
	ObligationStep      = "step"
	ObligationNotice    = "notice"
	OutcomeDelivered    = "delivered"
	OutcomeAdvanced     = "advanced"
	MootTaskStopped     = "task stopped"
	MootEntrySuperseded = "entry superseded"
)
