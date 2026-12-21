import Cores.Core

/-!
# `Workflow` types: the exact copy of `internal/core/workflow/types.go`

Each Go struct is a structure with its fields in the same order, each `int64` an `Int64`, each
string type a `String` abbreviation, and each slice a `List` in the order the Go keeps it. A field
whose Go name is a Lean keyword takes guillemets (`«at»`, `«open»`, `«from»`). The structs
`types.go`'s fields name from `attest.go`, `merger.go`, `review.go` and `tree.go` are here too, each
before the first structure that holds it; the constants of those files are not.
-/

namespace Workflow

/-- `workflow.Phase`. -/
abbrev Phase := String

def Admitted : Phase := "admitted"
def Planning : Phase := "planning"
def Implementing : Phase := "implementing"
def Testing : Phase := "testing"
def Reviewing : Phase := "reviewing"
def StepPhase : Phase := "step"
def Accepting : Phase := "accepting"
def Retro : Phase := "retro"
def Merging : Phase := "merging"
def Verifying : Phase := "verifying"
def Done : Phase := "done"
def Held : Phase := "held"

def Architect : String := "architect"
def Planner : String := "planner"
def Implementer : String := "implementer"
def Tester : String := "tester"
def Reviewer : String := "reviewer"
def Merger : String := "merger"

/-- `workflow.TaskState`. -/
abbrev TaskState := String

def TaskRunning : TaskState := "running"
def TaskPassed : TaskState := "passed"
def TaskVerifying : TaskState := "verifying"
def TaskDone : TaskState := "done"
def TaskStopped : TaskState := "stopped"

def PullRequestOpen : String := "open"
def PullRequestMerged : String := "merged"
def PullRequestClosed : String := "closed"

def DecisionApproved : String := "approved"
def DecisionChangesRequested : String := "changes_requested"

def VerdictPass : String := "pass"
def VerdictFail : String := "fail"

/-- `workflow.MergerReceipt` (`merger.go`). -/
structure MergerReceipt where
  claim : String
  commit : String
  generation : Int64
  entry : Int64
  deriving DecidableEq, Repr, Inhabited

/-- `workflow.Attestation` (`attest.go`). -/
structure Attestation where
  task : String
  attester : String
  position : Int64
  entry : Int64
  attempt : Int64
  sourceHead : String
  readHead : String
  verdict : String
  report : String
  deriving DecidableEq, Repr, Inhabited

/-- `workflow.Told` (`attest.go`). -/
structure Told where
  kind : String
  key : String
  deriving DecidableEq, Repr, Inhabited

/-- `workflow.LandedMergeForward` (`attest.go`). -/
structure LandedMergeForward where
  head : String
  landed : String
  deriving DecidableEq, Repr, Inhabited

/-- `workflow.MergeForward` (`attest.go`). -/
structure MergeForward where
  head : String
  base : String
  role : String
  phase : Phase
  own : Bool
  landed : String
  earlier : List LandedMergeForward
  withdrawn : Bool
  deriving DecidableEq, Repr, Inhabited

/-- `workflow.Push` (`review.go`). -/
structure Push where
  before : String
  sha : String
  deriving DecidableEq, Repr, Inhabited

/-- `workflow.DeferredStuck` (`review.go`). -/
structure DeferredStuck where
  repo : String
  number : Int64
  head : String
  record : String
  version : Int64
  deriving DecidableEq, Repr, Inhabited

/-- `workflow.StuckTold` (`review.go`). -/
structure StuckTold where
  state : String
  hold : String
  deriving DecidableEq, Repr, Inhabited

/-- `workflow.ReviewDecision` (`review.go`). -/
structure ReviewDecision where
  state : String
  head : String
  body : String
  person : Bool
  refused : String
  deferred : DeferredStuck
  toldHead : String
  toldState : String
  told : List StuckTold
  deriving DecidableEq, Repr, Inhabited

structure PullRequest where
  state : String
  head : String
  /-- GitHub's draft flag, `record.PullRequest.Draft`: a linked draft merges in no review round (`mergesInRound`). -/
  draft : Bool
  repo : String
  number : Int64
  task : String
  branch : String
  mergedIntoIssueBase : Bool
  workingCopy : String
  mergeForward : MergeForward
  pushes : List Push
  mergeState : String
  mergeability : String
  headChecks : String
  checks : String
  reviewRequests : Int64
  reviewRequestsRead : Bool
  nullMergeableReads : Int64
  nullMergeableSince : Core.Time
  stateReadAt : Core.Time
  evidenceReadAt : Core.Time
  conflictRead : String
  conflictingHead : String
  decision : ReviewDecision
  /-- `workflow.PullRequest.CommentReviews`: the project's `review_on_github: comment`, which the loader gives every pull
  request, so a round stuck on it names the reviewer's verdict at its completion as what ends it. -/
  commentReviews : Bool := false
  deriving DecidableEq, Repr, Inhabited

