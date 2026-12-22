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
	MergerOwed      []MergerDebt

	// AwaitingPerson says the issue's root waits on a person before its first step
	// (record.Issue.Awaiting), and OwnState is the issue's own state (record.Issue.OwnState: "",
	// verifying or done): the two own states of the issue no task row holds, which the issue's
	// standing reads over its tasks' (issueStanding, the engine's derivedStanding).
	AwaitingPerson bool
	OwnState       string
	// OpenStep is the open run of a step of the event's task (record.Store.OpenStep), which the
	// architect's move back is fenced on; zero where no event names a task or no step is open.
	OpenStep StepEntry
	// LostWorkers are the points the core keeps of the lost workers of the issue's generation
	// (workerLostJudge), in the order the core kept them.
	LostWorkers []LostWorker
}

// RoleEntry is the highest entry the record holds for Role: over its runs of every generation and
// step and its phases rows, as the engine raises a new entry above it.
type RoleEntry struct {
	Role  string
	Entry int64
}

// StepEntry is one run of a step as the record counts it (record.StepEntry): its task, the kind and
// the place of its place, and the count of starts of that place that began it. The zero value is no
// run.
type StepEntry struct {
	Task   string
	Kind   string
	Place  int64
	Starts int64
}

type PullRequest struct {
	State string
	Head  string
	// Draft is GitHub's draft flag (record.PullRequest.Draft): a linked draft merges in no review
	// round (mergesInRound).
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
	// CommentReviews is the project's `review_on_github: comment` (the engine's
	// Config.CommentReviews), which the loader gives every pull request: no review of the review
	// App decides its round, so a round stuck on it names the reviewer's verdict at its completion
	// as what ends it (undecidedWords, setAsideWords, personApprovalUnreadWords).
	CommentReviews bool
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

	// AttestationReplayPlace is the completed step restored after an early attester reruns.
	// Zero means the task is following its ordinary line.
	AttestationReplayPlace int64

	AgentHeldByChildren bool
	// RetroHeldMovedBack says the task, held for its children before its retro, was held by a move
	// back out of merging: the hold sets it from its move's movedBack (holdsStart), each later tell
	// of the same hold reads it (retroHeldWords), and the release clears it. The engine keeps it as
	// its mark retro-held-moved-back of the run (workflow/retro_hold.go:100-124).
	RetroHeldMovedBack bool

	// PassedHeadOnMain says whether t's last passed head is an ancestor of the head of the issue's
	// base branch: a person merged its work to main outside Legion's merge. The loader reads it
	// with each task, and onMain is it or the task's own pull request's merge.
	PassedHeadOnMain bool
	// EndedUnmerged says that the task was carried into the issue's next change from the run before
	// it, which ended, and that its work did not merge there (record.PlanTask.EndedUnmerged): once
	// its steps passed no join reads it (carriedUnmerged) and no step attests it (attestedInputs).
	EndedUnmerged bool
	// AttestationTargets is the task's attests list. Nil means the plan named no list, as in an
	// older plan. An empty list names no task.
	AttestationTargets []string
	// ReadCompared is the inputs the read of the task's own head compared, in key order, where the
	// loader can name them (ReadComparedKnown). The engine writes beside a read's answer the key
	// read:<task>, the digest of the inputs that read compared
	// (record.StoredPlan.ReadInputs: the join's inputs and the heads at which its inputs were
	// attested), and a read stands only while that digest names the inputs the task needs now
	// (record.StoredPlan.ReadStands); beside it, read:<task>.compared holds those inputs themselves.
	// The loader sets these to them and ReadComparedKnown wherever their digest is the read's
	// (record.ReadCompared), whatever the inputs at load; for a digest-only read, to the inputs its
	// answer found where their digest is the read's, else only where the digest is of the task's
	// ReadInputs at load; otherwise to none and not known. The core compares them with the inputs the
	// task needs at each point of the step (readStands), a pass of the settle that moved one of those
	// inputs among them.
	ReadCompared []Input
	// ReadComparedKnown says ReadCompared names the inputs the read of the task's own head compared.
	ReadComparedKnown bool
	// PullRepo and PullNumber name the task's own branch-ranked pull request: the one its merge selects
	// where the loader knows no selection of the run at its present place (selectedPull).
	PullRepo   string
	PullNumber int64
	// Forward is the loader's answer, of the task's own pull request, to whether only merges of main
	// lead from one head to another (record.PullRequest.ForwardRead): the answer to the read a pass
	// of the task asked (EffectReadForward), From "" where none is.
	Forward Forward
	// DepartingPull is S5's (INFRA-3570): the pull request the run at the task's present place
	// selected, as the loader projects it per task (Known), its recorded absence among them (Known,
	// the zero Key and an empty State). At the step before the merge it is the selection of that
	// step's open run, which the move into merging carries; a step whose run ended has none. At the
	// merge it is the merge run's, open or ended. Known false leaves the merge to the branch-ranked
	// fields above (selectedPull).
	DepartingPull MergeEntryPull
	// TakenMerge is the task's witness that its work is on main (onMain), and not a record that its
	// merge step ran: the pull request whose merge the task took at its merge, or its own pull request
	// whose merge to main GitHub made before the take: observed while the task stood outside its merge
	// place (earlyOwnMerge), ending its held completion as work on main (applyOnMain), or selected for
	// a take a link of the issue's set holds (tell_close_holds), which still comes once the hold
	// clears. It names no head and never lets the task take another merge; the first witness stays,
	// since the record keeps one per task (keepWitness).
	TakenMerge PullRequestKey
	// MergeNoticePhase is the phase the event task stood at before the implementing gate, as the
	// record holds it (the engine's TaskScope.at()). Only the words of the early merge notice read it.
	MergeNoticePhase Phase
	// WasOnMain says that the task's work was on main by a fact that has since fallen: a write of its
	// passed head at another head than the one the loader read PassedHeadOnMain at drops the fact
	// and sets it (passedAt: a pass, passAttested, or the end of a hold as work on main,
	// applyOnMain). Nothing clears it, since main only grows; the record keeps it on the task's row
	// (record.PlanTask.WasOnMain). The return rule reads it (neverReturns, R7): no move back and no
	// failure sends back work that was on main, and no tell names such a return; a rule that sends
	// back only the task's current head reads onMain.
	WasOnMain bool
}

