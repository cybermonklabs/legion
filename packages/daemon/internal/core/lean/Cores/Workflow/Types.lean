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

/-- `workflow.ReviewDecision` (`review.go`). The fields after `told` are S3's (INFRA-6532): the core writes a decision
from the review event that gave it (LEGION's Q5, dispatch://INFRA-3570/comment/c09f8419-5c62-4204-981c-4a1ccdb21606),
so it names that review (`review`), the entry of the review run it was given in (`entry`) and the base it was given on
(`base`). `stuck` is the told mark of every stuck cause but the merge state's, one `<cause>@<head>` word each (N2,
INFRA-3570 spec v109, R27: "Legion tells the owner once for each head and cause"). -/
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
  review : Int64 := 0
  entry : Int64 := 0
  base : String := ""
  stuck : List String := []
  deriving DecidableEq, Repr, Inhabited

/-- `workflow.Approval` (Go `core/workflow/review.go:38-43` at c2101c3a): whether the task's own pull request is
approved, and the commit the review approved (`head`). A review that approves the head of the task's pull request sets
`yes` and `head` to that head (`startApproval`); a forward merge leaves `head` unchanged; each reset event (`resetBy`)
clears both fields (`Approval{}`). The merger reads it when it merges a head. -/
structure Approval where
  yes : Bool
  head : String := ""
  deriving DecidableEq, Repr, Inhabited

