package workflow

import "github.com/sjawhar/legion/daemon/internal/core"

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

const (
	Architect   = "architect"
	Planner     = "planner"
	Implementer = "implementer"
	Tester      = "tester"
	Reviewer    = "reviewer"
	Merger      = "merger"
)

type TaskState string

const (
	TaskRunning   TaskState = "running"
	TaskPassed    TaskState = "passed"
	TaskVerifying TaskState = "verifying"
	TaskDone      TaskState = "done"

	TaskHeld TaskState = "held"
)

const (
	PullRequestOpen   = "open"
	PullRequestMerged = "merged"
	PullRequestClosed = "closed"
)

const (
	DecisionApproved         = "approved"
	DecisionChangesRequested = "changes_requested"
)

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
	Receipts    []MergerReceipt
	Attests     bool
	Evidence    []Attestation
	Told        []Told
	PullRequest PullRequest
	Implementer string
	MovedAt     core.Time
	Tasks       []Task
	Runs        []Run
	Rows        []Row
	Applied     []Applied
	Owed        []Owed
	LastEffect  core.EffectID

	OutOfWorkflow bool

	OwnArchitect     string
	ChildrenWait     ChildrenWait
	ChildrenWaitedAt core.Time
	OpenChildren     []OpenChild
	Beneath          []string
	Resting          []RestingRoot
	Linked           []PullRequest
	CloseHeld        bool
	Entries          []RoleEntry

	AgentWaiters       []AgentWaiter
	RunningAgentsKnown bool
	RunningAgents      []AgentOccupant

	OpenRuns        []OpenRun
	TreeWaits       bool
	MergeCannotLand bool

	// AwaitingPerson says the issue's root waits on a person before its first step
	// (record.Issue.Awaiting), and OwnState is the issue's own state (record.Issue.OwnState: "",
	// verifying or done): the two own states of the issue no task row holds, which the issue's
	// standing reads over its tasks' (issueStanding, the engine's derivedStanding).
	AwaitingPerson bool
	OwnState       string
	OpenStep       StepEntry
	LostWorkers    []LostWorker
}

type RoleEntry struct {
	Role  string
	Entry int64
}

type StepEntry struct {
	Task   string
	Kind   string
	Place  int64
	Starts int64
}

type PullRequest struct {
	State string
	Head  string
	Draft bool

	Repo                string
	Number              int64
	Task                string
	Branch              string
	MergedIntoIssueBase bool
	WorkingCopy         string
	MergeForward        MergeForward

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
	CommentReviews     bool
}

type Task struct {
	ID                      string
	Line                    []LineStep
	At                      int64
	State                   TaskState
	Pass                    int64
	OwnersRetro             bool
	RetroHeldTold           []string
	Needs                   []string
	PassedHead              string
	JoinedHead              string
	JoinedInputs            []Input
	JoinAttempt             int64
	Wait                    string
	JoinBlocked             bool
	JoinUnqueued            bool
	PullState               string
	PullHead                string
	PullMergeForward        MergeForward
	PullMergedIntoIssueBase bool

	AgentHeldByChildren bool
	RetroHeldMovedBack  bool

	PassedHeadOnMain  bool
	ReadCompared      []Input
	ReadComparedKnown bool
	PullRepo          string
	PullNumber        int64
	Forward           Forward
}

type LineStep struct {
	Phase      Phase
	Role       string
	Claim      string
	Implements bool
	Attests    bool
	Type       string
	Owner      bool
	Agent      string
	ClaimAgent string
	Key        string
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
	Phase     Phase

	ReviewType bool
	BeforeWait bool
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
	Rating       int64
	Reason       string
	ReviewedHead string
	Reviews      []ReviewRead
}

type Applied struct {
	Key    string
	Report string
}

type Owed struct {
	Effect core.EffectID
	Claim  string
	Task   string
	Place  int64
	Role   string
	Entry  int64
}

type AgentOccupant struct {
	Task         string
	Place        int64
	Agent        string
	ClaimAgent   string
	ChildrenHeld bool
}