// MergeEntryPull is the pull request a run selected for its task's merge (Task.DepartingPull): its
// Key, its State and whether it merged into another issue's branch, as the record holds that row.
type MergeEntryPull struct {
	Known               bool
	Key                 PullRequestKey
	State               string
	MergedIntoIssueBase bool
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
	// Key is the plan's key of the step (record.PlanStep.AgentKey), "" for a step with no key and
	// for a place no plan step works (the retro, the merge, a run with no plan rows): the move
	// back's words list a task's steps as its plan writes them, role:key (stepListWord, plan.Words).
	Key string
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

	ReviewType    bool
	BeforeWait    bool
	AuxiliaryRead *AuxiliaryRead `json:",omitempty"`
}

// AuxiliaryRead is the tested head and the exact input heads of an extra attesting run.
type AuxiliaryRead struct {
	Head   string
	Inputs []Input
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
	Effect    core.EffectID
	Claim     string
	Task      string
	Place     int64
	Role      string
	Entry     int64
	Auxiliary bool `json:",omitempty"`
}

// AgentOccupant is a running step's two agent identities, and the place on its task's line it runs
// at. The record also lists held steps; ChildrenHeld marks the distinct children-wait case that
// does not reserve an agent.
type AgentOccupant struct {
	Task         string
	Place        int64
	Agent        string
	ClaimAgent   string
	ChildrenHeld bool
}