/-- `workflow.PullRequest`. The fields after `decision` are S3's: the base branch (A5(b)), the newest deciding review
the round consumed, by GitHub's order (`seenAt`, then `seenId`; INFRA-3570 spec v109, R27: "Of two reviews that decide
one run, the later one decides"), the own pull request's approval (`Approval`), and since spec v117 why the approval
last reset and the merger's mark (R13). The last, `commentReviews`, is main's (#9843), after S3's as Go's
`workflow.PullRequest` holds it. -/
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
  base : String := ""
  seenAt : Core.Time := 0
  seenId : Int64 := 0
  approval : Approval := default
  /-- Why the approval last reset (`resetBy`): told to the merger and to each stale step that runs again. -/
  resetWhy : String := ""
  /-- The merger's mark, `<status>@<head>` (A8): the merger is told once for each head and status. -/
  mergerTold : String := ""
  /-- The project's `review_on_github: comment` (Go `PullRequest.CommentReviews`, `core/workflow/types.go` at
  CoreDeletions-2's 3b21d9cd; the engine's `Config.CommentReviews`), which the loader gives every pull request: no review
  of the review App decides its round, the reviewer's own included, so the reviewer's verdict at its completion decides
  it (#9843's rule, moved from the engine's `DecidesRound` and `RefusesRound` into the core), and a round stuck on it
  names that verdict as what ends it. The codec reads it after `mergerTold`, mark `+31`, in the order of S3's Go
  `leancopy/codec.go` at 44f01db7. -/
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

/-- `workflow.Forward` (`attest.go`): Dispatch's answer to the read of whether only merges of main lead from `from` to
`to` on a task's own pull request (`record.ForwardRead`, Dispatch's `base_merges_only`): `carries` where every commit
`from..to` that main lacks is a merge commit of exactly two parents, one of them a commit of main, whatever tree it
records. `from` "" is no answer: no read, a read still pending, or one Dispatch could not read. -/
structure Forward where
  «from» : String
  to : String
  carries : Bool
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
  pullMergedIntoIssueBase : Bool := false
  agentHeldByChildren : Bool := false
  /-- The task's work is on main without its own pull request: its last passed head is an ancestor of the head of the
  issue's base branch, from the ancestry read the engine makes (LEGION, 2026-12-17 23:45Z and 2026-12-18 00:51Z, R7:
  "a task whose work is already on main does not return: it merged by itself, or a person merged it outside Legion's
  merge"). The one fact `onMain` reads beside the task's own pull request. -/
  passedHeadOnMain : Bool := false
  /-- S3: the places of the task's steps whose pass went stale with its approval, in line order, each to run again in
  place while the task stands at its merge (INFRA-3570 R13; R24: "in order, so that no step starts before the steps
  before it passed again"; LEGION's Q2, Q3, Q9 and points 1-4 of 2026-12-17 23:31Z). The first runs. -/
  reruns : List Int64 := []
  /-- Why `reruns` are owed, which the start of each stale step is told (`rerunWords`): the reason the approval of the
  task's own pull request last reset, or that a replacement pull request holds no approval of its own (`replacedWhy`).
  It is set with `reruns` (`bindReruns`) and cleared with them (`withoutReruns`): `""` where `reruns` is empty (Go
  `Task.RerunWhy`, `core/workflow/types.go:195-199` at 08819779). -/
  rerunWhy : String := ""
  /-- The number of the task's own pull request its merge stands on, whose approval the merge reads: bound where the
  task enters its merge or its approval resets there and it is bound to none (`bindMergePull`), and moved to a
  replacement (`resetForReplacement`). 0 for none, as for a task that stood at its merge before the upgrade; the record
  clears it on each move out of the merge (`record.Store.MoveTask`, `StopTask`), and the core reads it only at the merge
  (`ReplacedAtMerge`). The loader reads the binding the core decides: while the bound pull request stands open or merged
  as the issue's own it is the task's own (`pullNumber`; the record's `mergeStandsOn`), so a task's own pull request
  that is another one replaced it (`ReplacedAtMerge`) (Go `Task.MergePull`, `core/workflow/types.go:200-208` at
  08819779). -/
  mergePull : Int64 := 0
  /-- The head of the pull request `mergePull` names, as the record holds its row (the loader's read, like `pullHead` of
  the task's own): `""` where the record holds no such row, as after a re-admission's clear deleted it. A replacement at
  that head carries the same code (`resetForReplacement`); at any other head, or with no row, nothing proves its head
  was tested (Go `Task.MergePullHead`, `core/workflow/types.go:209-213` at 08819779). -/
  mergePullHead : String := ""
  /-- The episode of the task's open round obligation, the id of the `EffectOpen` of kind `round` the core emitted
  (`openRound`, Go `core/workflow/review.go:546-549` at c2101c3a); 0 where none is open (INFRA-6532 spec R7, revised
  2026-12-19: the round's obligation is open only while the round runs unanswered). -/
  round : Int64 := 0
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
  /-- The repository and number of the task's own pull request, as the record reads it (the record's row of it,
  `PullRequestRowOfTask`): at a merge bound to a pull request (`mergePull`) the bound one while it stands open or merged
  as the issue's own (the record's `mergeStandsOn`), else the one the record ranks first. It is the merge its move into
  merging and the last pass of its stale steps take (`takeMerge`) and the one whose close's holds that move tells
  (`EffectTellCloseHolds`; Go `Task.PullRepo`, `PullNumber`, `core/workflow/types.go:233-239` at 08819779). LEGION's
  decision of 2026-12-18 01:51Z: the move into a merge decides from, and names, the moving task's own pull request,
  never the event's. -/
  pullRepo : String := ""
  pullNumber : Int64 := 0
  /-- The loader's answer, of the task's own pull request, to whether only merges of main lead from one head to another
  (`record.PullRequest.ForwardRead`): the answer to the read a pass of the task asked (`EffectReadForward`), `from` ""
  where none is. -/
  forward : Forward := default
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
  /-- S3: when the run's entry was raised, runner time; 0 where the record holds none. A person's review submitted
  more than ten seconds before it is of an earlier run (INFRA-3570 spec v109, R27, "A review of an earlier run"). -/
  raisedAt : Core.Time := 0
  /-- The number of the pull request the run names, or zero when it names no pull request (Go
  `core/workflow/types.go:249-250` at c2101c3a; the loader's `runOf`, `corerun/workflowcore/load.go` at c2101c3a, loads
  it from the recorded run). -/
  pullRequest : Int64 := 0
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
  /-- The handoff record that holds the report: the reporting row's `record` (Go `Handoff.Record`). -/
  record : String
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
  /-- Where the settle returns a task whose pass at `head` went stale: the head its own pull request moved to by a
  commit that is no merge of main (`movedFrom`). -/
  moved : String := ""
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

/-- `workflow.OpenRun` (`settle.go`). `retroOpen` marks a run beside the merge that no settle ends while its task
waits at its merge: only a retro whose generation's retro of no phase is open (Go
`corerun/workflowcore/settle_inputs.go:52-58` at c2101c3a, whose `rerunOpen` is deleted). The run of an ordinary step
that runs again in place at the merge is no longer marked: the core's `runOver` keeps it itself, under its standing and
linger checks. The loader sets it. -/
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
  linked : List PullRequest
  closeHeld : Bool
  entries : List RoleEntry
  agentWaiters : List AgentWaiter := []
  runningAgentsKnown : Bool := false
  runningAgents : List AgentOccupant := []
  openRuns : List OpenRun := []
  treeWaits : Bool := false
  mergeCannotLand : Bool := false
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

/-- `workflow.AttestationRead` (`attest.go`). `entry` is the entry of the run the completion is of, as the route read
it, not the entry the claim serves (`Report.entry`; Go cf729ac2, INFRA-9239). -/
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
  place : Int64
  deriving DecidableEq, Repr, Inhabited

/-- `workflow.WorkPoint`: the obligation, opened by this core, whose work point the composed step
reached. -/
structure WorkPoint where
  kind : String
  subject : String
  episode : Int64
  deriving DecidableEq, Repr, Inhabited

/-- `workflow.Review` (S3): one review event of a pull request, as the engine decodes it and decides nothing of it
(LEGION's Q5): the pull request, GitHub's review id, its state (`approved`, `changes_requested`, `commented` or
`dismissed`), the head it was given at (the head the daemon posted it at for the review App, GitHub's `commit_id` for a
person), the base, its author, whether that author has write access, whether the review App wrote it, the claim and
entry the daemon's submission record names (none for a person's), GitHub's submission time and its body. -/
structure Review where
  repo : String
  number : Int64
  id : Int64
  state : String
  head : String
  base : String
  author : String
  canWrite : Bool
  byApp : Bool
  claim : String
  entry : Int64
  submitted : Core.Time
  body : String
  deriving DecidableEq, Repr, Inhabited

/-- `workflow.PullRequestEvent`: an opened, a reopen, a synchronize, a merge or a close of a pull request. Whether the
pull request is the task's own is the core's judgement, from `State.PullRequest` (`State.ownsPullRequest`, `Held.lean`;
Go's `State.OwnsPullRequest`). S3 widens it to "a pull request of task T changed as the round
reads it": `cause` names the fact ("" for the implementing gate's own event, as before; `review` carries `review`; any
other word is a change of the pull request the event carries, which names the notice it causes). `newWork` (INFRA-3570
spec v117, R13; the owner's answer to D7): the head the event carries holds a new commit that is no merge of main (a
rebase and a force-push with new commits are such commits); a merge commit with main among its parents is a merge of
main, extra edits included, and the engine reads which from the commits' parents, with no comparison. -/
structure PullRequestEvent where
  task : String
  pullRequest : PullRequest
  tells : Bool
  cause : String := ""
  review : Review := default
  newWork : Bool := false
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
/-- Go `EffectBindApproval` (`core/workflow/types.go:521` at c2101c3a): the move on from a review step on an approval
(`moveOnWithApproval`) names the task, the approved head, the review run's entry and the pull request it approved
(`Effect.bind`), and the runner binds the issue's slot to that approval (`corerun/workflowcore/carry.go`'s carrier). -/
def EffectBindApproval : EffectKind := "bind_approval"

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

