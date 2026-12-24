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
	Held         Phase = "held"
	Merging      Phase = "merging"
	Verifying    Phase = "verifying"
	Done         Phase = "done"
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
	TaskStopped   TaskState = "stopped"
	TaskPassed    TaskState = "passed"
	TaskVerifying TaskState = "verifying"
	TaskDone      TaskState = "done"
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
	Linked           []PullRequest
	CloseHeld        bool
	Entries          []RoleEntry

	AgentWaiters       []AgentWaiter
	RunningAgentsKnown bool
	RunningAgents      []AgentOccupant

	OpenRuns        []OpenRun
	MergeCannotLand bool

	AwaitingPerson bool
	OwnState       string
	OpenStep       StepEntry
	LostWorkers    []LostWorker

	// LeavesCI is the engine's Config.TestingLeavesCI: the testing move judges only the checks that
	// no CI job runs. The daemon wires it off.
	LeavesCI bool
	// Tested is what the issue holds at the head a tester's report tested, for each task whose report
	// stands (StandingTester) and for the event's report where it carries a serial, sorted by Task.
	// That report replaces its step's row before the decision reads the states, so where both name
	// one task and head, the entry holds the fence of the event's report's serial.
	Tested []TestedStates
}

// TestedStates is what the record holds of an issue's check states at the head a tester's report
// tested (its Repo, spelled as Dispatch keys its states, and its Head): whether the record holds
// every check.state_changed event of the issue from serial 1 through the report's serial
// (FenceReached), whether a set of checks is held at the head (SetKnown) and that set in its order
// (Checks), and each state held there (States, sorted by Check). The loader computes FenceReached
// and each state's Ended, so the step reads no table and no CI case word.
type TestedStates struct {
	Task         string
	Repo         string
	Head         string
	FenceReached bool
	SetKnown     bool
	Checks       []string
	States       []CheckState
}

// CheckState is one check's state at a head as Dispatch published it: State yes, no or unknown,
// its Reason, the case of the CI job that runs the check (CICase, "" for a check no CI job runs),
// and whether that job is known to have ended there (Ended).
type CheckState struct {
	Check  string
	State  string
	Reason string
	CICase string
	Ended  bool
}

// FailingCheck is one check the testing move finds not passing at the tested head: its state and
// reason, and MovedTo, the head the pull request moved to where a CI check that would wait at the
// tested head fails because no read of that head is coming.
type FailingCheck struct {
	Check   string
	State   string
	Reason  string
	MovedTo string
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

	Repo              string
	Number            int64
	Task              string
	Branch            string
	WorkingCopy       string
	CleanReviewFrom   string
	PendingReviewFrom string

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
	ID           string
	Line         []LineStep
	At           int64
	State        TaskState
	Pass         int64
	OwnersRetro  bool
	Needs        []string
	PassedHead   string
	JoinedHead   string
	JoinedInputs []Input
	JoinAttempt  int64
	Wait         string
	JoinBlocked  bool
	JoinUnqueued bool
	PullState    string
	PullHead     string

	AgentHeldByChildren bool

	PassedHeadOnMain  bool
	ReadCompared      []Input
	ReadComparedKnown bool
	PullRepo          string
	PullNumber        int64
	// PullSentAt is when the daemon sent the latest read of the task's own pull request that GitHub
	// answered at the head the record holds (record.PullRequest.SentRead), 0 for none. A read is sent
	// before it is answered, so one sent after a moment shows the pull request after that moment.
	PullSentAt core.Time
	Forward    Forward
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
	Ended      bool
}

type Row struct {
	Task                string
	Place               int64
	Role                string
	Claim               string
	Commit              string
	Verdict             string
	Summary             string
	Record              string
	Version             int64
	Report              string
	Session             string
	Completed           core.Time
	FailedTasks         []string
	Decision            ReviewDecision
	Rating              int64
	Reason              string
	ReviewedHead        string
	Reviews             []ReviewRead
	MainFailureRecorded bool
	MainFailureEntry    int64
	MainFailureAttempt  int64
	MainFailureNoRun    bool
	// Serial is the check states serial of a tester's test record, where SerialKnown: the record
	// carries one, 0 included, so the check states at the tested head decide the step and the row
	// holds no verdict. ReturnTo is the step that tester's report named for a fail. TestedHead is
	// the head the check states are read at: the commit the report named, else the head of the
	// task's own pull request when the report was taken, "" where neither was known.
	Serial      int64
	SerialKnown bool
	ReturnTo    int64
	TestedHead  string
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
	EventSignOff        EventKind = "sign_off"
	EventBackward       EventKind = "backward"
	EventRetry          EventKind = "retry"
	EventWorkerLost     EventKind = "worker_lost"
	// EventTesting decides again the testing move of each task whose tester's report waits on the
	// check states: its Testing names why (a cause of the Cause* words below).
	EventTesting EventKind = "testing"
)

