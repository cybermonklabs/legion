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
  /-- The step record ID of the run that supplied this evidence. -/
  stepID : String := ""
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

/-- A yes approval records the reviewed commit even when a forward merge moves the head. -/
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
  /-- The plan's key of the step (`record.PlanStep.AgentKey`), "" for a step with no key and for a place no plan step
  works: `owner` on the owner's acceptance. A refusal's list of a task's steps writes it after the step's word, as the
  plan writes the step (`plan.Step.String`, `stepListWord`). -/
  key : String := ""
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
  /-- The task, held for its children before its retro, was held by a move back out of merging: the hold sets it from
  its move's `movedBack` (`holdsStart`), each later tell of the same hold reads it (`retroHeldWords`), and the release
  clears it. The engine keeps it as its mark `retro-held-moved-back` of the run (`workflow/retro_hold.go:100-124`). -/
  retroHeldMovedBack : Bool := false
  /-- The task's work is on main without its own pull request: its last passed head is an ancestor of the head of the
  issue's base branch, from the ancestry read the engine makes, so a task whose work is already on main does not
  return: it merged by itself, or a person merged it outside Legion's
  merge. The one fact `onMain` reads beside the task's own pull request. -/
  passedHeadOnMain : Bool := false
  /-- S3: the places of the task's steps whose pass went stale with its approval, in line order, each to run again in
  place while the task stands at its merge (INFRA-3570 R13; R24: "in order, so that no step starts before the steps
  before it passed again"; LEGION's Q2, Q3, Q9 and points 1-4 of 2026-12-17 23:31Z). The first runs. -/
  reruns : List Int64 := []
  /-- Why approval was reset, or why a replacement pull request needs its own approval. -/
  rerunWhy : String := ""
  /-- The pull request the merge is bound to, or zero if it has not been bound. -/
  mergePull : Int64 := 0
  /-- The bound pull request's head, used to tell whether a replacement carries the same code. -/
  mergePullHead : String := ""
  /-- The episode of the task's open round obligation, as the core asked it (`openRound`: the round effect's id); 0
  where none is open (INFRA-6532 spec R7, revised 2026-12-19: the round's obligation is open only while the round runs
  unanswered). -/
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
  /-- The repository and number of the task's own pull request (the record's row of it, `PullRequestRowOfTask`): the
  pull request a merge of this task takes, and whose close holds are told. The
  move into a merge decides from, and names, the moving task's own pull request, never the event's. -/
  pullRepo : String := ""
  pullNumber : Int64 := 0
  /-- The loader's answer, of the task's own pull request, to whether only merges of main lead from one head to another
  (`record.PullRequest.ForwardRead`): the answer to the read a pass of the task asked (`EffectReadForward`), `from` ""
  where none is. -/
  forward : Forward := default
  pullRequestWork : Bool := false
  deriving DecidableEq, Repr, Inhabited

/-- A linked pull request and its head in the run's launch snapshot. -/
structure PullRead where
  repo : String
  number : Int64
  head : String
  deriving DecidableEq, Repr, Inhabited

structure Run where
  task : String
  place : Int64
  role : String
  claim : String
  entry : Int64
  stepID : String := ""
  movedBack : Bool
  given : Bool
  reviewed : String
  phase : Phase
  reviewType : Bool
  beforeWait : Bool
  /-- A person's review submitted more than ten seconds before the run was raised is of an earlier run. -/
  raisedAt : Core.Time := 0
  pullRequest : Int64 := 0
  linkedPulls : List PullRead := []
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
  accepted : Int64 := 0
  /-- Go's `Fresh`: the start this owe makes retries its claim in a fresh session, as a retry a person or the
  controller asks for says. A start held for a busy agent keeps it, its release owes it so,
  and the sessions core reads it when it starts the agent. -/
  fresh : Bool := false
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

/-- `workflow.OpenRun` (`settle.go`). `retroOpen` marks a run beside the merge, which no settle ends while its task
waits at its merge: the retro's, and since S3 the run of a step whose pass went stale there and that runs again in place
(LEGION, 2026-12-17 23:31Z, point 1: "a rerun at the merge is marked beside the merge, like the retro"). The loader
sets it. -/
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

/-- `workflow.LostWorker`: a point the core keeps of a lost worker: the session of `claim` working the run of `entry`
of the step at `place` of `task` ended at `at`, the `n`th such point of that claim's run. -/
structure LostWorker where
  claim : String
  task : String
  place : Int64
  entry : Int64
  «at» : Core.Time
  n : Int64
  deriving DecidableEq, Repr, Inhabited

/-- `workflow.StepEntry`: one run of a step as the record counts it (`record.StepEntry`): its task, the kind and the
place of its place, and the count of starts of that place that began it. The zero value is no run. -/
structure StepEntry where
  task : String
  kind : String
  place : Int64
  starts : Int64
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
  /-- The issue's root waits on a person before its first step (`record.Issue.Awaiting` set), an own state of the
  issue no task row holds, which the issue's standing reads (the engine's `derivedStanding`, `scope.go:1179-1196`). -/
  awaitingPerson : Bool := false
  /-- The issue's own state (`record.Issue.OwnState`: "", "verifying" or "done"), which the issue's standing reads over
  its tasks' (`derivedStanding`). -/
  ownState : String := ""
  /-- Go's `OpenStep`: the open run of a step of the event's task (`record.Store.OpenStep`), which the architect's
  move back is fenced on. -/
  openStep : StepEntry := default
  /-- Go's `LostWorkers`: the points the core keeps of the lost workers of the issue's generation (`workerLostJudge`),
  in the order the core kept them. -/
  lostWorkers : List LostWorker := []
  /-- The reporting run loaded to identify its step, not a replacement for a standing run in `runs`. -/
  attestationRun : Run := default
  deriving DecidableEq, Repr, Inhabited