/-- `workflow.ChildrenWait` (`tree.go`). -/
structure ChildrenWait where
  owner : String
  start : Phase
  reason : String
  since : Core.Time
  children : List String
  deriving DecidableEq, Repr, Inhabited

/-- `workflow.OpenChild` (`tree.go`). -/
structure OpenChild where
  key : String
  status : String
  cycle : String
  deriving DecidableEq, Repr, Inhabited

/-- `workflow.Input` (`attest.go`). -/
structure Input where
  key : String
  head : String
  deriving DecidableEq, Repr, Inhabited

structure LineStep where
  phase : Phase
  role : String
  claim : String
  implements : Bool
  attests : Bool
  type : String
  owner : Bool
  agent : String := ""
  claimAgent : String := ""
  key : String := ""
  together : Bool := false
  deriving DecidableEq, Repr, Inhabited

structure Task where
  id : String
  line : List LineStep
  «at» : Int64
  state : TaskState
  pass : Int64
  ownersRetro : Bool
  needs : List String
  passedHead : String
  joinedHead : String
  joinedInputs : List Input
  joinAttempt : Int64
  wait : String
  joinBlocked : Bool
  joinUnqueued : Bool := false
  pullState : String
  pullHead : String
  pullMergeForward : MergeForward
  pullMergedIntoIssueBase : Bool := false
  /-- The task's work is on main without its own pull request: its last passed head is an ancestor of the head of the
  issue's base branch, from the ancestry read the engine makes (LEGION, 2026-12-17 23:45Z and 2026-12-18 00:51Z, R7:
  "a task whose work is already on main does not return: it merged by itself, or a person merged it outside Legion's
  merge"). The one fact `onMain` reads beside the task's own pull request. -/
  passedHeadOnMain : Bool := false
  /-- The inputs the read of the task's own head compared, in key order, where the loader can name them
  (`readComparedKnown`). The engine writes beside a read's answer the key `read:<task>`, the digest of the inputs that
  read compared (`record.StoredPlan.ReadInputs`: the join's inputs and the heads at which its inputs were attested,
  `record.ReadInputsDigest`), and a read stands only while that digest names the inputs the task needs now
  (`record.StoredPlan.ReadStands`); beside it, under `read:<task>.compared`, it writes those inputs themselves. The
  loader sets these to them and `readComparedKnown` wherever their digest is the read's (`record.ReadCompared`),
  whatever the inputs at load; for a digest-only read, to the inputs its answer found where their digest is the read's,
  else only where the digest is of the task's `ReadInputs` at load; otherwise to none and not known. The copy compares
  them with the inputs the task needs at each point of the step (`readStands`, `Attest.lean`). -/
  readCompared : List Input := []
  /-- Whether `readCompared` names the inputs the read of the task's own head compared (see `readCompared`). -/
  readComparedKnown : Bool := false
  /-- The repository and number of the task's own pull request (the record's row of it, `PullRequestRowOfTask`): the
  pull request a merge of this task takes, and whose close holds are told (LEGION's decision of 2026-12-18 01:51Z: the
  move into a merge decides from, and names, the moving task's own pull request, never the event's). -/
  pullRepo : String := ""
  pullNumber : Int64 := 0
  groupTaken : List Int64 := []
  groupReturnTo : Int64 := 0
  deriving DecidableEq, Repr, Inhabited

structure Run where
  task : String
  place : Int64
  role : String
  claim : String
  entry : Int64
  movedBack : Bool
  given : Bool
  reviewed : String
  phase : Phase
  reviewType : Bool
  beforeWait : Bool
  startHead : String := ""
  deriving DecidableEq, Repr, Inhabited

/-- `workflow.ReviewRead` (`review.go`). -/
structure ReviewRead where
  claim : String
  head : String
  entry : Int64
  deriving DecidableEq, Repr, Inhabited

