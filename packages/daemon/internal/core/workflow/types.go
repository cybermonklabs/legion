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
	TaskVerifying TaskState = "verifying"
	TaskDone      TaskState = "done"

	// TaskHeld is a task held for a cause other than its children (its worker's claim failed, for
	// one): it stands held, where no role works, so a report of its step is of no phase.
	TaskHeld TaskState = "held"

	// TaskCancelled is a task a head_failed ended where no return can take its work back (design
	// row 1 of INFRA-3570, R16's cancellation): not done, not passed and not merged. The runner keeps
	// its pushed head under an archival tag, with the defect as the reason (cancel_task).
	TaskCancelled TaskState = "cancelled"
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
	PlanRoles   []string

	OutOfWorkflow bool

	OwnArchitect     string
	ChildrenWait     ChildrenWait
	ChildrenWaitedAt core.Time
	OpenChildren     []OpenChild
	Beneath          []string
	Resting          []RestingRoot
	RoundCap         int64
	Linked           []PullRequest
	CloseHeld        bool
	Entries          []RoleEntry

	AgentWaiters       []AgentWaiter
	RunningAgentsKnown bool
	RunningAgents      []AgentOccupant

	OpenRuns        []OpenRun
	TreeWaits       bool
	MergeCannotLand bool

	// RerunFreshAfter is the deployment's rerun_fresh_after (design row 4 of INFRA-3570): a step that
	// runs again this many times in a row starts a fresh agent, and twice this many tells the
	// controller. 0 is never; the config refuses a value below 1.
	RerunFreshAfter int64
	// OpenDefects is each defect the issue recorded whose next change has not started: a failure that
	// would record one of them again records nothing new (record_defect is idempotent).
	OpenDefects []Defect
}

// RoleEntry is the highest entry the record holds for Role: over its runs of every generation and
// step and its phases rows, as the engine raises a new entry above it.
type RoleEntry struct {
	Role  string
	Entry int64
}

type PullRequest struct {
	State string
	Head  string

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
}

type Task struct {
	ID               string
	Line             []LineStep
	At               int64
	State            TaskState
	Pass             int64
	OwnersRetro      bool
	RetroHeldTold    []string
	Needs            []string
	PassedHead       string
	JoinedHead       string
	JoinedInputs     []Input
	JoinAttempt      int64
	Wait             string
	JoinBlocked      bool
	JoinUnqueued     bool
	PullState        string
	PullHead         string
	PullMergeForward MergeForward

	Rounds         int64
	ConflictRounds int64
	CapTold        int64

	AgentHeldByChildren bool

	// Reruns counts the runs again of the step at At, in a row (design row 4 of INFRA-3570); 0 once
	// the task leaves that place. The adapter sets it to 0 at a new generation.
	Reruns int64
	// LastReturn is the task's last head_failed return: its head and the failing checks it has
	// carried so far. A later head_failed at that head makes no second return.
	LastReturn HeadReturn
}