// AgentWaiter is a wait for an agent the core owns (Episode above 0, its start obligation's): the
// loader gives no waiter of Episode 0, since the record writes and clears a wait row and its start
// obligation together, though the step still reads one as a wait it does not own. The slice is
// sorted by Since and then Task. Start is kept until it ends.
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

	EventAgentAvailable EventKind = "agent_available"
	// EventAwaitAgent hands the core a start the engine's start found its step's agent busy for, so
	// the core holds the one wait for that agent: the engine writes no wait of its own.
	EventAwaitAgent EventKind = "await_agent"
	// EventSignOff is the owner's sign-off of the task SignOffTask names, "" for none (the engine's
	// signOff): judged, and refused, as the engine's sign_off route and fact judge it, otherwise the
	// acceptance's row completes and the settle's sign-off pass runs.
	EventSignOff EventKind = "sign_off"
	// EventBackward is a move back (request_backward_move) of a task by the worker of its step or by
	// the issue's architect from accepting: the core judges it and returns the task.
	EventBackward EventKind = "backward"
	// EventRetry is the one restart of a step's worker (legion claims retry): the core re-sends the
	// entry the step stands on, or keeps the start held for a busy agent, fresh where it asks.
	EventRetry EventKind = "retry"
	// EventWorkerLost says the session of a step's worker ended with none running (a failed claim):
	// the core owes the entry of its step again, so the issue's architect is told.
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

// Backward is a move back of Task, asked by the worker of its step in Role, or by the issue's
// architect from accepting, to the phase To (ReturnTo, the place of the step it names, 0 for none),
// with its Reason. By is the claim that asked it; Entry the entry a phase worker's claim serves (the
// engine's PhaseEntry); Generation and Run the generation and the run of accepting the architect's
// route read.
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

// Retry is a retry of the worker of Role's step (legion claims retry, the controller's and the agent
// door's retry): of Task where it names one, by Claim where it names one, Fresh where it asks for a
// fresh session, with its Reason.
type Retry struct {
	Task   string
	Role   string
	Claim  string
	Fresh  bool
	Reason string
}

// WorkerLost is the session of Claim, working Role, ended with no running session: a request
// between cores, no hold. Limit is the deployment's launch_failure_limit, the number of such ends of
// one run of a step, whenever each fell, after which the core owes its entry no more (workerLostJudge);
// 0 bounds nothing.
type WorkerLost struct {
	Claim string
	Role  string
	Limit int64
}

// LostWorker is a point the core keeps of a lost worker: the session of Claim working the run of
// Entry of the step at Place of Task ended at At, the Nth such point of that claim's run.
type LostWorker struct {
	Claim string
	Task  string
	Place int64
	Entry int64
	At    core.Time
	N     int64
}

// StartPlace is the place of a task a start is about to begin at, on the line of the issue's plan
// in force: its Task and its Place, 0 for a place that line does not hold (the retro beside the
// merge among them). Entry and Role are the entry and role of the run the start runs again where
// it starts a run's own entry once more (the engine's startAgainAt, a relaunch on another role
// profile), Entry 0 and Role "" for a start of an entry no run of the place holds: the run of
// the place it ends keeps the task owed for that entry.
type StartPlace struct {
	Task  string
	Place int64
	Entry int64
	Role  string
}

// WorkPoint names the obligation, opened by this core, whose work point the composed step reached.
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
	// OwnClaim says Claim is the role's own claim of the issue (claim.NewToken), which the scope of a
	// report that names no task reads.
	OwnClaim bool
	Read     AttestationRead
	// Place is the step of Task whose run r reports, as the route resolved that run: the run whose
	// start raised the entry r's claim serves (record.Store.RunOfEntry), else the claim's open or
	// latest run; 0 where that run is no step's or the claim runs none. The attestation fence holds
	// a read behind its step's run to that step (otherStepOfEntry).
	Place int64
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

// NewSettle runs the settle pass over the issue's loaded state after a legacy fact decided it.
func NewSettle(at core.Time) Event {
	return Event{Kind: EventSettle, At: at}
}

// NewSettleStartAgain runs the settle before a start of task's step at place (the engine's
// settleStart): it ends the issue's own runs that are over, the run of that place among them. entry
// and role are those of the run the start runs again at place (the engine's startAgainAt), 0 and ""
// for a start of a new entry.
func NewSettleStartAgain(at core.Time, task string, place, entry int64, role string) Event {
	return Event{Kind: EventSettleStart, At: at, Starting: StartPlace{Task: task, Place: place, Entry: entry, Role: role}}
}

// NewSignOff is the owner's sign-off of task, "" where the call names none.
func NewSignOff(at core.Time, task string) Event {
	return Event{Kind: EventSignOff, At: at, SignOffTask: task}
}

