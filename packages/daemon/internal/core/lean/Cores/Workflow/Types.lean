import Cores.Core

/-!
# `Workflow` types: the exact copy of `internal/core/workflow/types.go`

Each Go struct is a structure with its fields in the same order, each `int64` an `Int64`, each
string type a `String` abbreviation, and each slice a `List` in the order the Go keeps it. A field
whose Go name is a Lean keyword takes guillemets (`«at»`, `«open»`, `«from»`). The structs
`types.go`'s fields name from `attest.go`, `merger.go` and `review.go` are here too, each before the first structure
that holds it; the constants of those files are not.

LEGION's decision of 2026-12-17 22:45Z (INFRA-6532, model first; INFRA-3570 R29, R37, R41, R42) removes the seven
obsolete holds, so the copy has no lingering tree (`lingers`, `mergeCannotLand`), no retro or merge held for children
(`retroHeldTold`, `beneath`, the state `held_for_children`), no resting roots (`resting`), no start held while Dispatch
shows an open child (`childrenWait`, `childrenWaitedAt`, `openChildren`, `Run.beforeWait`, the state
`awaiting_children`), no agent held by children (`agentHeldByChildren`, `childrenHeld`), no wait for the tree's promotion
(`treeWaits`), and no `held` task state. `NoObsoleteHold.lean` states the guarantee.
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
/-- The state the loader gives a stopped task (`corerun/workflowcore/line.go`, `line.state` at `23c0f740`: the record's
`TaskStopped`, and its `TaskHeld` whose reason is not `HoldForChildren`). LEGION's decision of 2026-12-18 15:01Z keeps
it for the owner's stop (`StopOwner`) and the lost role's or model's stop (`StopLostRole`), and no other cause; the
core writes it nowhere (`DoneOnly.step_keeps_held`). The state goes with its two causes when agents (B) turns stopped
issues into backlog and agents (A) gives R42's "failed to start" its own claim state. -/
def TaskHeld : TaskState := "held"

/-- Why a stopped task is held, the loader's reading of the stop (`line.state`, `23c0f740`). -/
abbrev StopCause := String

/-- The owner stopped the task (`workflow/plan_stop.go`, `taskStopped`); it stays stopped until agents (B). -/
def StopOwner : StopCause := "owner"
/-- The task's role or model is gone, so no agent may start its step (`workflow/engine_phase_start.go`,
`stopLostRole` and `keepLostStop`); it stays until agents (A) adds R42's "failed to start" claim state. -/
def StopLostRole : StopCause := "lost_role"
/-- A step failed with no implementation step before it to take its work back (`workflow/plan_stop.go:225`,
`stopUnreturned`). R7 (spec line 72) refuses it: that step runs again itself, as one return, which the copy does
(`returnPlace`, `Witnesses/NoFailedInputs`). No state the loader's contract allows carries this cause;
`Faults/StopUnreturned.lean` plants it. -/
def StopUnreturned : StopCause := "unreturned"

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
  /-- Why the task is held, where it is (`TaskHeld`): the owner's stop or the lost role's, never another cause
  (`HoldContract.stopped`). Empty for every other state. -/
  stopCause : StopCause := ""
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

structure State where
  issue : String
  tree : String
  generation : Int64
  owner : String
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
  linked : List PullRequest
  closeHeld : Bool
  entries : List RoleEntry
  agentWaiters : List AgentWaiter := []
  runningAgentsKnown : Bool := false
  runningAgents : List AgentOccupant := []
  openRuns : List OpenRun := []
  deriving DecidableEq, Repr, Inhabited

/-- `workflow.EventKind`. -/
abbrev EventKind := String

def EventReport : EventKind := "report"
def EventDelivered : EventKind := "delivered"
def EventWorkPoint : EventKind := "work_point"
def EventRestart : EventKind := "restart"
def EventAgentAvailable : EventKind := "agent_available"
def EventSettle : EventKind := "settle"
def EventAwaitAgent : EventKind := "await_agent"
def EventSettleStart : EventKind := "settle_start"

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