// HeadReturn is the head of a task's last head_failed return and the failing checks that return has
// carried so far. The runner clears it when the head of the task's pull request moves.
type HeadReturn struct {
	Head    string
	Failing []string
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

// AgentOccupant is a running step's two agent identities. The record also lists held steps;
// ChildrenHeld marks the distinct children-wait case that does not reserve an agent.
type AgentOccupant struct {
	Task         string
	Agent        string
	ClaimAgent   string
	ChildrenHeld bool
}

// AgentWaiter includes legacy waiters (Episode 0), because they retain their place in the queue.
// The slice is sorted by Since and then Task. Start is kept for a core-owned wait until it ends.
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

// AgentWaitIdentity stays on the retained await_agent effect after the task's wait row is cleared.
type AgentWaitIdentity struct {
	Generation int64
	Since      core.Time
	Agent      string
	ClaimAgent string
}

// EventKind names the kind of an Event; the field of that kind carries its payload.
type EventKind string

const (
	EventReport    EventKind = "report"
	EventDelivered EventKind = "delivered"
	EventWorkPoint EventKind = "work_point"
	EventRestart   EventKind = "restart"
	// EventSettle runs the core's settle pass over the issue's own loaded state after a legacy fact
	// has decided it: the attestation settle, the end of the issue's own runs that are over, the
	// release of its own retro held for children once nothing holds it, and the join of its own tasks
	// that a re-admission carried a join wait for. It is the one settler of those decisions for the
	// issue's own objects; what a settle decides of other issues of the tree stays the engine's.
	EventSettle EventKind = "settle"
	// EventSettleStart is the settle before a start of a step (the engine's settleStart): it ends
	// the issue's own runs that are over, the run of the place starting again among them, and runs
	// no other pass of a settle.
	EventSettleStart EventKind = "settle_start"

	EventAgentAvailable      EventKind = "agent_available"
	EventAgentWaitsWithdrawn EventKind = "agent_waits_withdrawn"
	// EventAwaitAgent hands the core a start the engine's start found its step's agent busy for, so
	// the core holds the one wait for that agent: the engine writes no wait of its own.
	EventAwaitAgent EventKind = "await_agent"
)

type Event struct {
	Kind   EventKind
	At     core.Time
	Report Report
	Effect core.EffectID
	Point  WorkPoint

	PullRequest PullRequestEvent

	AgentGeneration int64
	AgentWithdrawal core.Withdrawal
	AgentStart      Owe

	Starting StartPlace

	HeadFailed HeadFailed
}

// StartPlace is the place of a task a start is about to begin at, on the line of the issue's plan
// in force: its Task and its Place, 0 for a place that line does not hold (the retro beside the
// merge among them).
type StartPlace struct {
	Task  string
	Place int64
}

// WorkPoint names the obligation, opened by this core, whose work point the composed step reached.
type WorkPoint struct {
	Kind    string
	Subject string
	Episode int64
}

// Write is the outcome of the completion route's write of a report's handoff record, made before
// the fact.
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
	ClaimHolds   string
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
	// OwnClaim says Claim is the role's own claim of the issue (claim.NewToken), which the scope of a
	// report that names no task reads.
	OwnClaim bool
	Read     AttestationRead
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

func NewRestart(at core.Time) Event {
	return Event{Kind: EventRestart, At: at}
}

// NewSettle runs the settle pass over the issue's loaded state after a legacy fact decided it.
func NewSettle(at core.Time) Event {
	return Event{Kind: EventSettle, At: at}
}

// NewSettleStart runs the settle before a start of task's step at place (the engine's settleStart):
// it ends the issue's own runs that are over, the run of that place among them.
func NewSettleStart(at core.Time, task string, place int64) Event {
	return Event{Kind: EventSettleStart, At: at, Starting: StartPlace{Task: task, Place: place}}
}

// EventHeadFailed is a check of CI or the merge that failed at the head of a task's own pull
// request (design row 1 of INFRA-3570): HeadFailed names the task, the head and the kind.
const EventHeadFailed EventKind = "head_failed"

// The kinds of a head_failed: a CI check failed at the head, or the merge queue removed the
// task's entry at the head with no merge.
const (
	HeadFailedCI    = "ci"
	HeadFailedMerge = "merge"
)

// HeadFailed is a failure of Kind (HeadFailedCI or HeadFailedMerge) at Head, the head of Task's own
// pull request when the runner saw it.
type HeadFailed struct {
	Task string
	Head string
	Kind string
	// Failing and Cancelled are the checks the record reads once the settlement applies, so the one
	// start the core owes carries them (R7a).
	Failing   []string
	Cancelled []string
}

// NewHeadFailed applies failed, a check of CI or the merge that failed at a task's head.
func NewHeadFailed(at core.Time, failed HeadFailed) Event {
	return Event{Kind: EventHeadFailed, At: at, HeadFailed: failed}
}

// NewAgentAvailable reconciles waiting starts after the record writes a run end or a task change.
func NewAgentAvailable(at core.Time, generation int64) Event {
	return Event{Kind: EventAgentAvailable, At: at, AgentGeneration: generation}
}

// NewAgentWaitsWithdrawn withdraws a generation's waits when its lifecycle ends.
func NewAgentWaitsWithdrawn(at core.Time, generation int64, by core.Withdrawal) Event {
	return Event{Kind: EventAgentWaitsWithdrawn, At: at, AgentGeneration: generation, AgentWithdrawal: by}
}

// NewAwaitAgent hands the core start, the start of a step the engine's start found its agent busy
// for: its Claim, Role, Task, Place and Phase, MovedBack, the Report it carries, its Reason and the
// input it is Failed for, as an await_agent's Owe names them.
func NewAwaitAgent(at core.Time, start Owe) Event {
	return Event{Kind: EventAwaitAgent, At: at, AgentStart: start}
}

const EventPullRequest EventKind = "pull_request"

// PullRequestEvent is an opened, a reopen or a synchronize of a pull request, applied after its
// handler's write of the record.
type PullRequestEvent struct {
	Task        string
	PullRequest PullRequest
	Own         bool
	Tells       bool
}

func NewPullRequest(at core.Time, p PullRequestEvent) Event {
	return Event{Kind: EventPullRequest, At: at, PullRequest: p}
}

// EffectKind names the kind of an Effect; the field of that kind carries its payload.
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

// EffectJudgeClose has the close of the issue judged again; it carries no payload.
const EffectJudgeClose EffectKind = "judge_close"

const EffectReadMergeState EffectKind = "read_merge_state"

// EffectTakeMerge has the runner take, at the move into merging, a merge GitHub already made of the
// task's pull request as the issue's own: no merger starts, and the issue enters verifying.
const EffectTakeMerge EffectKind = "take_merge"

// EffectRecordDefect has the runner record Defect as a defect of the issue, as a role's
// report_defect records one, which starts the issue's next change (R22): the failure of a step of a
// task that implements nothing, where no return can take the work back.
const EffectRecordDefect EffectKind = "record_defect"

// EffectCancelTask has the runner cancel Defect.Task as R16's cancellation does: its pushed head
// kept under an archival tag, with Defect.Why as the reason (design row 1 of INFRA-3570). It opens,
// closes and moots nothing, and owes no start.
const EffectCancelTask EffectKind = "cancel_task"

// Defect is a defect of the issue a failed step found: the Task and Place of that step, and Why, the
// defect's text.
type Defect struct {
	Task  string
	Place int64
	Why   string
}

// PullRequestKey names a pull request by its repository and number, as workflow.PullRequestKey does
// for the engine's Config.ReadMergeState.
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
	Defect  Defect
}