type AgentWaiter struct {
	Generation   int64
	Task         string
	Place        int64
	Role         string
	Claim        string
	Agent        string
	ClaimAgent   string
	Since        core.Time
	Episode      core.EffectID
	ChildrenHeld bool
	Start        Owe
}

type AgentWaitIdentity struct {
	Generation int64
	Since      core.Time
	Agent      string
	ClaimAgent string
}

type EventKind string

const (
	EventReport      EventKind = "report"
	EventDelivered   EventKind = "delivered"
	EventWorkPoint   EventKind = "work_point"
	EventSettle      EventKind = "settle"
	EventSettleStart EventKind = "settle_start"

	EventAgentAvailable EventKind = "agent_available"
	EventAwaitAgent     EventKind = "await_agent"
	// EventSignOff is the owner's sign-off of the task SignOffTask names, "" for none (the engine's
	// signOff): judged, and refused, as the engine's sign_off route and fact judge it, otherwise the
	// acceptance's row completes and the settle's sign-off pass runs.
	EventSignOff    EventKind = "sign_off"
	EventBackward   EventKind = "backward"
	EventRetry      EventKind = "retry"
	EventWorkerLost EventKind = "worker_lost"
)

type Event struct {
	Kind   EventKind
	At     core.Time
	Report Report
	Effect core.EffectID
	Point  WorkPoint

	PullRequest PullRequestEvent

	AgentGeneration int64
	AgentStart      Owe

	Starting StartPlace

	SignOffTask string

	Backward   Backward
	Retry      Retry
	WorkerLost WorkerLost
}

type Backward struct {
	Task       string
	Role       string
	To         Phase
	ReturnTo   int64
	Reason     string
	By         string
	Entry      int64
	Generation int64
	Run        StepEntry
}

type Retry struct {
	Task   string
	Role   string
	Claim  string
	Fresh  bool
	Reason string
}

type WorkerLost struct {
	Claim string
	Role  string
	Limit int64
}

type LostWorker struct {
	Claim string
	Task  string
	Place int64
	Entry int64
	At    core.Time
	N     int64
}

type StartPlace struct {
	Task  string
	Place int64
	Entry int64
	Role  string
}

type WorkPoint struct {
	Kind    string
	Subject string
	Episode int64
}

type Report struct {
	Key          string
	Claim        string
	Role         string
	Task         string
	Generation   int64
	Serving      int64
	ClaimHolds   string
	Entry        int64
	Commit       string
	Verdict      string
	Summary      string
	ReturnTo     int64
	FailedTasks  []string
	Body         string
	Record       string
	Version      int64
	Session      string
	GitHubUnread bool
	Rating       int64
	Reason       string
	OwnClaim     bool
	Read         AttestationRead
	Place        int64
}

func NewReport(at core.Time, r Report) Event {
	return Event{Kind: EventReport, At: at, Report: r}
}

func NewDelivered(at core.Time, effect core.EffectID) Event {
	return Event{Kind: EventDelivered, At: at, Effect: effect}
}

func NewWorkPoint(at core.Time, kind, subject string, episode int64) Event {
	return Event{Kind: EventWorkPoint, At: at, Point: WorkPoint{Kind: kind, Subject: subject, Episode: episode}}
}

func NewSettle(at core.Time) Event {
	return Event{Kind: EventSettle, At: at}
}

func NewSettleStartAgain(at core.Time, task string, place, entry int64, role string) Event {
	return Event{Kind: EventSettleStart, At: at, Starting: StartPlace{Task: task, Place: place, Entry: entry, Role: role}}
}

// NewSignOff is the owner's sign-off of task, "" where the call names none.
func NewSignOff(at core.Time, task string) Event {
	return Event{Kind: EventSignOff, At: at, SignOffTask: task}
}

func NewBackward(at core.Time, b Backward) Event {
	return Event{Kind: EventBackward, At: at, Backward: b}
}

func NewRetry(at core.Time, r Retry) Event {
	return Event{Kind: EventRetry, At: at, Retry: r}
}

func NewWorkerLost(at core.Time, w WorkerLost) Event {
	return Event{Kind: EventWorkerLost, At: at, WorkerLost: w}
}

