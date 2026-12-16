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
def TaskHeld : TaskState := "held"
/-- `workflow.TaskCancelled` (design row 1 of INFRA-3570, R16's cancellation): the task ended with no
merge and no pass; the runner keeps its pushed head under an archival tag with the reason. -/
def TaskCancelled : TaskState := "cancelled"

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
  deriving DecidableEq, Repr, Inhabited

/-- `workflow.ChildrenWait` (`tree.go`). -/
structure ChildrenWait where
  owner : String
  start : Phase
  reason : String
  since : Core.Time
  children : List String
  /-- The start it holds begins a new session (design row 4): the runner starts it fresh once the children
  close. -/
  fresh : Bool := false
  deriving DecidableEq, Repr, Inhabited

/-- `workflow.OpenChild` (`tree.go`). -/
structure OpenChild where
  key : String
  status : String
  cycle : String
  deriving DecidableEq, Repr, Inhabited

/-- `workflow.RestingRoot` (`tree.go`). -/
structure RestingRoot where
  key : String
  steps : List String
  phase : Phase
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
  deriving DecidableEq, Repr, Inhabited

/-- `workflow.HeadReturn` (design row 1 of INFRA-3570; LEGION, 00:01Z): the head of the task's last
`head_failed` return and the failing checks that return has carried so far. The runner clears it when the
task's pull request's head moves; the core reads it only at a `head_failed` whose head is the task's own
(its stale guard), so a moved head never matches it either way. -/
structure HeadReturn where
  head : String := ""
  failing : List String := []
  deriving DecidableEq, Repr, Inhabited

structure Task where
  id : String
  line : List LineStep
  «at» : Int64
  state : TaskState
  pass : Int64
  ownersRetro : Bool
  retroHeldTold : List String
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
  rounds : Int64
  conflictRounds : Int64
  capTold : Int64
  agentHeldByChildren : Bool := false
  /-- The runs again of the step at `«at»` in a row (design row 4 of INFRA-3570); 0 once the task leaves
  that place. -/
  reruns : Int64 := 0
  /-- The task's last `head_failed` return (LEGION, 00:01Z): a later `head_failed` at that head makes no
  second return and counts no round. -/
  lastReturn : HeadReturn := {}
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
  deriving DecidableEq, Repr, Inhabited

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
  /-- The start begins a new session of its claim (design row 4: a step that ran again `rerunFreshAfter`
  times in a row). -/
  fresh : Bool := false
  deriving DecidableEq, Repr, Inhabited

structure AgentOccupant where
  task : String
  agent : String
  claimAgent : String
  childrenHeld : Bool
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
  childrenHeld : Bool
  start : Owe
  deriving DecidableEq, Repr, Inhabited

structure AgentWaitIdentity where
  generation : Int64
  since : Core.Time
  agent : String
  claimAgent : String
  deriving DecidableEq, Repr, Inhabited

/-- `workflow.Defect` (`types.go`): the `task` and `place` of the failed step, and `why`, the defect's
text. -/
structure Defect where
  task : String
  place : Int64
  why : String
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
  openChildren : List OpenChild
  beneath : List String
  resting : List RestingRoot
  roundCap : Int64
  linked : List PullRequest
  closeHeld : Bool
  entries : List RoleEntry
  agentWaiters : List AgentWaiter := []
  runningAgentsKnown : Bool := false
  runningAgents : List AgentOccupant := []
  openRuns : List OpenRun := []
  treeWaits : Bool := false
  mergeCannotLand : Bool := false
  /-- The deployment's `rerun_fresh_after` (design row 4): a step that runs again this many times in a row
  starts a fresh agent; twice this many tells the controller. 0 never. -/
  rerunFreshAfter : Int64 := 0
  /-- The defects recorded whose next change has not started (LEGION, 22:33Z): a failure that would record
  one of them again records nothing new. -/
  openDefects : List Defect := []
  deriving DecidableEq, Repr, Inhabited

/-- `workflow.EventKind`. -/
abbrev EventKind := String

def EventReport : EventKind := "report"
def EventDelivered : EventKind := "delivered"
def EventWorkPoint : EventKind := "work_point"
def EventRestart : EventKind := "restart"
def EventAgentAvailable : EventKind := "agent_available"
def EventAgentWaitsWithdrawn : EventKind := "agent_waits_withdrawn"
def EventSettle : EventKind := "settle"
def EventAwaitAgent : EventKind := "await_agent"
def EventSettleStart : EventKind := "settle_start"

/-- `workflow.StartPlace`: the task and place a start runs again. -/
structure StartPlace where
  task : String
  place : Int64
  deriving DecidableEq, Repr, Inhabited

/-- `workflow.Write`. -/
abbrev Write := String

def WriteNone : Write := ""
def WriteWritten : Write := "written"
def WriteKeyReused : Write := "key_reused"
def WriteFailed : Write := "failed"

/-- `workflow.AttestationRead` (`attest.go`). -/
structure AttestationRead where
  task : String
  position : Int64
  entry : Int64
  attempt : Int64
  head : String
  inputs : List Input
  deriving DecidableEq, Repr, Inhabited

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
  write : Write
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
/-- `workflow.HeadFailed` (design row 1 of INFRA-3570): a check of CI (`kind` "ci") or the merge
(`kind` "merge") failed at `head`, the head of `task`'s own pull request. `failing` and `cancelled` are
the check names the record reads once the settlement applies (LEGION, 22:53Z; the lists `wake.go` takes
from `settled.Failing` and `settled.Cancelled`), so the one start the core owes carries them (R7a). -/
structure HeadFailed where
  task : String
  head : String
  kind : String
  failing : List String := []
  cancelled : List String := []
  deriving DecidableEq, Repr, Inhabited

structure Event where
  kind : EventKind
  «at» : Core.Time
  report : Report
  effect : Core.EffectID
  point : WorkPoint
  pullRequest : PullRequestEvent
  agentGeneration : Int64 := 0
  agentWithdrawal : Core.Withdrawal := ""
  agentStart : Owe := default
  starting : StartPlace := default
  headFailed : HeadFailed := default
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

/-- `workflow.NewRestart`. -/
def NewRestart (at_ : Core.Time) : Event :=
  { kind := EventRestart, «at» := at_, report := default, effect := 0, point := default,
    pullRequest := default }

def EventPullRequest : EventKind := "pull_request"

/-- `workflow.NewPullRequest`. -/
def NewPullRequest (at_ : Core.Time) (p : PullRequestEvent) : Event :=
  { kind := EventPullRequest, «at» := at_, report := default, effect := 0, point := default,
    pullRequest := p }

def NewAgentAvailable (at_ : Core.Time) (generation : Int64) : Event :=
  { kind := EventAgentAvailable, «at» := at_, report := default, effect := 0, point := default,
    pullRequest := default, agentGeneration := generation }

def NewAgentWaitsWithdrawn (at_ : Core.Time) (generation : Int64) (by_ : Core.Withdrawal) : Event :=
  { kind := EventAgentWaitsWithdrawn, «at» := at_, report := default, effect := 0, point := default,
    pullRequest := default, agentGeneration := generation, agentWithdrawal := by_ }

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

def EventHeadFailed : EventKind := "head_failed"
def HeadFailedCI : String := "ci"
def HeadFailedMerge : String := "merge"

/-- `workflow.NewHeadFailed`. -/
def NewHeadFailed (at_ : Core.Time) (failed : HeadFailed) : Event :=
  { kind := EventHeadFailed, «at» := at_, report := default, effect := 0, point := default,
    pullRequest := default, headFailed := failed }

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
def EffectRoleMessage : EffectKind := "role_message"
def EffectJudgeClose : EffectKind := "judge_close"
def EffectReadMergeState : EffectKind := "read_merge_state"
def EffectTakeMerge : EffectKind := "take_merge"
/-- Go's `EffectRecordDefect` (`types.go`): the runner records `Defect` as a defect of the issue (R22),
for the failure of a step of a task that implements nothing, where no return can take the work back. -/
def EffectRecordDefect : EffectKind := "record_defect"
/-- Go's `EffectCancelTask` (design row 1 of INFRA-3570): the runner cancels `Defect.Task` as R16's
cancellation does, its pushed head kept under an archival tag, with `Defect.Why` as the reason. -/
def EffectCancelTask : EffectKind := "cancel_task"
def EffectTellCloseHolds : EffectKind := "tell_close_holds"
def EffectAwaitAgent : EffectKind := "await_agent"

structure PullRequestKey where
  repo : String
  number : Int64
  deriving DecidableEq, Repr, Inhabited


def NoticePhaseFinished : String := "phase-finished"
def NoticePullRequestMissing : String := "pull-request-missing"
def NoticeReviewStuck : String := "review-stuck"
def NoticePullRequestBlocked : String := "pr-blocked"
/-- Design row 4: a step ran again `rerunFreshAfter` times in a row and starts a fresh agent. -/
def NoticeRerunFresh : String := "rerun-fresh"
/-- Design row 4: the controller is told of a step that keeps running again; the runner routes a notice
of this kind, addressed to no one, to the project's controller. -/
def NoticeRerunController : String := "rerun-controller"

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
  defect : Defect := default
  deriving DecidableEq, Repr, Inhabited

def ObligationStep : String := "step"
/-- Go no longer has `ObligationNotice`: the workflow core lost it with NoStop (`cc1283c4`), and `core/daemon` with
LEGION's no-stop daemon side (`7f107042`). The copy keeps the word only for `C5.lean:510` (`MootOK.not_notice`). -/
def ObligationNotice : String := "notice"

end Workflow