/-- `workflow.ReadForward` (`attest.go`): the read a pass at `from` waits for, of `task`'s own pull request, which holds
`to`: whether only merges of main lead from `from` to `to` (`EffectReadForward`). -/
structure ReadForward where
  task : String
  «from» : String
  to : String
  deriving DecidableEq, Repr, Inhabited

/-- `workflow.Message` (`review.go`). -/
structure Message where
  to : String
  role : String
  body : String
  deriving DecidableEq, Repr, Inhabited

/-- `workflow.ApprovalBinding` (Go `core/workflow/types.go:578-584` at c2101c3a): the pull request and review entry
that let a task move on. -/
structure ApprovalBinding where
  task : String
  head : String
  entry : Int64
  pullRequest : Int64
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
  /-- Go `Effect.Bind` (`core/workflow/types.go:575` at c2101c3a): the approval an `EffectBindApproval` binds. -/
  bind : ApprovalBinding := default
  forward : ReadForward := default
  deriving DecidableEq, Repr, Inhabited

def ObligationStep : String := "step"
/-- Go `ObligationRound` (`core/workflow/types.go:679-680` at c2101c3a): the table kind of an unanswered review
round, which the core opens itself (`openRound`) and closes `answered` at the reviewer's accepted report (`report`).
Go's `OpenedKinds` (`types.go:682-683`) lists it beside `step` and `start`. -/
def ObligationRound : String := "round"
/-- Go no longer has `ObligationNotice`: the workflow core lost it with NoStop (`cc1283c4`), and `core/daemon` with
LEGION's no-stop daemon side (`7f107042`). The copy keeps the word only for `C5.lean:510` (`MootOK.not_notice`). -/
def ObligationNotice : String := "notice"

end Workflow