func NewAgentAvailable(at core.Time, generation int64) Event {
	return Event{Kind: EventAgentAvailable, At: at, AgentGeneration: generation}
}

func NewAwaitAgent(at core.Time, start Owe) Event {
	return Event{Kind: EventAwaitAgent, At: at, AgentStart: start}
}

const EventPullRequest EventKind = "pull_request"

type PullRequestEvent struct {
	Task        string
	PullRequest PullRequest
	Tells       bool
}

func NewPullRequest(at core.Time, p PullRequestEvent) Event {
	return Event{Kind: EventPullRequest, At: at, PullRequest: p}
}

type EffectKind string

const (
	EffectOweTask    EffectKind = "owe_task"
	EffectOweEntry   EffectKind = "owe_entry"
	EffectNotice     EffectKind = "notice"
	EffectRefuse     EffectKind = "refuse"
	EffectOpen       EffectKind = "open"
	EffectClose      EffectKind = "close"
	EffectMoot       EffectKind = "moot"
	EffectEndStep    EffectKind = "end_step"
	EffectReportStep EffectKind = "report_step"
	EffectRateRetro  EffectKind = "rate_retro"

	EffectPost        EffectKind = "post"
	EffectRoleMessage EffectKind = "role_message"
)

const EffectJudgeClose EffectKind = "judge_close"

const EffectRound EffectKind = "round"

const EffectReadMergeState EffectKind = "read_merge_state"

const EffectTakeMerge EffectKind = "take_merge"

const EffectCarryDefects EffectKind = "carry_defects"

type PullRequestKey struct {
	Repo   string
	Number int64
}

type Effect struct {
	ID        core.EffectID
	Kind      EffectKind
	Owe       Owe
	Notice    Notice
	Refuse    Refusal
	Open      core.Open
	Close     core.Close
	Moot      core.Moot
	Step      StepRecord
	Read      PullRequestKey
	Merge     PullRequestKey
	Tell      Tell
	Late      LateReview
	Inputs    ReadInputs
	Join      Join
	AgentWait AgentWaitIdentity

	Message Message
	Forward ReadForward
}

const (
	ResultPassed  = "passed"
	ResultFailed  = "failed"
	ResultStopped = "stopped"
)

type StepRecord struct {
	Task       string
	Place      int64
	Role       string
	Claim      string
	Entry      int64
	Result     string
	ReturnedTo int64
	Record     string
	Commit     string
	Rating     int64
	Reason     string
	Generation int64
}

type Owe struct {
	Claim         string
	Role          string
	Task          string
	Place         int64
	Phase         Phase
	Entry         int64
	MovedBack     bool
	Report        Handoff
	Reason        string
	Failed        FailedInput
	Resent        bool
	FromAgentWait bool
	// Accepted is the place of the step the owner's sign-off accepted, on the start a move out of
	// the owner's acceptance emits for the step it enters (the owe_task, or the await_agent that
	// holds it where the agent is busy): the sign-off pass's move (settleSignOffs) and the
	// attestation settle's move out of an acceptance. It is the place before the acceptance, so 0
	// where the acceptance is the line's first place, and 0 on every other start (INFRA-6532 S4;
	// LEGION 2026-12-18 00:59Z and 01:16Z). The carrier reads it, so the
	// engine no longer infers a sign-off from the state's shape.
	Accepted int64
	Fresh    bool
}

type Handoff struct {
	Word    string
	Version int64
	Role    string
	Session string
	Head    string
	Verdict string
	Summary string
	Body    string
	Record  string
}

const (
	NoticePhaseFinished      = "phase-finished"
	NoticePullRequestMissing = "pull-request-missing"
	NoticeReviewStuck        = "review-stuck"
	NoticeRestartsStopped    = "worker-restarts-stopped"
)

type Notice struct {
	To      string
	Kind    string
	Task    string
	Place   int64
	Why     string
	Role    string
	Phase   Phase
	Summary string
	Verdict string
	Topic   string
}

type Refusal struct {
	Status  int64
	Code    string
	Words   string
	Unspent bool
}

const ObligationStep = "step"

var OpenedKinds = []string{ObligationStep, "start"}