// NewBackward is a move back b (EventBackward).
func NewBackward(at core.Time, b Backward) Event {
	return Event{Kind: EventBackward, At: at, Backward: b}
}

// NewRetry is a retry r of a step's worker (EventRetry).
func NewRetry(at core.Time, r Retry) Event {
	return Event{Kind: EventRetry, At: at, Retry: r}
}

// NewWorkerLost says the session of w's claim ended with none running (EventWorkerLost).
func NewWorkerLost(at core.Time, w WorkerLost) Event {
	return Event{Kind: EventWorkerLost, At: at, WorkerLost: w}
}

// NewAgentAvailable reconciles waiting starts after the record writes a run end or a task change.
func NewAgentAvailable(at core.Time, generation int64) Event {
	return Event{Kind: EventAgentAvailable, At: at, AgentGeneration: generation}
}

// NewAwaitAgent hands the core start, the start of a step the engine's start found its agent busy
// for: its Claim, Role, Task, Place and Phase, MovedBack, the Report it carries, its Reason and the
// input it is Failed for, as an await_agent's Owe names them.
func NewAwaitAgent(at core.Time, start Owe) Event {
	return Event{Kind: EventAwaitAgent, At: at, AgentStart: start}
}

const EventPullRequest EventKind = "pull_request"

// PullRequestEvent is an opened, a reopen, a synchronize, a merge or a close of a pull request,
// applied after its handler's write of the record. Whether the pull request is the task's own is
// the core's judgement, from State.PullRequest (State.OwnsPullRequest). Cause is "" for the
// implementing gate's own event, or one of the causes of a merge (S5, INFRA-3570).
type PullRequestEvent struct {
	Task        string
	PullRequest PullRequest
	Tells       bool
	Cause       string
}

// The causes of a pull_request event of a merge (S5, INFRA-3570): merge, the engine's observation of
// a merge outside a batch; merge_batch, that observation at its trigger inside a batch; and
// merge_batch_round, the implementing gate of a merge_batch whose effects held the early own merge
// notice, at the batch's flush. merge_recheck and merge_entry are the core's own recheck of the
// event's task at its merge place and the engine's handed merge entry, and merge_final is the core's
// issue-final decision of an issue none of whose tasks stands at its merge, which names no task:
// internal causes, which observe nothing on GitHub. The task of a run with no plan rows is "", so a
// merge_recheck of task "" is that task's recheck, never the issue-final decision.
const (
	CauseMerge           = "merge"
	CauseMergeBatch      = "merge_batch"
	CauseMergeBatchRound = "merge_batch_round"
	CauseMergeRecheck    = "merge_recheck"
	CauseMergeEntry      = "merge_entry"
	CauseMergeFinal      = "merge_final"
)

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

// EffectRound asks for the obligation of a review round the reviewer's completion left moving
// nothing (openRound): Owe names the reviewer's claim, the task, its place and phase and the run's
// entry, and Message.Body is what the obligation's work point would tell the reviewer. Neither the
// composed route nor the runner opens an obligation on it, and the runner sends nothing: a round
// that moved nothing is silent, as on main.
const EffectRound EffectKind = "round"

const EffectReadMergeState EffectKind = "read_merge_state"

// EffectTakeMerge has the runner take, as the task's own, a merge GitHub already made of the pull
// request the task's run selected (takeMerge), wherever the core reaches the task at its merge step:
// the move into merging, the start of the merger of a task already there, GitHub's merge event, the
// engine's handed entry (merge_entry) and the recheck of a task at its merge (merge_recheck: a link
// change, a version or the boot). Step names that merge step (Task, Place, Role and the claim the
// line gives it, never a run: the runner ends the run that stands there itself) and Merge the pull
// request taken. No merger starts and the task stands done at its merge; only the take that leaves
// no other task unfinished (lastToFinish) enters the issue into verifying, and an earlier take ends
// its task alone.
const EffectTakeMerge EffectKind = "take_merge"