structure Row where
  task : String
  place : Int64
  role : String
  claim : String
  commit : String
  verdict : String
  summary : String
  record : String
  version : Int64
  report : String
  session : String
  completed : Core.Time
  failedTasks : List String
  decision : ReviewDecision
  rating : Int64
  reason : String
  reviewedHead : String
  reviews : List ReviewRead
  deriving DecidableEq, Repr, Inhabited

structure Applied where
  key : String
  report : String
  deriving DecidableEq, Repr, Inhabited

/-- `workflow.Owed`: a task owed to a claim whose wait is open; `effect` is also its episode. -/
structure Owed where
  effect : Core.EffectID
  claim : String
  task : String
  place : Int64
  role : String
  entry : Int64
  deriving DecidableEq, Repr, Inhabited
structure Handoff where
  word : String
  version : Int64
  role : String
  session : String
  head : String
  verdict : String
  summary : String
  body : String
  deriving DecidableEq, Repr, Inhabited

/-- `workflow.FailedInput` (`attest.go`). -/
structure FailedInput where
  task : String
  place : Int64
  input : String
  head : String
  reviewHead : String
  reviewBody : String
  /-- Where the settle returns a task whose own head's read lacks inputs: each input the read compared that the head
  does not contain, in key order (main's `lackingInputs`, `workflow/attestation.go:830-840`). The runner names them in
  the start, as main does ("inputs not contained: key=head", `:789-791`). -/
  lacking : List Input := []
  /-- Where the settle returns a task no read can serve: its step has no run in this generation (main's start words,
  `workflow/attestation.go:806-808`). -/
  unread : Bool := false
  deriving DecidableEq, Repr, Inhabited

/-- One joined member's report carried with its group's move (`workflow.GroupReport`). -/
structure GroupReport where
  place : Int64
  head : String
  verdict : String
  returnTo : Int64
  report : String
  role : String
  record : String
  version : Int64
  session : String
  summary : String
  deriving DecidableEq, Repr, Inhabited

/-- `workflow.Owe`. `accepted` is the place of the step the owner's sign-off accepted, on the start of the step the
sign-off's move enters (`markAccepted`, `Step.lean`), 0 on every other owe (INFRA-6532 S4; LEGION, 2026-12-18 00:59Z):
the start effect names the sign-off, where the engine inferred it from the state's shape. -/
structure Owe where
  claim : String
  role : String
  task : String
  place : Int64
  phase : Phase
  entry : Int64
  movedBack : Bool
  report : Handoff
  reason : String
  failed : FailedInput
  resent : Bool
  fromAgentWait : Bool := false
  fresh : Bool := false
  groupReports : List GroupReport := []
  accepted : Int64 := 0
  deriving DecidableEq, Repr, Inhabited

/-- `workflow.AgentOccupant`: a task of the record's running-step snapshot, the place of the step it runs, and the
agents that step holds. The place is read where a start asks under which agent its own open run works
(`startIdentity`, `Step.lean`): a run admitted before the upgrade that moved a cross-role step onto its own role's
claim keeps the agent-named claim it was stored with. -/
structure AgentOccupant where
  task : String
  place : Int64
  agent : String
  claimAgent : String
  deriving DecidableEq, Repr, Inhabited

structure AgentWaiter where
  generation : Int64
  task : String
  place : Int64
  role : String
  claim : String
  agent : String
  claimAgent : String
  since : Core.Time
  episode : Core.EffectID
  start : Owe
  deriving DecidableEq, Repr, Inhabited

structure AgentWaitIdentity where
  generation : Int64
  since : Core.Time
  agent : String
  claimAgent : String
  deriving DecidableEq, Repr, Inhabited

/-- `workflow.OpenRun` (`settle.go`). -/
structure OpenRun where
  generation : Int64
  task : String
  place : Int64
  role : String
  claim : String
  entry : Int64
  retroOpen : Bool
  deriving DecidableEq, Repr, Inhabited

structure RoleEntry where
  role : String
  entry : Int64
  deriving DecidableEq, Repr, Inhabited

/-- The record's open run that fences an architect's move back. -/
structure StepEntry where
  task : String
  kind : String
  place : Int64
  starts : Int64
  deriving DecidableEq, Repr, Inhabited

/-- A lost worker point that the core records against a run. -/
structure LostWorker where
  claim : String
  task : String
  place : Int64
  entry : Int64
  «at» : Core.Time
  n : Int64
  deriving DecidableEq, Repr, Inhabited

structure State where
  issue : String
  tree : String
  generation : Int64
  owner : String
  lingers : Bool
  mergerOwed : Bool
  receipts : List MergerReceipt
  attests : Bool
  evidence : List Attestation
  told : List Told
  pullRequest : PullRequest
  implementer : String
  movedAt : Core.Time
  tasks : List Task
  runs : List Run
  rows : List Row
  applied : List Applied
  owed : List Owed
  lastEffect : Core.EffectID
  planRoles : List String
  outOfWorkflow : Bool
  ownArchitect : String
  childrenWait : ChildrenWait
  childrenWaitedAt : Core.Time
  /-- The selected stored plan has source `owner`. Unset when there is no plan or the source is `default`. -/
  explicitPlan : Bool := false
  openChildren : List OpenChild
  beneath : List String
  linked : List PullRequest
  closeHeld : Bool
  entries : List RoleEntry
  agentWaiters : List AgentWaiter := []
  runningAgentsKnown : Bool := false
  runningAgents : List AgentOccupant := []
  openRuns : List OpenRun := []
  mergeCannotLand : Bool := false
  openStep : StepEntry := default
  lostWorkers : List LostWorker := []
  /-- The issue's root waits on a person before its first step (`record.Issue.Awaiting` set), an own state of the
  issue no task row holds, which the issue's standing reads (the engine's `derivedStanding`, `scope.go:1179-1196`). -/
  awaitingPerson : Bool := false
  /-- The issue's own state (`record.Issue.OwnState`: "", "verifying" or "done"), which the issue's standing reads over
  its tasks' (`derivedStanding`). -/
  ownState : String := ""
  deriving DecidableEq, Repr, Inhabited