// The causes of a testing event.
const (
	// CauseState is a check.state_changed event of the issue, which the record holds before the
	// event applies.
	CauseState = "state"
	// CauseHeadMove is a synchronize or a reopen that moved the head of a task's own pull request.
	CauseHeadMove = "head-move"
	// CauseHeadRead is a GitHub read of a pull request of the issue at the head the record holds.
	CauseHeadRead = "head-read"
	// CauseHeadUnread is the end, at its bound, of the read a testing move asked for
	// (EffectReadTestedHead) with no read GitHub answered.
	CauseHeadUnread = "head-unread"
	// CauseWaitBound is the bound of a testing move's wait, StrandedReleaseWake after the tester's
	// report (EffectWaitBound).
	CauseWaitBound = "wait-bound"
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
	Testing    TestingEvent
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

// TestingEvent is a testing event's Cause and, for CauseHeadUnread and CauseWaitBound, the wait
// it ends (Wait), which acts only while the tester's report it was asked for still stands.
type TestingEvent struct {
	Cause string
	Wait  TestingWait
}

// TestingWait names one tester's report a testing move waits on: the Task, the Entry of the
// tester's run, the time the report was taken (Completed), its handoff Record, the serial it
// carries, the head it tested (Tested), and the pull request (Repo, Number) a read of it is asked
// of.
type TestingWait struct {
	Task      string
	Entry     int64
	Completed core.Time
	Record    string
	Serial    int64
	Tested    string
	Repo      string
	Number    int64
}

// NewTesting decides again each testing move that waits on the check states, for cause, and for
// a wait's end, the wait it ends.
func NewTesting(at core.Time, cause string, wait TestingWait) Event {
	return Event{Kind: EventTesting, At: at, Testing: TestingEvent{Cause: cause, Wait: wait}}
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
	// Serial is the check states serial of the test record the route wrote for this report, where
	// SerialKnown. It changes only what a taken report does, never whether it is taken: every
	// refusal judges the report as sent, verdict and failed tasks included.
	Serial      int64
	SerialKnown bool
	Place       int64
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

	// EffectReadTestedHead asks for a read of the pull request a testing move waits on (Wait): the
	// runner reads it once its bound passes with no read answered, and applies the end of the read
	// (CauseHeadUnread) where none came.
	EffectReadTestedHead EffectKind = "read_tested_head"
	// EffectWaitBound asks for the bound of a testing move's wait (Wait), StrandedReleaseWake after
	// the tester's report, at which the runner applies CauseWaitBound.
	EffectWaitBound EffectKind = "wait_bound"
)

const EffectJudgeClose EffectKind = "judge_close"

const EffectRound EffectKind = "round"

const EffectTakeMerge EffectKind = "take_merge"

// EffectStartCarriedTask starts a step after its input revisions have been saved.
// RestartFrom and RestartReason carry a fresh read's instructions; otherwise it uses the saved start.
const EffectStartCarriedTask EffectKind = "start_carried_task"

const EffectCarryDefects EffectKind = "carry_defects"

const EffectRecordDefect EffectKind = "record_defect"

type Defect struct {
	Task string
	Role string
	Head string
	Why  string
}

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
	Merge     PullRequestKey
	Tell      Tell
	Late      LateReview
	Inputs    ReadInputs
	AgentWait AgentWaitIdentity

	Message Message
	Wait    TestingWait
	Forward ReadForward
	Defect  Defect

	CarriedTask   string `json:",omitempty"`
	RestartFrom   Phase  `json:",omitempty"`
	RestartReason string `json:",omitempty"`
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
	Accepted      int64
	Fresh         bool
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
	To       string
	Kind     string
	Task     string
	Place    int64
	Why      string
	Role     string
	Phase    Phase
	Summary  string
	Verdict  string
	Topic    string
	Head     string
	WaitsFor string
	Waiting  []string
	Failing  []FailingCheck
}

type Refusal struct {
	Status  int64
	Code    string
	Words   string
	Unspent bool
}

const ObligationStep = "step"

var OpenedKinds = []string{ObligationStep, "start"}