// EffectEnterVerifying has the runner enter the issue into verifying with no take, where no task
// stands at its merge and the issue-final decision moves it (issueFinal): Step.Task names the task
// that took its merge at its merge place (tookMergeAtMergePlace), whose taken merge the verifying
// stands over; no other field is set.
const EffectEnterVerifying EffectKind = "enter_verifying"

// EffectMergeWaiting is the issue-final decision held where no task stands at its merge: a link or
// this process's boot holds the close of an issue whose selected tasks are all finished
// (issueFinal). It carries nothing, writes nothing, tells no one and opens no wait; the merge
// recheck answers it as held.
const EffectMergeWaiting EffectKind = "merge_waiting"

// EffectCarryDefects has the carrier record the open defects of the task's generation, which a move
// back out of the retro or the merge carries and the start of the place it reaches names, before it
// carries that start. Step names the task, the place it left and that place's role.
const EffectCarryDefects EffectKind = "carry_defects"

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
	Forward ReadForward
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
	Auxiliary  bool `json:",omitempty"`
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
	// Accepted is the place of the step the owner's sign-off accepted, on the start a move out of
	// the owner's acceptance emits for the step it enters (the owe_task, or the await_agent that
	// holds it where the agent is busy): the sign-off pass's move (settleSignOffs) and the
	// attestation settle's move out of an acceptance. It is the place before the acceptance, so 0
	// where the acceptance is the line's first place, and 0 on every other start (INFRA-6532 S4;
	// LEGION 2026-12-18 00:59Z and 01:16Z; the copy's acceptedMove). The carrier reads it, so the
	// engine no longer infers a sign-off from the state's shape.
	Accepted int64
	// Fresh says the start this owe makes retries its claim in a fresh session, as a retry asks: a
	// start held for a busy agent keeps it, its release owes it so, and the sessions core reads it
	// when it starts the agent.
	Fresh         bool
	AuxiliaryRead *AuxiliaryRead `json:",omitempty"`
}

// Handoff is the report a next task carries: the record's word and version, its author's role and
// session, the head, the verdict, the summary, the body, and the Record that holds it, the row's.
// The runner tells a late review's report from what the Handoff carries, since the step that
// carried it may have joined the reviewed task again and cleared the reviewer's row (rejoinedRow).
type Handoff struct {
	Word      string
	Version   int64
	Role      string
	Session   string
	Head      string
	Verdict   string
	Summary   string
	Body      string
	Auxiliary *AuxiliaryHandoff `json:",omitempty"`
	Record    string
}

// AuxiliaryHandoff keeps the report link and phase needed to replay a return without an ordinary phase row.
type AuxiliaryHandoff struct {
	Phase  Phase
	Record string
}

// Notice kinds.
const (
	NoticePhaseFinished      = "phase-finished"
	NoticePullRequestMissing = "pull-request-missing"
	NoticeReviewStuck        = "review-stuck"
	// NoticeRestartsStopped tells the architect that the core owes no automatic restart after
	// at least launch_failure_limit losses in the worker's current run.
	NoticeRestartsStopped = "worker-restarts-stopped"
	// NoticePullRequestMerged tells the owner that the task's own pull request merged to main while
	// the task stood outside its merge (the engine's pr-merged).
	NoticePullRequestMerged = "pr-merged"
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

// Refusal is a refused event's answer: its HTTP status, code and words. Unspent says the request's
// fact stays unspent, so the same request is judged again: a move back's fences against a record
// that moved since its requester read it (its generation, its run of accepting) and a phase
// worker's claim that does not work the step, as the engine answered them (Result.Unspent).
type Refusal struct {
	Status  int64
	Code    string
	Words   string
	Unspent bool
}

// The obligation kind this core opens beside the start obligation of a busy agent's held start
// (agent_wait.go). Outcomes and withdrawals come from the shared leaf.
const ObligationStep = "step"

// OpenedKinds is every obligation kind this core opens: the step obligation of an owed task and the
// start obligation of a busy agent's held start. The composed step holds each until the core closes
// or withdraws it, so each needs a production event that ends it (the adapter's closing-event check,
// corerun/workflowcore TestEveryKindTheCoreOpensHasAProductionCloser).
var OpenedKinds = []string{ObligationStep, "start"}