/-- `workflow.EventKind`. The restart (`EventRestart`, `NewRestart`) is gone: the core had no case for it, and #10082
deletes the boot's replay of it into every subject the runner holds (`restartCore`,
`internal/daemon/workflow_boot.go:292-311` at 0d2156a2; LEGION, 2026-12-18 23:32Z). -/
abbrev EventKind := String

def EventReport : EventKind := "report"
def EventDelivered : EventKind := "delivered"
def EventWorkPoint : EventKind := "work_point"
def EventAgentAvailable : EventKind := "agent_available"
def EventSettle : EventKind := "settle"
def EventAwaitAgent : EventKind := "await_agent"
def EventSettleStart : EventKind := "settle_start"
def EventBackward : EventKind := "backward"
def EventRetry : EventKind := "retry"
def EventWorkerLost : EventKind := "worker_lost"
/-- The owner's sign-off of the task the call names, "" for none (INFRA-6532 S4, the engine's `signOff`). -/
def EventSignOff : EventKind := "sign_off"

/-- `workflow.StartPlace`: the task and place a start runs again, and, where the start runs a run's own entry once
more (the engine's `startAgainAt`, a relaunch on another role profile, the rule LEGION accepted at 2026-12-17T02:45Z),
`entry` and `role`, that run's entry and role; `entry` 0 and `role` "" for a start of an entry no run of the place
holds. -/
structure StartPlace where
  task : String
  place : Int64
  entry : Int64 := 0
  role : String := ""
  deriving DecidableEq, Repr, Inhabited

/-- `workflow.AttestationRead` (`attest.go`). -/
structure AttestationRead where
  task : String
  position : Int64
  entry : Int64
  attempt : Int64
  head : String
  inputs : List Input
  deriving DecidableEq, Repr, Inhabited

/-- `workflow.Report` (`core/workflow/types.go:361-388` at 1b239bf6) but its `Write`: no rule of the core reads it. Go
sets it in the runner alone (`corerun/workflowcore/report.go:23`: `WriteWritten` where the fact carries a handoff record,
else `WriteNone`, `types.go:354-358`), and the core's step reads none of it since the refusals of `key_reused` and
`failed` went (LEGION, 2026-12-18 23:12Z, INFRA-6532 (b)), so the copy holds no field for it (Review10082Quality's N2,
LEGION 2026-12-19 06:22Z). -/
structure Report where
  key : String
  claim : String
  role : String
  task : String
  generation : Int64
  serving : Int64
  claimHolds : String
  entry : Int64
  commit : String
  verdict : String
  summary : String
  returnTo : Int64
  failedTasks : List String
  body : String
  record : String
  version : Int64
  session : String
  gitHubUnread : Bool
  rating : Int64
  reason : String
  mustRate : Bool
  ownClaim : Bool
  read : AttestationRead
  deriving DecidableEq, Repr, Inhabited

/-- `workflow.WorkPoint`: the obligation, opened by this core, whose work point the composed step
reached. -/
structure WorkPoint where
  kind : String
  subject : String
  episode : Int64
  deriving DecidableEq, Repr, Inhabited

structure PullRequestEvent where
  task : String
  pullRequest : PullRequest
  own : Bool
  tells : Bool
  deriving DecidableEq, Repr, Inhabited

structure Backward where
  task : String
  role : String
  to : Phase
  returnTo : Int64
  reason : String
  by_ : String
  entry : Int64
  generation : Int64
  run : StepEntry
  deriving DecidableEq, Repr, Inhabited

structure Retry where
  task : String
  role : String
  claim : String
  fresh : Bool
  reason : String
  generation : Int64
  place : Int64
  entry : Int64
  deriving DecidableEq, Repr, Inhabited

structure WorkerLost where
  claim : String
  role : String
  limit : Int64
  deriving DecidableEq, Repr, Inhabited

structure Event where
  kind : EventKind
  «at» : Core.Time
  report : Report
  effect : Core.EffectID
  point : WorkPoint
  pullRequest : PullRequestEvent
  agentGeneration : Int64 := 0
  agentStart : Owe := default
  starting : StartPlace := default
  backward : Backward := default
  retry : Retry := default
  workerLost : WorkerLost := default
  signOffTask : String := ""
  deriving DecidableEq, Repr, Inhabited

/-- `workflow.NewReport`. -/
def NewReport (at_ : Core.Time) (r : Report) : Event :=
  { kind := EventReport, «at» := at_, report := r, effect := 0, point := default,
    pullRequest := default }

/-- `workflow.NewDelivered`. -/
def NewDelivered (at_ : Core.Time) (effect : Core.EffectID) : Event :=
  { kind := EventDelivered, «at» := at_, report := default, effect := effect, point := default,
    pullRequest := default }

/-- `workflow.NewWorkPoint`. -/
def NewWorkPoint (at_ : Core.Time) (kind subject : String) (episode : Int64) : Event :=
  { kind := EventWorkPoint, «at» := at_, report := default, effect := 0,
    point := { kind := kind, subject := subject, episode := episode }, pullRequest := default }

def EventPullRequest : EventKind := "pull_request"

/-- `workflow.NewPullRequest`. -/
def NewPullRequest (at_ : Core.Time) (p : PullRequestEvent) : Event :=
  { kind := EventPullRequest, «at» := at_, report := default, effect := 0, point := default,
    pullRequest := p }

def NewAgentAvailable (at_ : Core.Time) (generation : Int64) : Event :=
  { kind := EventAgentAvailable, «at» := at_, report := default, effect := 0, point := default,
    pullRequest := default, agentGeneration := generation }

/-- `workflow.NewSettle`. -/
def NewSettle (at_ : Core.Time) : Event :=
  { kind := EventSettle, «at» := at_, report := default, effect := 0, point := default,
    pullRequest := default }

/-- `workflow.NewAwaitAgent`. -/
def NewAwaitAgent (at_ : Core.Time) (start : Owe) : Event :=
  { kind := EventAwaitAgent, «at» := at_, report := default, effect := 0, point := default,
    pullRequest := default, agentStart := start }

/-- `workflow.NewSettleStart`. -/
def NewSettleStart (at_ : Core.Time) (task : String) (place : Int64) : Event :=
  { kind := EventSettleStart, «at» := at_, report := default, effect := 0, point := default,
    pullRequest := default, starting := { task, place } }

/-- `workflow.NewSettleStartAgain`: the settle before a start that runs `entry` again at `place`, in `role`. -/
def NewSettleStartAgain (at_ : Core.Time) (task : String) (place entry : Int64) (role : String) : Event :=
  { kind := EventSettleStart, «at» := at_, report := default, effect := 0, point := default,
    pullRequest := default, starting := { task, place, entry, role } }

def NewBackward (at_ : Core.Time) (b : Backward) : Event :=
  { (default : Event) with kind := EventBackward, «at» := at_, backward := b }

def NewRetry (at_ : Core.Time) (r : Retry) : Event :=
  { (default : Event) with kind := EventRetry, «at» := at_, retry := r }

def NewWorkerLost (at_ : Core.Time) (w : WorkerLost) : Event :=
  { (default : Event) with kind := EventWorkerLost, «at» := at_, workerLost := w }

/-- `workflow.NewSignOff`: the owner's sign-off of `task`, "" where the call names none. -/
def NewSignOff (at_ : Core.Time) (task : String) : Event :=
  { kind := EventSignOff, «at» := at_, report := default, effect := 0, point := default,
    pullRequest := default, signOffTask := task }

/-- `workflow.EffectKind`. -/
abbrev EffectKind := String

def EffectOweTask : EffectKind := "owe_task"
def EffectOweEntry : EffectKind := "owe_entry"
def EffectNotice : EffectKind := "notice"
def EffectRefuse : EffectKind := "refuse"
def EffectOpen : EffectKind := "open"
def EffectClose : EffectKind := "close"
def EffectMoot : EffectKind := "moot"
def EffectEndStep : EffectKind := "end_step"
def EffectReportStep : EffectKind := "report_step"
def EffectRateRetro : EffectKind := "rate_retro"
def EffectPost : EffectKind := "post"
def EffectCarryDefects : EffectKind := "carry_defects"
def EffectRoleMessage : EffectKind := "role_message"
def EffectJudgeClose : EffectKind := "judge_close"
def EffectReadMergeState : EffectKind := "read_merge_state"
def EffectTakeMerge : EffectKind := "take_merge"
def EffectTellCloseHolds : EffectKind := "tell_close_holds"
def EffectAwaitAgent : EffectKind := "await_agent"
/-- LEGION's progress decision of 2026-12-17 23:07Z (INFRA-3570): a reviewer's completion whose review round answers
nothing, its task running at its review and owed to no one; the composed route opens an obligation to tell the reviewer,
the architect told at its deadline. -/
def EffectRound : EffectKind := "round"

structure PullRequestKey where
  repo : String
  number : Int64
  deriving DecidableEq, Repr, Inhabited


def NoticePhaseFinished : String := "phase-finished"
def NoticePullRequestMissing : String := "pull-request-missing"
def NoticeReviewStuck : String := "review-stuck"

structure Notice where
  to : String
  kind : String
  task : String
  place : Int64
  why : String
  role : String
  phase : Phase
  summary : String
  verdict : String
  topic : String
  deriving DecidableEq, Repr, Inhabited

structure Refusal where
  status : Int64
  code : String
  words : String
  unspent : Bool := false
  deriving DecidableEq, Repr, Inhabited

def ResultPassed : String := "passed"
def ResultFailed : String := "failed"
def ResultStopped : String := "stopped"

structure StepRecord where
  task : String
  place : Int64
  role : String
  claim : String
  entry : Int64
  result : String
  returnedTo : Int64
  record : String
  commit : String
  rating : Int64
  reason : String
  generation : Int64 := 0
  deriving DecidableEq, Repr, Inhabited

/-- `workflow.Tell` (`attest.go`). -/
structure Tell where
  claim : String
  role : String
  task : String
  why : String
  deriving DecidableEq, Repr, Inhabited

/-- `workflow.LateReview` (`attest.go`). -/
structure LateReview where
  claim : String
  role : String
  task : String
  reviewed : String
  report : Handoff
  reviewHead : String
  reviewBody : String
  deriving DecidableEq, Repr, Inhabited

/-- `workflow.ReadInputs` (`attest.go`). -/
structure ReadInputs where
  task : String
  attempt : Int64
  position : Int64
  entry : Int64
  deriving DecidableEq, Repr, Inhabited

/-- `workflow.Join` (`attest.go`). -/
structure Join where
  task : String
  attempt : Int64
  role : String
  place : Int64
  phase : Phase
  «from» : Phase
  reason : String
  carried : Bool := false
  deriving DecidableEq, Repr, Inhabited

/-- `workflow.Message` (`review.go`). -/
structure Message where
  to : String
  role : String
  body : String
  deriving DecidableEq, Repr, Inhabited

structure Effect where
  id : Core.EffectID
  kind : EffectKind
  owe : Owe
  notice : Notice
  refuse : Refusal
  «open» : Core.Open
  close : Core.Close
  moot : Core.Moot
  step : StepRecord
  read : PullRequestKey
  merge : PullRequestKey
  tell : Tell
  late : LateReview
  inputs : ReadInputs
  join : Join
  agentWait : AgentWaitIdentity := default
  message : Message
  deriving DecidableEq, Repr, Inhabited

def ObligationStep : String := "step"
/-- Go no longer has `ObligationNotice`: the workflow core lost it with NoStop (`cc1283c4`), and `core/daemon` with
LEGION's no-stop daemon side (`7f107042`). The copy keeps the word only for `C5.lean:510` (`MootOK.not_notice`). -/
def ObligationNotice : String := "notice"

end Workflow