// The results a move ends a run with, and the end of a run no move named.
const (
	ResultPassed  = "passed"
	ResultFailed  = "failed"
	ResultStopped = "stopped"
)

// StepRecord is a write to the Dispatch step record of one run, named by its Task, Place, Role,
// Claim and Entry. end_step carries the Result of the move that ended the run, the place the work
// returns to (ReturnedTo, 0 for none), the handoff Record the run's completion wrote and the Commit
// the run ends at ("" where the runner reads the head of the run's pull request); the end of a run
// the settle finds over carries Result stopped and the run's Generation, which is 0 on every other
// write, each of a run of the issue's own generation; report_step carries the Record of a report of
// a run a move already ended; rate_retro carries the retro's Rating of the plan and its Reason.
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
	Claim     string
	Role      string
	Task      string
	Place     int64
	Phase     Phase
	Entry     int64
	MovedBack bool
	Report    Handoff
	Reason    string
	Failed    FailedInput
	// Resent marks an owe_entry that sends again a task Owed still holds (rule 8c): it opens no
	// wait, so the runner keeps no second owed copy of it.
	Resent bool
	// FromAgentWait makes the carrier use the original persisted WaitedStart rather than
	// reconstructing its pull selection, first-start flag, task and readmission.
	FromAgentWait bool
	// Fresh makes the start begin a new session of its claim (design row 4: a step that ran again
	// RerunFreshAfter times in a row).
	Fresh bool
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
	NoticePhaseFinished      = "phase-finished"
	NoticePullRequestMissing = "pull-request-missing"
	NoticeReviewStuck        = "review-stuck"
	NoticePullRequestBlocked = "pr-blocked"
	// NoticeRerunFresh tells the owner a step ran again RerunFreshAfter times in a row and starts a
	// fresh agent (design row 4 of INFRA-3570).
	NoticeRerunFresh = "rerun-fresh"
	// NoticeRerunController, addressed to no one (To ""), tells the project's controller of a step
	// that keeps running again; the runner routes it there.
	NoticeRerunController = "rerun-controller"
)

// Notice is what a notice tells To. A phase-finished notice names the Role whose step a move ended,
// the Phase it left, and that step's Summary and Verdict, as the engine's move notice does.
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
	Status int64
	Code   string
	Words  string
}

// The obligation kind this core opens beside the start obligation of a busy agent's held start
// (agent_wait.go). Outcomes and withdrawals come from the shared leaf.
const ObligationStep = "step"

// OpenedKinds is every obligation kind this core opens: the step obligation of an owed task and the
// start obligation of a busy agent's held start. The composed step holds each until the core closes
// or withdraws it, so each needs a production event that ends it (the adapter's closing-event check,
// corerun/workflowcore TestEveryKindTheCoreOpensHasAProductionCloser).
var OpenedKinds = []string{ObligationStep, "start"}