/-- `workflow.EventKind`. The restart (`EventRestart`, `NewRestart`) is gone: the core has no case for it, and the
daemon replays no such event into the subjects the runner holds. -/
abbrev EventKind := String

def EventReport : EventKind := "report"
def EventDelivered : EventKind := "delivered"
def EventWorkPoint : EventKind := "work_point"
def EventAgentAvailable : EventKind := "agent_available"
def EventSettle : EventKind := "settle"
def EventAwaitAgent : EventKind := "await_agent"
def EventSettleStart : EventKind := "settle_start"
/-- The owner's sign-off of the task the call names, "" for none (INFRA-6532 S4, the engine's `signOff`). -/
def EventSignOff : EventKind := "sign_off"
def EventBackward : EventKind := "backward"
def EventRetry : EventKind := "retry"
def EventWorkerLost : EventKind := "worker_lost"

/-- `workflow.StartPlace`: the task and place a start runs again, and, where the start runs a run's own entry once
more (the engine's `startAgainAt`, a relaunch on another role profile),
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
`failed` went, so the copy holds no field for it. -/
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

/-- `workflow.Backward`: a move back (`request_backward_move`) of `task`, asked by the worker of its step in `role`,
or by the issue's architect from accepting, to the phase `to` (`returnTo`, the place of the step it names, 0 for
none), with its reason. `by_` is the claim that asked it; `entry` the entry a phase worker's claim serves (Go's
`PhaseEntry`); `generation` and `run` the generation and the run of accepting the architect's route read. -/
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

/-- `workflow.Retry`: a retry of the worker of `role`'s step (`legion claims retry`, the controller's and the agent
door's retry), of `task` where it names one, by `claim` where it names one, `fresh` where it asks for a fresh session,
with its reason. The one restart of a step. -/
structure Retry where
  task : String
  role : String
  claim : String
  fresh : Bool
  reason : String
  deriving DecidableEq, Repr, Inhabited

/-- `workflow.WorkerLost`: the session of `claim`, working `role`, ended with no running session (a failed claim, and
later the sessions core's failed to start): a request between cores, no hold. -/
structure WorkerLost where
  claim : String
  role : String
  /-- Go's `Limit`: the deployment's launch_failure_limit, the number of such ends of one run of a step, whenever each
  fell, after which the core owes its entry no more (`workerLostJudge`); 0 bounds nothing. -/
  limit : Int64 := 0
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
  signOffTask : String := ""
  backward : Backward := default
  retry : Retry := default
  workerLost : WorkerLost := default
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

/-- `workflow.NewSignOff`: the owner's sign-off of `task`, "" where the call names none. -/
def NewSignOff (at_ : Core.Time) (task : String) : Event :=
  { kind := EventSignOff, «at» := at_, report := default, effect := 0, point := default,
    pullRequest := default, signOffTask := task }

/-- `workflow.NewBackward`. -/
def NewBackward (at_ : Core.Time) (b : Backward) : Event :=
  { kind := EventBackward, «at» := at_, report := default, effect := 0, point := default,
    pullRequest := default, backward := b }

/-- `workflow.NewRetry`. -/
def NewRetry (at_ : Core.Time) (r : Retry) : Event :=
  { kind := EventRetry, «at» := at_, report := default, effect := 0, point := default,
    pullRequest := default, retry := r }

/-- `workflow.NewWorkerLost`. -/
def NewWorkerLost (at_ : Core.Time) (w : WorkerLost) : Event :=
  { kind := EventWorkerLost, «at» := at_, report := default, effect := 0, point := default,
    pullRequest := default, workerLost := w }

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
def EffectCarryDefects : EffectKind := "carry_defects"
def EffectBindApproval : EffectKind := "bind_approval"
/-- The legacy round effect is used only by plants of the composed route. -/
def EffectRound : EffectKind := "round"

structure PullRequestKey where
  repo : String
  number : Int64
  deriving DecidableEq, Repr, Inhabited


def NoticePhaseFinished : String := "phase-finished"
def NoticePullRequestMissing : String := "pull-request-missing"
def NoticeReviewStuck : String := "review-stuck"
/-- Tells the architect that the core owes the entry of a step whose worker's sessions ended at least
launch_failure_limit times at that run no more (`workerLostJudge`). -/
def NoticeRestartsStopped : String := "worker-restarts-stopped"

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

/-- A refused event's answer: its HTTP status, code and words. -/
structure Refusal where
  status : Int64
  code : String
  words : String
  /-- Go's `Unspent`: the request's fact stays unspent, so the same request is judged again: a move back's fences
  against a record that moved since its requester read it (its generation, its run of accepting) and a phase worker's
  claim that does not work the step. -/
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
/-- The pull request and review entry that let a task move on. -/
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
  bind : ApprovalBinding := default
  forward : ReadForward := default
  deriving DecidableEq, Repr, Inhabited

def ObligationStep : String := "step"
def ObligationRound : String := "round"
/-- Go no longer has `ObligationNotice`: the workflow core lost it with NoStop, and `core/daemon` with the no-stop
daemon side. The copy keeps the word only for `C5.lean:510` (`MootOK.not_notice`). -/
def ObligationNotice : String := "notice"

end Workflow
