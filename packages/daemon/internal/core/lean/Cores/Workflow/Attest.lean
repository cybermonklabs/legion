import Cores.Workflow.Stepping
import Cores.Workflow.GoText
import Cores.Workflow.Held

/-!
# `Workflow` attestation: `internal/core/workflow/attest.go` and `words_attest.go`

`returnAttested` and `settleAttestations` move tasks (they call `enter` and `moveOn`), so their
copies are in `Step.lean`.

Go walks the plan's needs, which may hold a cycle, with recursion that a list of the ids it has seen
stops, and with loops that run until a pass adds nothing. Each walk here takes as fuel a bound Go's
walk cannot pass: the count of ids it can see (each call that goes on adds one to the seen list), or
the count of tasks (each pass that goes on adds one), plus one. Out of fuel, the copy answers what Go's
next call would, which no input reaches.
-/

namespace Workflow

def VerdictRead : String := "read"

def WaitJoin : String := "join"
def WaitAgent : String := "agent"
def WaitAttestation : String := "attestation"
/-- Go's `WaitVerifying`: what a held task waits for while another task verifies, the end of that verifying, since
nothing re-attests or returns it until then (`aTaskVerifies`, `waitVerifying`): a passed task, or a running one that
waited for its attestation. -/
def WaitVerifying : String := "verifying"

def EffectTell : EffectKind := "tell"
def EffectLateReview : EffectKind := "late_review"
def EffectReadInputs : EffectKind := "read_attestations"
def EffectJoin : EffectKind := "join"
def EffectReadForward : EffectKind := "read_forward"

def ToldInputHead : String := "attestation-input-told"
/-- The kind of the told record of a review whose failure is main's (`Review.lean`, `rejectionReturnsWork`). -/
def ToldFailureOnMain : String := "attestation-failure-on-main"
/-- The kind of the told record of a linked pull request's rejection that no own decision names a task for. -/
def ToldLinkedUndecided : String := "linked-rejection-undecided"

def MergeForward.asked (m : MergeForward) : String :=
  if m.role == "" then Implementer else m.role

def implements (t : Task) : Bool :=
  t.line.any fun step => step.implements

def stepsPassed (t : Task) : Bool :=
  t.state == TaskPassed || t.state == TaskVerifying || t.state == TaskDone

def merges (t : Task) : Bool :=
  t.line.any fun step => step.phase == Merging

/-- Go's `WaitsAtMergeGate` (`workflow/attest.go:911–918`). -/
def waitsAtMergeGate (t : Task) : Bool :=
  t.wait == WaitAttestation && merges t && isStepPlace t t.«at» && !isStepPlace t (t.«at» + 1) &&
    decide (t.«at» < Int64.ofNat t.line.length)

/-- A named attestation can read an input's passed head before its merge takes it (`workflow/attest.go:189–192`). -/
def inputPassed (t : Task) : Bool :=
  stepsPassed t || (t.state == TaskRunning && waitsAtMergeGate t)

def isDone (t : Task) : Bool :=
  t.state == TaskVerifying || t.state == TaskDone

/-- Go's `aTaskVerifies`: a task of `tasks` verifies, the done task that merges while its issue's close waits. While one
does, nothing re-attests or returns an input; the next change does it (LEGION's rule). So the settle rejoins
no attester (`rejoinAttester`), its last pass returns no task (`returnLacking`), and a task either would move, passed or
running and waiting for its attestation, records the verifying it waits for (`waitVerifying`). -/
def aTaskVerifies (tasks : List Task) : Bool :=
  tasks.any fun t => t.state == TaskVerifying

/-- No task of `tasks` verifies where each of them is in another state. -/
theorem aTaskVerifies_eq_false {tasks : List Task} :
    aTaskVerifies tasks = false ↔ ∀ t ∈ tasks, t.state ≠ TaskVerifying := by
  unfold aTaskVerifies
  simp [List.any_eq_false]

/-- Go's `onMainByOwnPullRequest`: `t`'s own pull request merged to main, whoever merged it: merged (`PullState`), and
not into another issue's branch (`PullMergedIntoIssueBase`, which the engine decides when it records the merge), which
is no merge of the task's work. Since LEGION's decisions of 2026-12-17 23:45Z and 2026-12-18 00:51Z this is no longer
what "on main" means (`onMain`): a merge of the task's own pull request is one of the two ways its work reaches main. -/
def onMainByOwnPullRequest (t : Task) : Bool :=
  t.pullState == PullRequestMerged && !t.pullMergedIntoIssueBase

/-- Go's `onMain`: `t`'s work is already on main, by either way R7 names ("it merged by itself, or a person merged it
outside Legion's merge"): its own pull request merged to main (`onMainByOwnPullRequest`), or its last passed head is an
ancestor of the head of the issue's base branch (`passedHeadOnMain`, the fact the loader reads with each task from the
engine's ancestry read). LEGION's decision of 2026-12-18 00:51Z: one per-task fact in one place, read by `revocable`,
`standsOnMain`, `onMainFailure`, `ownOnMainFailure`, the merge's gate, the settle's rejoins and holds, the late review,
`returnsLacking` and `rejoinsUnread`. A squash merge leaves the passed head off main, so the merged own pull request
counts on its own. The gate reads it because `revocable` does: once a task's work is on main no failure of an attester
returns it, so holding it at its gate for an attestation that can change nothing is a wait with no effect (LEGION,
2026-12-18 03:00Z). The merge that a move takes is still the task's own (`takesMergeAtMove`). -/
def onMain (t : Task) : Bool :=
  onMainByOwnPullRequest t || t.passedHeadOnMain

/-- A task whose own pull request merged to main is on main. -/
theorem onMain_of_own {t : Task} (h : onMainByOwnPullRequest t = true) : onMain t = true := by
  unfold onMain
  rw [h]
  rfl

/-- Go's `revocable`: an input a failure sends back to its last implementation step: its steps passed (passed,
verifying or done) and its work is not on main (`onMain`, LEGION 2026-12-18 00:51Z; a merge into another issue's branch
leaves it revocable, spec v105). -/
def revocable (t : Task) : Bool :=
  inputPassed t && !onMain t

def taskOf (tasks : List Task) (id : String) : Task × Bool :=
  let (i, ok) := taskIndex tasks id
  if ok then (tasks.getD i default, true) else (default, false)

/-- Go's `visit` of `implementationInputs`, over `(seen, found)`. -/
def visitInputs (tasks : List Task) : Nat → String → List String × List String → List String × List String
  | 0, _, acc => acc
  | fuel + 1, id, (seen, found) =>
    if seen.contains id then (seen, found)
    else
      let seen := seen ++ [id]
      let (u, ok) := taskOf tasks id
      if !ok then (seen, found)
      else if implements u then (seen, found ++ [id])
      else u.needs.foldl (fun acc need => visitInputs tasks fuel need acc) (seen, found)

/-- The ids a walk of the plan's needs from `t` can see, plus one. -/
def needsFuel (tasks : List Task) (t : Task) : Nat :=
  t.needs.length + (tasks.map fun u => u.needs.length).sum + 1

def implementationInputs (tasks : List Task) (t : Task) : List String := Id.run do
  let mut acc : List String × List String := ([], [])
  for need in t.needs do
    acc := visitInputs tasks (needsFuel tasks t) need acc
  let mut inputs : List String := []
  for u in tasks do
    if acc.2.contains u.id then
      inputs := inputs ++ [u.id]
  return inputs

/-- Go's `plannedAttestedInputs` (`attest.go:421–427`): named targets in plan order, and
the task's own implementation strictly after the last implementation place. -/
def plannedAttestedInputs (tasks : List Task) (t : Task) (place : Int64) : List String :=
  let (step, ok) := stepAt t place
  let last := lastImplementation t
  if !ok || !step.attests || step.role == "acceptance" || step.owner then []
  else
    let own := if last != 0 && place > last then [t.id] else []
    let others := (t.attestationTargets.getD []).eraseDups.filter fun id =>
      let (input, found) := taskOf tasks id
      id != t.id && found && implements input && !input.endedUnmerged
    own ++ others

def attestedInputs (s : State) (t : Task) (place : Int64) : List String :=
  if !s.attests then [] else plannedAttestedInputs s.tasks t place

def taskAttestsInput (s : State) (t : Task) (id : String) : Bool :=
  (List.range t.line.length).any fun i => (attestedInputs s t (Int64.ofNat (i + 1))).contains id

def attestationDeclared (s : State) (a : Attestation) : Bool :=
  let (t, found) := taskOf s.tasks a.attester
  found && isStepPlace t a.position && (attestedInputs s t a.position).contains a.task

/-- Each input still has the read's head and still belongs to the planned attestation
(`workflow/auxiliary.go`, `auxiliaryInputsCurrent`). -/
def auxiliaryInputsCurrent (s : State) (attester : Task) (place : Int64) (read : AuxiliaryRead) : Bool :=
  let targets := attestedInputs s attester place
  (read.inputs.getD []).all fun i =>
    let (t, found) := taskOf s.tasks i.key
    found && i.head == t.passedHead && targets.contains i.key

/-- The auxiliary arm of `invalidAgentWait` (`workflow/agent_wait.go:160–175`). An ordinary
step place cannot be the owner's retro, so its claim is the step's claim. -/
def auxiliaryWaitCurrent (s : State) (w : AgentWaiter) (read : AuxiliaryRead) : Bool :=
  let (t, found) := taskOf s.tasks w.task
  let (step, _) := stepAt t w.place
  w.generation == s.generation && found && isStepPlace t w.place && step.attests &&
    step.role == w.role && step.claim == w.claim && auxiliaryInputsCurrent s t w.place read &&
    !s.lingers && !s.outOfWorkflow

/-- Go's `auxiliaryPending` (`workflow/auxiliary.go:57–65`). Place zero reads any place. -/
def auxiliaryPending (s : State) (task : String) (place : Int64) : Bool :=
  s.agentWaiters.any (fun w =>
    w.task == task && (place == 0 || w.place == place) &&
      w.start.auxiliaryRead.any (auxiliaryWaitCurrent s w)) ||
    s.owed.any (fun o => o.auxiliary && o.task == task && (place == 0 || o.place == place)) ||
    s.openRuns.any (fun r => r.auxiliary && r.generation == s.generation &&
      r.task == task && (place == 0 || r.place == place))

def putInput (inputs : List Input) («in» : Input) : List Input :=
  put inputs «in» fun x y => compare x.key y.key

/-- A carried need whose steps passed but whose change ended without merging joins as nothing. -/
def carriedUnmerged (u : Task) : Bool :=
  u.endedUnmerged && stepsPassed u

theorem carriedUnmerged_passed {u : Task} (h : carriedUnmerged u = true) : stepsPassed u = true := by
  unfold carriedUnmerged at h
  simp only [Bool.and_eq_true] at h
  exact h.2

/-- Go's `subOwnerTask` (`sub_owner.go:46-48`): only the first role designates a group. -/
def subOwnerTask (t : Task) : Bool :=
  t.line.head?.any fun step => step.role == SubOwner

/-- Go's `workGraph` (`workflow/attest.go:462–475`): an incomplete line, a bound child,
an inline sub-owner with parts, or an implementation counts as work before reading needs. -/
private def taskHasOwnWork (tasks : List Task) (t : Task) : Bool :=
  t.line.isEmpty || t.bound.child != "" ||
    (subOwnerTask t && t.id != "" && tasks.any (·.partOf == t.id)) || implements t

/-- Go's `taskwork.Graph` (`taskwork/graph.go:23–62`): read the last task for each id;
missing dependencies and cycles count as work. `done` contains checked workless needs. -/
private def hasWorkNeeds (tasks : List Task) : Nat → List String → List String → List String → Bool × List String
  | 0, _, done, needs => (!needs.isEmpty, done)
  | fuel + 1, visiting, done, needs => Id.run do
    let mut done := done
    for id in needs do
      if done.contains id then continue
      if visiting.contains id then return (true, done)
      let some u := tasks.find? (fun u => u.id == id) | return (true, done)
      if taskHasOwnWork tasks u then return (true, done)
      let (work, checked) := hasWorkNeeds tasks fuel (id :: visiting) done u.needs
      if work then return (true, checked)
      done := id :: checked
    return (false, done)

/-- Go's `noWork`: neither the task nor its transitive needs have work. -/
def noWork (tasks : List Task) (t : Task) : Bool :=
  !(taskHasOwnWork tasks t || (hasWorkNeeds tasks.reverse tasks.length [] [] t.needs).1)

/-- A carried unmerged need or a workless need that passed contributes nothing to a join. -/
def joinsAsNothing (tasks : List Task) (u : Task) : Bool :=
  carriedUnmerged u || stepsPassed u && noWork tasks u

/-- Go's `joinIds` (`attest.go:393-401`): each need and implementation input, except those that join as nothing. -/
def joinIds (tasks : List Task) (t : Task) : List String :=
  (t.needs ++ implementationInputs tasks t).filter fun id =>
    let (u, found) := taskOf tasks id
    !found || !joinsAsNothing tasks u

/-- Read the passed heads of the selected ids and any joined work beyond the pass of a direct need. -/
def joinInputsAt (tasks : List Task) (t : Task) (ids : List String) : List Input × Bool := Id.run do
  let mut inputs : List Input := []
  for id in ids do
    let (need, ok) := taskOf tasks id
    if ok && need.bound.child != "" then
      if !need.boundReady then return ([], false)
      for head in need.boundHeads do
        inputs := putInput inputs { key := "sub-workflow:" ++ id ++ ":" ++ head.key, head := head.head }
      continue
    if !ok || need.passedHead == "" || !stepsPassed need &&
        (!inputPassed need || !taskAttestsInput { (default : State) with attests := true, tasks } t id) then
      return ([], false)
    inputs := putInput inputs { key := id, head := need.passedHead }
    if t.needs.contains id && need.joinedHead != "" && need.joinedHead != need.passedHead then
      inputs := putInput inputs { key := "work:" ++ id, head := need.joinedHead }
  return (inputs, true)

/-- Go's `joinInputs` (`attest.go:406-419`), using exactly the inputs selected by `joinIds`. -/
def joinInputs (tasks : List Task) (t : Task) : List Input × Bool :=
  joinInputsAt tasks t (joinIds tasks t)

/-- Go's `completionInputs`: the inputs a completion of `t`'s step at `place` reads. A task that implements reads its
joined inputs but the keys of what was read of them: an attestation head (`attestation:`), the head its own read covered
(`head:`) and the digest of the inputs that read compared (`read:`), as main's `record.StoredPlan.CompletionInputs`
leaves them out (cybermonklabs/legion#9982, 22fa0ba1, `record/attestations.go:121`), and as the completion route's proof
does (`api/attestation.go`). A task that implements nothing reads the inputs its join takes now. -/
def completionInputs (s : State) (t : Task) (place : Int64) : List Input × Bool := Id.run do
  let mut inputs : List Input := []
  if implements t then
    for «in» in t.joinedInputs do
      if !("attestation:".toList.isPrefixOf «in».key.toList) && !("head:".toList.isPrefixOf «in».key.toList) &&
          !("read:".toList.isPrefixOf «in».key.toList) then
        inputs := inputs ++ [«in»]
  else
    let (joined, ready) := joinInputs s.tasks t
    inputs := joined
    if !ready then
      return ([], false)
  for id in attestedInputs s t place do
    let (input, _) := taskOf s.tasks id
    if input.passedHead == "" || id != t.id && !inputPassed input then
      return ([], false)
    inputs := putInput inputs { key := id, head := input.passedHead }
  return (inputs, true)

def headOf (inputs : List Input) (key : String) : String :=
  let (i, found) := binarySearchFunc inputs key fun «in» key => compare «in».key key
  if found then (inputs.getD i default).head else ""

def evidenceOf (evidence : List Attestation) (task attester : String) (position : Int64) : Attestation × Bool := Id.run do
  for a in evidence do
    if a.task == task && a.attester == attester && a.position == position then
      return (a, true)
  return (default, false)

def failedInputs (s : State) (t : Task) (place entry : Int64) : List String := Id.run do
  let mut failed : List String := []
  for id in attestedInputs s t place do
    let (a, ok) := evidenceOf s.evidence id t.id place
    if ok && a.verdict == VerdictFail && a.entry == entry && a.attempt == t.joinAttempt then
      failed := failed ++ [id]
  return failed

def retriesListedInput (s : State) (t : Task) (role : String) : Bool :=
  let (entry, _) := entryRun s.runs t.id t.«at» role
  !(t.attestationTargets.getD []).isEmpty && implements t && !onMain t &&
    (failedInputs s t t.«at» entry.entry).any (fun id => id != t.id)

def putAttestation (evidence : List Attestation) (a : Attestation) : List Attestation :=
  let (old, ok) := evidenceOf evidence a.task a.attester a.position
  if ok && (compare a.attempt old.attempt).then (compare a.entry old.entry) == .lt then evidence
  else put evidence a fun x y =>
    (compare x.task y.task).then <| (compare x.attester y.attester).then (compare x.position y.position)

def putTold (told : List Told) (m : Told) : List Told :=
  put told m fun x y => (compare x.kind y.kind).then (compare x.key y.key)

def workerAt (tasks : List Task) (task : String) (p : Phase) : String := Id.run do
  for t in tasks do
    if task != "" && t.id != task then
      continue
    let (step, ok) := stepAt t t.«at»
    if ok && t.state == TaskRunning && step.phase == p then
      return step.role
  if p == Admitted then
    return Architect
  return ""

def owedMergeForward (s : State) (pr : PullRequest) («at» : Phase) : Bool :=
  let mf := pr.mergeForward
  if pr.state != PullRequestOpen || mf.head == "" || mf.head != pr.head || mf.landed != "" || mf.withdrawn then false
  else if mf.asked == Merger then «at» == Merging
  else if mf.own then «at» == mf.phase && workerAt s.tasks pr.task «at» == mf.asked
  else true

def replacedBy (mf : MergeForward) (commit : String) : LandedMergeForward × Bool := Id.run do
  if mf.landed != "" && mf.head == commit then
    return ({ head := mf.head, landed := mf.landed }, true)
  for earlier in mf.earlier.reverse do
    if earlier.head == commit then
      return (earlier, true)
  return (default, false)

def holdReaches (role : String) : Bool :=
  if role == Planner || role == Tester || role == Reviewer || role == Merger then true
  else if role == "" || role == Architect || role == Implementer then false
  else true

def heldWorker (s : State) (pr : PullRequest) («at» : Phase) : String × Bool :=
  if !owedMergeForward s pr «at» then ("", false)
  else
    let worker := workerAt s.tasks pr.task «at»
    if !holdReaches worker || worker == pr.mergeForward.asked then ("", false)
    else (worker, true)

def lastRunOfRole (runs : List Run) (task role : String) : Run × Bool := Id.run do
  let mut found : Run := default
  let mut ran := false
  for run in runs do
    if run.task == task && run.role == role && (!ran || run.entry > found.entry) then
      found := run
      ran := true
  return (found, ran)

def taskWorker (s : State) (t : Task) (role : String) : String :=
  let (run, ok) := lastRunOfRole s.runs t.id role
  if ok then run.claim
  else
    let (step, ok) := stepAt t (rolePlace t role)
    if ok then step.claim else ""

def oneAgent (s : State) (t : Task) (a b : String) : Bool :=
  let worker := taskWorker s t a
  worker != "" && worker == taskWorker s t b

/-! ## The words -/

def noInputsWords : String := "this step attests no implementation inputs. Nothing was recorded."
def passNamesFailedWords : String := "a passing report cannot name failedTasks. Nothing was recorded."
def failedNeedRejectionWords : String := "an approval cannot report failed implementation inputs; nothing was recorded"
def attestationWaitingWords : String := "This step waits for its inputs or its gate. Nothing was recorded."
def inputRunningWords : String := "An implementation input has not passed at a recorded head. Nothing was recorded."
def staleReadWords : String :=
  "The ancestry read does not match the current step or its inputs. Legion did not complete the step. " ++
  "Call `legion` with `op: read_record`. Find your current step and task branch in `record.tasks`. " ++
  "If you still owe the step, use the current head of its task branch. " ++
  "If the branch was deleted after its pull request merged, use the recorded `pullRequest.head`. " ++
  "To retry the same completion, resend its original `report` unchanged if it had one. " ++
  "For a new completion that takes `report`, set `head` in that JSON to the full commit hash you checked. " ++
  "If the step takes no `report`, omit it. The tool uses the task workspace's `@-` for the commit. " ++
  "Then call `legion` with `op: handoff_complete`. " ++
  "This lets the daemon check ancestry for the current entry, attempt and submitted head."
def rejoinReason : String :=
  "Fetch the task branch and read the corrected joined inputs. Keep your own commits; do not reset the branch."

def failedTaskInvalidWords (id task : String) : String :=
  s!"failedTasks names {goQuote id}, which is not a distinct implementation input of task {task}. Nothing was recorded."

def failedTasksRequiredWords (task : String) (inputs : List String) : String :=
  s!"task {task} reads implementation tasks {fmtStrings inputs}; its failure must identify every failed input with failedTasks. Nothing was recorded."

def oldHeadWords (head task source : String) : String :=
  s!"read head {head} has no proof that it contains task {task} at {source}; nothing was recorded"

def inputHeadWords (input issue verdict head source task : String) : String :=
  s!"Task {input} of {issue} {verdict} attestation at head {head} (implementation head {source}). Task {task} needs its work. " ++
    "Your step and session are unchanged. Decide when to take this head. Preserve your own commits."

def onMainWords (task : String) (failed : List String) : String :=
  s!"task {task} fails only implementation inputs {fmtStrings failed}, and the own pull request of each is merged, so its work is already on main: " ++
    "the failure is main's, and no return can take that work back. Pass this step, and tell the architect what fails on main. Nothing was recorded."

/-- The words of a refused failure that would send back `task`, whose own pull request merged to main (`ownOnMainFailure`,
LEGION 2026-12-17 22:52Z). -/
def ownOnMainWords (task : String) : String :=
  s!"task {task}'s own pull request is merged to main, so its work is already on main: the failure is main's, and no return can take that work back. " ++
    "Pass this step (a reviewer approves the pull request first, since a review that requests changes fails the step), and tell the architect what fails on main. Nothing was recorded."

/-- The words told the reviewer of `task` where a review of the pull request `pull` at `head` requested changes and every
task the review fails, `failed`, is on main by its own pull request (LEGION 2026-12-17 22:48Z, (i)(b) and (iii)). -/
def failureOnMainWords (pull head task : String) (failed : List String) : String :=
  s!"A review of {pull} at head {head} requested changes in task {task}'s step, and every task that step fails, {fmtStrings failed}, is merged to main as that task's own work, so no return can take that work back: the failure is main's. Nothing was sent back. " ++
    "Approve the pull request, then pass this step, and tell the architect what fails on main."

/-- The words told the reviewer of `task` where a review of the linked pull request `pull` at `head` requested changes and
`task`'s own pull request holds no decision of the round, so the request names no task (LEGION 2026-12-17 22:48Z, (iv)). -/
def linkedUndecidedWords (pull head task : String) : String :=
  s!"A review of {pull} at head {head} requested changes in task {task}'s step, and task {task}'s own pull request holds no review decision of this round, so the request names no task that step fails. Nothing was recorded. " ++
    s!"Review task {task}'s own pull request: approve it, or request changes there and name the tasks that fail."

-- The step types of `review.go`. They stand here, before `Review.lean`, because rule 14a's words read
-- `TypeReview`.
def TypePlanning : String := "planning"
def TypeImplementation : String := "implementation"
def TypeTesting : String := "testing"
def TypeReview : String := "review"

/-- Go's `mergedForward`. `review` is whether the reporting step, the step the task stands at, is of the
type review. -/
structure MergedForward where
  issue : String
  role : String
  reported : Phase
  number : Int64
  head : String
  base : String
  replaced : String
  landed : String
  wait : Bool
  own : String
  review : Bool
  deriving Inhabited

def MergedForward.words (f : MergedForward) : String := Id.run do
  let mut clause := ""
  if f.replaced == "" then
    clause := s!"names no head, so it says nothing about which head its work judged, and a merge of {f.base} forward landed at head {f.landed}"
  else
    clause := s!"is at head {f.replaced}, and a merge of {f.base} forward replaced that head with head {f.landed}"
  let mut again := "complete again at that head"
  let (word, _) := handoffOf f.reported
  if word != "" then
    again := s!"complete again with this phase's {word} report, its `head` set to that head"
  let mut next := ""
  if f.wait then
    next := s!"Pull request #{f.number} stands at head {f.head} now, and the merge of {f.base} forward onto head {f.head} is asked and has not landed. Wait for the daemon's message that this merge landed, do the phase's work at the new head that message names, then {again}; this completion changed nothing"
  else if f.own != "" then
    next := s!"Pull request #{f.number} stands at head {f.head} now, and the merge of {f.base} forward onto head {f.head} is asked of you, as the {f.own}, and has not landed: the merge is yours to make. Merge {f.base} forward and push it, do the phase's work at the head that merge leaves, then {again}; this completion changed nothing"
  else if f.role == Reviewer || f.review then
    let mut since := ""
    if f.replaced != "" then
      since := s!" and `git diff {f.replaced} {f.head}`"
    next := s!"Pull request #{f.number} stands at head {f.head}. Your verdict must name the recorded launch head in `LEGION_REVIEW_HEAD`." ++
      s!" If that is not head {f.head}, save staged and unstaged tracked edits (`git diff --binary HEAD`), untracked files and evidence under `$TMPDIR` before a merge or relaunch." ++
      " Before the shared write, tell the implementer which paths you changed and where you saved them through its role topic." ++
      " If pod or disk replacement would delete `$TMPDIR`, attach the saved diff, files and evidence to Dispatch." ++
      s!" Then end this turn with no review: the daemon starts your process again at head {f.head}." ++
      " A kept session does not preserve uncommitted files." ++
      s!" At recorded head {f.head}, use ordinary tools to check the full pull request with `git diff \"$LEGION_REVIEW_BASE...$LEGION_REVIEW_HEAD\"`" ++
      s!" and the merge with `git show --remerge-diff {f.landed}`{since}." ++
      " Name the recorded base, head and range, and distinguish recorded reads from edited builds, tests and debugging." ++
      s!" Record the source commit and local edits for each run, then {again}. This completion changed nothing"
  else
    next := s!"Pull request #{f.number} stands at head {f.head} now. Read what the merge changed with `git show --remerge-diff {f.landed}`, do the phase's work at head {f.head}, then {again}; this completion changed nothing"
  return s!"the {f.role}'s completion of phase {f.reported} of {f.issue} {clause}. {next}"

/-! ## Judging a report -/

def mergedForwardRefusal (s : State) (t : Task) (r : Report) (reported : Phase) (current : Bool) : String × Bool := Id.run do
  if !current then
    return ("", false)
  else if reported != Planning && reported != Testing && reported != Reviewing && reported != StepPhase &&
      reported != Retro then
    return ("", false)
  let pr := s.pullRequest
  let mf := pr.mergeForward
  if mf.head == "" || r.commit == pr.head then
    return ("", false)
  let mut f : MergedForward := { issue := s.issue, role := r.role, reported, number := pr.number, head := pr.head,
                                 base := mf.base, replaced := "", landed := "", wait := false, own := "",
                                 review := (stepAt t t.«at»).1.type == TypeReview }
  if r.commit == "" then
    f := { f with landed := mf.landed }
    if f.landed == "" && mf.earlier.length > 0 then
      f := { f with landed := (mf.earlier.getLastD default).landed }
    if f.landed == "" then
      return ("", false)
  else
    let (replaced, ok) := replacedBy mf r.commit
    if !ok then
      return ("", false)
    f := { f with replaced := replaced.head, landed := replaced.landed }
  let (worker, holds) := heldWorker s pr reported
  if holds && worker == r.role then
    f := { f with wait := true }
    let asked := mf.asked
    if oneAgent s t r.role asked then
      f := { f with wait := false, own := asked }
  return (f.words, true)

def attestationReport (task : String) (inputs failed : List String) (fails : Bool) :
    List String × String × String := Id.run do
  if inputs.length == 0 then
    if failed.length > 0 then
      return ([], "FAILED_TASKS_UNEXPECTED", noInputsWords)
    return ([], "", "")
  if !fails && failed.length > 0 then
    return ([], "FAILED_TASKS_NEED_FAILURE", passNamesFailedWords)
  let mut before : List String := []
  for id in failed do
    if !inputs.contains id || before.contains id then
      return ([], "FAILED_TASK_INVALID", failedTaskInvalidWords id task)
    before := before ++ [id]
  if fails && failed.length == 0 then
    if inputs.length != 1 then
      return ([], "FAILED_TASKS_REQUIRED", failedTasksRequiredWords task inputs)
    return (inputs, "", "")
  return (failed, "", "")

/-- Go's `reportDecidesReview` (`workflow/review.go:323–325`). Without a pull request,
only a workless task or a task that explicitly skips merging can decide by report. -/
def reportDecidesReview (s : State) (t : Task) : Bool :=
  s.pullRequest.state == "" && s.pullRequest.head == "" && (t.skipsMerge || noWork s.tasks t)

/-- The attestations a report at `t`'s attesting place keeps, one per input the step attests, of the run `entry` and
`t`'s join attempt: `fail` for an input it fails, `read` for an undeciding review, and `pass` otherwise. -/
def attestationsKept (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) : List Attestation := Id.run do
  let inputs := attestedInputs s t t.«at»
  let fails := r.verdict == VerdictFail ||
    r.role == Reviewer && (r.failedTasks.length > 0 || row.decision.state == DecisionChangesRequested)
  let failed := (attestationReport t.id inputs r.failedTasks fails).1
  let expected := (completionInputs s t t.«at»).1
  let branchReviewPass := r.role == Reviewer && r.verdict == VerdictPass && r.record != "" && reportDecidesReview s t
  let mut kept : List Attestation := []
  for id in inputs do
    let mut verdict := VerdictPass
    if r.role == Reviewer && !fails && !branchReviewPass then
      verdict := VerdictRead
    if failed.contains id then
      verdict := VerdictFail
    kept := kept ++ [{ task := id, attester := t.id, position := t.«at», entry := entry.entry, attempt := t.joinAttempt,
                       sourceHead := headOf expected id, readHead := r.commit, verdict, report := r.record }]
  return kept

/-- Go's `onMainFailure`: the failure names at least one task (`failed`, the tasks `attestationReport` settles on: the
tasks the report names, or the one input of a failure that names none) and every task it names is on main by its own
pull request (`onMain`), an implementing task failed by its own tester or reviewer included. Such a
failure is main's: no return can take that work back, so the report is refused (FAILED_INPUTS_ON_MAIN), recording
nothing. LEGION's decision of 2026-12-17 22:48Z (INFRA-3570, (i)(a)): a current failure that names only merged work is
refused, whatever the evidence the report would keep (rows 7 and 8 of the model-coverage report). A LATE report is
outside it, by LEGION's decision of 2026-12-18 17:14Z: the cutover changes nothing main does, and main takes a late
report, because a late attestation report keeps no evidence (`workflow/attestation.go:43-45` at main 689380f4,
`completionAttestations` returning `nil, nil` for `intake.LateAttestationReport`) and `onMainFailure` reads the
evidence (`:510-529`, with `failureOnMain` answering false for an empty list, `:182-188`). `attestationOf` reads
`late` for both refusals, so the copy takes it too. The refusal of a late report of merged work is a separate,
shared rule, kept on `infra-6532/row7-late-refusal` for a decision against R7. -/
def onMainFailure (s : State) (failed : List String) : Bool :=
  !failed.isEmpty && failed.all fun id => onMain (taskOf s.tasks id).1

/-- The current report `r` would send `t` back: a test or step that fails, or, where `t` stands at its review, the
reviewer's row requests changes on `t`'s own pull request, which rejects the round (`pullRound`). -/
def returnsTask (t : Task) (row : Row) (r : Report) : Bool :=
  (standing t == Testing || standing t == StepPhase) && r.verdict == VerdictFail ||
    standing t == Reviewing && row.decision.state == DecisionChangesRequested

/-- `t`'s own pull request merged to main, and the current report `r` would send it back (`returnsTask`). LEGION's rule
of 2026-12-17 22:52Z (INFRA-3570): no step changes a task whose own pull request merged to main, except to close it;
a failure that would send it back is refused, whether or not the plan attests and whatever inputs the failure names.
LEGION confirmed on 2026-12-18 00:00Z that this holds for an integration task whose failure names inputs not merged:
their work is on main through the merged task's head, so R7's refusal applies as written. It holds for a late report
too: LEGION's narrowing of 2026-12-18 17:14Z is the refusal of a failure that names merged INPUTS (`onMainFailure`),
and a report that would send the task itself back is refused whenever it would move it, which is what keeps merged
work off every way back (`MergedNeverBackReport`). -/
def ownOnMainFailure (t : Task) (row : Row) (r : Report) : Bool :=
  onMain t && returnsTask t row r

/-- The current report `r` is the completion of `t`'s implementation while `t`'s own pull request, as the state holds
it, can change no more and does not hold the commit `r` reports: it is closed without merging (`PullRequestClosed`),
or merged, into any branch, at another head than `r`'s commit. Such a completion is refused, with its reason, and the
issue stays in implementing (LEGION's rulings of 2026-12-18 09:36Z and 15:40Z on its progress decision of 2026-12-17
23:07Z, INFRA-3570). A completion is held only while its pull request can still change: with no pull request known
yet, the implementer's row records it, `t` stays in implementing, and the pull request event that brings a pull
request to the commit it reports moves `t` on (`report`, `pullRequestEvent`). A completion at a merged pull request's
head applies (`appliesImplementation`). -/
def implementsOnSettledPullRequest (s : State) (t : Task) (r : Report) : Bool :=
  !t.skipsMerge && implementationCompletion t (standing t) r.verdict &&
    (s.pullRequest.state == PullRequestClosed ||
      s.pullRequest.state == PullRequestMerged && s.pullRequest.head != r.commit)

/-- The words of the refusal of `task`'s completion on a pull request closed without merging, `pr` the closed pull
request as the state holds it: the route's words, with the reason. -/
def closedPullRequestWords (task : String) (pr : PullRequest) : String :=
  s!"pull request {pr.repo}#{pr.number} of task {task} is closed without merging, so this completion cannot move the task; nothing was recorded. " ++
    "Your architect was told of the close and decides this issue's phase. Open a pull request of the task's branch to its base and complete again."

/-- The words of the refusal of `task`'s completion at `commit` on a pull request merged at another head, `pr` the
merged pull request as the state holds it: they name the merged head and the route that works. A merge into another
issue's branch is no merge of the task, so a pull request of the task's branch to its base takes its place; after a
merge to main the implementer tells its architect what the merged head lacks, which stops the task with stop_task and
gives a plan version with a new task in its place. -/
def mergedAtAnotherHeadWords (task commit : String) (pr : PullRequest) : String :=
  let next := if pr.mergedIntoIssueBase then "otherwise open a pull request of the task's branch to its base and complete again."
    else s!"otherwise tell your architect what {pr.head} lacks: it stops task {task} with stop_task, then gives a plan version with a new task in its place for that work."
  s!"pull request {pr.repo}#{pr.number} of task {task} is merged at head {pr.head}, not at this completion's commit {commit}, so this completion cannot move the task; nothing was recorded. " ++
    s!"If {pr.head} holds your work, complete again with a report whose head is {pr.head}; " ++ next

/-- The words of `implementsOnSettledPullRequest`'s refusal of `task`'s completion at `commit`. -/
def settledPullRequestWords (task commit : String) (pr : PullRequest) : String :=
  if pr.state == PullRequestClosed then closedPullRequestWords task pr else mergedAtAnotherHeadWords task commit pr

def attestationOf (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) (current late : Bool) :
    List Attestation × String × String := Id.run do
  if current && ownOnMainFailure t row r then
    return ([], "FAILED_INPUTS_ON_MAIN", ownOnMainWords t.id)
  if current && implementsOnSettledPullRequest s t r then
    return ([], "HANDOFF_NO_PULL_REQUEST", settledPullRequestWords t.id r.commit s.pullRequest)
  if !current || !s.attests || !isStepPlace t t.«at» then
    if r.failedTasks.length > 0 then
      return ([], "FAILED_TASKS_UNEXPECTED", failedTasksUnexpectedWords)
    return ([], "", "")
  let inputs := attestedInputs s t t.«at»
  let fails := r.verdict == VerdictFail ||
    r.role == Reviewer && (r.failedTasks.length > 0 || row.decision.state == DecisionChangesRequested)
  let (failed, code, words) := attestationReport t.id inputs r.failedTasks fails
  if code != "" then
    return ([], code, words)
  else if r.role == Reviewer && failed.length > 0 && row.decision.state == DecisionApproved then
    return ([], "FAILED_TASKS_NEED_REJECTION", failedNeedRejectionWords)
  else if !late && onMainFailure s failed then
    return ([], "FAILED_INPUTS_ON_MAIN", onMainWords t.id failed)
  else if inputs.length == 0 && !(stepAt t t.«at»).1.implements || late then
    return ([], "", "")
  else if t.wait != "" then
    return ([], "ATTESTATION_WAITING", attestationWaitingWords)
  let (expected, ready) := completionInputs s t t.«at»
  if !ready then
    return ([], "ATTESTATION_INPUT_RUNNING", inputRunningWords)
  let read := r.read
  let proved := read.head != ""
  if proved && (read.task != t.id || read.position != t.«at» || read.entry != entry.entry ||
      read.attempt != t.joinAttempt || read.head != r.commit || read.inputs != expected) then
    return ([], "ATTESTATION_STALE_READ", staleReadWords)
  for «in» in expected do
    if r.commit == "" || !(r.commit == «in».head || t.joinedHead == r.commit && headOf t.joinedInputs «in».key == «in».head ||
        proved) then
      return ([], "ATTESTATION_OLD_HEAD", oldHeadWords r.commit «in».key «in».head)
  return (attestationsKept s t row entry r, "", "")

/-- doc.go rule 14b: the late review is judged on "the reviewer's run of T's place" and T's row of that place, so the
run and the row are T's (`entry.task == t.id`, `row.task == t.id`). Model first: LEGION chose this reading on
2026-12-15 (18:57Z) over the place number alone, which let another task's reviewer row decide a report on T; the Go
(`attest.go` `lateReviewReport`) follows this copy. -/
def lateReviewReport (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) : Bool :=
  s.attests && !implements t && entry.role == Reviewer && entry.task == t.id && entry.place == t.«at» && entry.given &&
    isStepPlace t t.«at» && t.wait == WaitAttestation && row.task == t.id && row.place == t.«at» && row.completed == 0 &&
    row.decision.state == DecisionChangesRequested && row.decision.head == r.commit && r.commit != ""

def keepAttestations (st : Stepping) (ti : Nat) (r : Report) (kept : List Attestation) : Stepping := Id.run do
  let mut st := st
  for a in kept do
    st := { st with s.evidence := putAttestation st.s.evidence a }
  if r.read.head == "" then
    return st
  let mut t := st.s.tasks.getD ti default
  t := { t with joinedHead := r.commit, joinedInputs := [] }
  for «in» in r.read.inputs do
    if «in».key != t.id then
      t := { t with joinedInputs := t.joinedInputs ++ [«in»] }
  st := { st with s.tasks := putTask st.s.tasks ti t }
  return st

def tellLateReview (st : Stepping) (ti : Nat) (entry : Int64) (carried : Handoff) (row : Row) : Stepping := Id.run do
  let mut st := st
  let t := st.s.tasks.getD ti default
  for id in failedInputs st.s t t.«at» entry do
    let (input, _) := taskOf st.s.tasks id
    let place := lastImplementation input
    -- An input on main by its own pull request was never returned: its worker hears nothing (LEGION 22:48Z, (i)(b)).
    if place == 0 || onMain input then
      continue
    let role := (stepAt input place).1.role
    let (run, ok) := lastRunOfRole st.s.runs id role
    if !ok then
      continue
    st := (emit st { (default : Effect) with
      kind := EffectLateReview
      late := { claim := run.claim, role, task := id, reviewed := t.id, report := carried,
                reviewHead := row.decision.head, reviewBody := row.decision.body } }).2
  return st

/-! ## Whether the plan's work is attested -/

def latestRunAt (runs : List Run) (task : String) (place : Int64) : Run × Bool := Id.run do
  let mut found : Run := default
  let mut ran := false
  for run in runs do
    if run.auxiliaryRead.isNone && run.task == task && run.place == place && (!ran || run.entry > found.entry) then
      found := run
      ran := true
  return (found, ran)

/-- Go counts `p` from 1 to `place`; past the line no place is a step place, so the line's places
are the ones that can answer. -/
def inputHeadRecipient (runs : List Run) (t : Task) (place : Int64) : Run × Bool := Id.run do
  let mut found : Run := default
  let mut ok := false
  let mut p : Int64 := 1
  for _ in t.line do
    if !(p <= place) then
      break
    if isStepPlace t p then
      let (run, ran) := latestRunAt runs t.id p
      if ran && run.given then
        found := run
        ok := true
    p := p + 1
  return (found, ok)

/-- One pass of Go's `for grew` loop in `tasksWaitingOn`: the ids needing gains, and whether it grew. -/
def needingPass (tasks : List Task) (needing : List String) : List String × Bool := Id.run do
  let mut needing := needing
  let mut grew := false
  for t in tasks do
    if !needing.contains t.id && t.needs.any (fun need => needing.contains need) then
      needing := needing ++ [t.id]
      grew := true
  return (needing, grew)

def growNeeding (tasks : List Task) : Nat → List String → List String
  | 0, needing => needing
  | fuel + 1, needing =>
    let (needing, grew) := needingPass tasks needing
    if grew then growNeeding tasks fuel needing else needing

def tasksWaitingOn (tasks : List Task) (task : String) : List String := Id.run do
  let needing := growNeeding tasks (tasks.length + 1) [task]
  let mut waiting : List String := []
  for t in tasks do
    if t.id != task && needing.contains t.id && !isDone t then
      waiting := waiting ++ [t.id]
  return waiting

def tellInputHead (st : Stepping) (input source verdict head : String) : Stepping := Id.run do
  let mut st := st
  for id in tasksWaitingOn st.s.tasks input do
    let (t, _) := taskOf st.s.tasks id
    if !implements t || t.«at» == 0 || !(t.state == TaskRunning || t.state == TaskPassed) then
      continue
    let mut place := t.«at»
    if t.state == TaskPassed || t.wait == WaitAttestation then
      place := lastImplementation t
    let (recipient, ok) := inputHeadRecipient st.s.runs t place
    if !ok then
      continue
    let told : Told := { kind := ToldInputHead,
                         key := s!"{st.s.issue}:{st.s.generation}:{id}:{input}:{source}:{verdict}:{head}" }
    if st.s.told.contains told then
      continue
    st := { st with s.told := putTold st.s.told told }
    st := (emit st { (default : Effect) with
      kind := EffectTell
      tell := { claim := recipient.claim, role := recipient.role, task := id,
                why := inputHeadWords input st.s.issue verdict head source id } }).2
  return st

/-- Go's `standsOnMain`: `t`'s steps passed and its own pull request merged to main (`onMain`; a merge
into another issue's branch is none, spec v105), whoever merged it. Its work is on main: no return can bring an input
its head lacks (`revocable` is false), and it holds no task that needs it nor the merge's gate (`inputDone`), so the
issue reaches verifying, whose checks raise a defect of main's. It is done only as any task is, through
`finishAttested` (LEGION's decision of 2026-12-16 22:42Z, INFRA-3570). -/
def standsOnMain (t : Task) : Bool :=
  stepsPassed t && onMain t

/-- Go's `inputDone` (`attest.go:247`): a bound task uses its child's readiness; another task
is ready once done, verifying or already on main. -/
def inputDone (need : Task) : Bool :=
  if need.bound.child != "" then need.boundReady else isDone need || standsOnMain need

/-- Go's `partOf` (`sub_owner.go:79-91`); the task count bounds the enclosing-group walk. -/
def partOf (tasks : List Task) (group : String) : Nat → Task → Bool
  | 0, _ => false
  | n + 1, part =>
    if part.partOf == group then true
    else
      let (parent, found) := taskOf tasks part.partOf
      if found && parent.partOf != "" then partOf tasks group n parent else false

/-- Go's `partsOf` (`sub_owner.go:50-77`): all descendants must be ready, but only direct part
sinks contribute heads; every bound descendant contributes its report revision. -/
def partsOf (tasks : List Task) (group : String) : List Task × PartsRead × Bool := Id.run do
  let mut parts := []
  let mut inputs := []
  let mut bound := []
  let mut ready := true
  for t in tasks do
    if t.partOf == "" || !partOf tasks group tasks.length t then continue
    parts := parts ++ [t]
    ready := ready && inputDone t
    if t.bound.child != "" then bound := bound ++ [t.bound]
    if t.partOf != group || tasks.any (fun sibling => sibling.partOf == group && sibling.needs.contains t.id) then
      continue
    if t.bound.child != "" then
      for h in t.boundHeads do
        inputs := inputs ++ [{ (default : PartInput) with task := t.id, repo := h.key, head := h.head }]
    else if t.passedHead != "" then
      inputs := inputs ++ [{ (default : PartInput) with task := t.id, head := t.passedHead }]
  return (parts, { (default : PartsRead) with inputs := inputs, bound := bound }, ready)

def PartInput.input (p : PartInput) : Input :=
  { key := if p.repo == "" then p.task else "sub-workflow:" ++ p.task ++ ":" ++ p.repo, head := p.head }

/-- Go's `checkPartsReport` (`sub_owner.go:93-127`): no report key is spent before this check. -/
def checkPartsReport (s : State) (t : Task) (r : Report) : Option Refusal := Id.run do
  let (parts, want, ready) := partsOf s.tasks t.id
  let reject (code words : String) : Option Refusal := some { status := 409, code := code, words := words }
  if parts.isEmpty then
    return reject "TASK_HAS_NO_PARTS" s!"task {t.id} has no parts in the selected plan; register its parts before reporting"
  if !ready then
    let waiting := (parts.filter (fun p => !inputDone p)).map (·.id)
    return reject "PARTS_NOT_DONE" s!"task {t.id} still waits for parts {String.intercalate ", " waiting}; report after they finish"
  let notJoined := reject "PARTS_NOT_JOINED" s!"task {t.id} must report a commit checked to contain its part heads"
  let some read := r.parts | return notJoined
  if r.commit == "" || read.head != r.commit then return notJoined
  if want.inputs != read.inputs || want.bound != read.bound then
    return reject "REPORT_STALE" s!"the parts of task {t.id} changed during the read; report again against their current heads"
  if !read.missing.isEmpty then
    return reject "PARTS_NOT_JOINED" s!"the commit of task {t.id} lacks parts {String.intercalate ", " read.missing}; join their work or add a part that needs them and resolves the conflicts, then report again"
  return none

def partVisit (s : State) (t : Task) : String :=
  s!"{s.issue}:{s.generation}:{t.id}:{t.pass}:"

/-- Go's `partsReportVisit` (`sub_owner.go:147-155`): identify the completed stand-in report
by its entry and row, independent of returns to later steps. -/
def partsReportVisit (s : State) (t : Task) : String :=
  let row := rowAt s.rows t.id 1 SubOwner
  if row.completed == 0 then "" else
    let run := (entryRun s.runs t.id 1 SubOwner).1
    s!"{s.issue}:{s.generation}:{t.id}:{run.entry}:{row.completed}:{goQuote row.commit}:{goQuote row.record}:"

/-- Go's `partFence` (`sub_owner.go:146-152`), which also distinguishes a same-head return. -/
def partFence (parts : List Task) : String :=
  String.join (parts.map fun p =>
    s!"{goQuote p.id}:{p.pass}:{goQuote p.passedHead}:{goQuote p.bound.child}:{p.bound.reportRevision};")

def inputsDone (tasks : List Task) (t : Task) : Bool :=
  t.needs.all fun id => (taskOf tasks id).2 && inputDone (taskOf tasks id).1

def joinedCurrent (tasks : List Task) (t : Task) : Bool := Id.run do
  let (inputs, ready) := joinInputs tasks t
  if !ready then
    return false
  for «in» in inputs do
    if headOf t.joinedInputs «in».key != «in».head && t.joinedHead != «in».head then
      return false
  return true

/-- Go's `ownHeadCovered`: an ancestry read of `t`'s joined head, the head of its last own pass, stands. Only that
read says which inputs the head holds: a pass carries its join's inputs to its new head unread (`passAttested`), and a
pull request merged at that head proves where the branch stood, not what it holds, so it is no proof
(cybermonklabs/legion#9982, model first: the core's `attest.go` follows). -/
def ownHeadCovered (t : Task) : Bool :=
  t.joinedHead != "" && headOf t.joinedInputs ("head:" ++ t.id) == t.joinedHead

/-- Go's `attestationCovered` (`workflow/attest.go:1444–1449`). -/
def attestationCovered (s : State) (t : Task) (place : Int64) (id : String) : Bool :=
  let (input, _) := taskOf s.tasks id
  let (a, ok) := evidenceOf s.evidence id t.id place
  ok && input.passedHead != "" && (id == t.id || inputPassed input) &&
    a.sourceHead == input.passedHead && a.verdict == VerdictPass && a.readHead != ""

def attesterCovered (s : State) (t : Task) : Bool := Id.run do
  let mut p : Int64 := 1
  for _ in t.line do
    if isStepPlace t p then
      for id in attestedInputs s t p do
        if !attestationCovered s t p id then
          return false
    p := p + 1
  return true

def attestedTargets (s : State) (t : Task) : List String := Id.run do
  let mut inputs := []
  let mut place : Int64 := 1
  for _ in t.line do
    for id in attestedInputs s t place do
      if !inputs.contains id then inputs := inputs ++ [id]
    place := place + 1
  return inputs

/-- One pass of Go's `for grew` loop in `taskAttested`: `none` where an attester it reaches is not
covered, else the ids required gains and whether it grew. -/
def attestedPass (s : State) (required : List String) : Option (List String × Bool) := Id.run do
  let mut required := required
  let mut grew := false
  for attester in s.tasks do
    let inputs := attestedTargets s attester
    if !inputs.any (fun id => required.contains id) then
      continue
    if !attesterCovered s attester then
      return none
    for id in inputs do
      if !required.contains id then
        required := required ++ [id]
        grew := true
  return some (required, grew)

def growAttested (s : State) : Nat → List String → Bool
  | 0, _ => true
  | fuel + 1, required =>
    match attestedPass s required with
    | none => false
    | some (required, grew) => if grew then growAttested s fuel required else true

def taskAttested (s : State) (task : String) : Bool :=
  growAttested s (s.tasks.length + 1) [task]

/-- Go's `visit` of `reads`, over the ids seen. -/
def visitReads (tasks : List Task) («to» : String) : Nat → String → List String → Bool × List String
  | 0, _, seen => (false, seen)
  | fuel + 1, id, seen =>
    if id == «to» then (true, seen)
    else if seen.contains id then (false, seen)
    else
      let seen := seen ++ [id]
      let (t, ok) := taskOf tasks id
      if !ok then (false, seen)
      else t.needs.foldl (fun (found, seen) need => if found then (true, seen) else visitReads tasks «to» fuel need seen)
        (false, seen)

def reads (tasks : List Task) («from» «to» : String) : Bool :=
  (visitReads tasks «to» ((tasks.map fun u => u.needs.length).sum + 2) «from» []).1

/-- A merge only asks for attestation evidence for inputs it reads (`workflow/attest.go:1451–1466`). -/
def gateAttestationsCovered (s : State) (merger : Task) : Bool :=
  s.tasks.all fun attester =>
    (List.range attester.line.length).all fun i =>
      let place := Int64.ofNat (i + 1)
      !isStepPlace attester place || (attestedInputs s attester place).all fun id =>
        !reads s.tasks merger.id id || attestationCovered s attester place id

/-- A passed, non-merging input with a head can proceed at this gate before its own
co-read attestation closes (`workflow/attest.go`, `gateInputReady`). -/
def gateInputReady (t : Task) : Bool :=
  inputDone t || (t.state == TaskPassed && t.passedHead != "" && !merges t)

def gateInputsReady (tasks : List Task) (t : Task) : Bool :=
  !tasks.any (fun u =>
    (u.partOf != "" && !inputDone u && partOf tasks t.id tasks.length u) ||
    (u.id != t.id && !gateInputReady u && reads tasks t.id u.id))

def readInputsReady (s : State) (t : Task) : Bool :=
  if waitsAtMergeGate t then gateInputsReady s.tasks t else inputsDone s.tasks t

/-- The current plan still names this input at the attester's recorded step. -/
def attestationNamed (tasks : List Task) (a : Attestation) : Bool :=
  let (attester, found) := taskOf tasks a.attester
  found && (plannedAttestedInputs tasks attester a.position).contains a.task

theorem implementationInputs_congr_needs {tasks : List Task} {t u : Task} (h : t.needs = u.needs) :
    implementationInputs tasks t = implementationInputs tasks u := by
  unfold implementationInputs needsFuel
  rw [h]

/-- The found attester with the same resolved inputs names the same task. -/
theorem attestationNamed_congr {tasks tasks' : List Task} (a : Attestation)
    (hfound : (taskOf tasks a.attester).2 = (taskOf tasks' a.attester).2)
    (hinputs : attestedInputs { (default : State) with tasks := tasks, attests := true }
        (taskOf tasks a.attester).1 a.position =
      attestedInputs { (default : State) with tasks := tasks', attests := true }
        (taskOf tasks' a.attester).1 a.position) :
    attestationNamed tasks a = attestationNamed tasks' a := by
  rcases h₁ : taskOf tasks a.attester with ⟨t, found⟩
  rcases h₂ : taskOf tasks' a.attester with ⟨t', found'⟩
  simp only [h₁, h₂] at hfound hinputs
  change plannedAttestedInputs tasks t a.position = plannedAttestedInputs tasks' t' a.position at hinputs
  simp only [attestationNamed, h₁, h₂, hfound, hinputs]

def containsAttestationHeads (s : State) (t : Task) : Bool := Id.run do
  let inputs := implementationInputs s.tasks t
  for a in s.evidence do
    if !inputs.contains a.task || a.verdict != VerdictPass || reads s.tasks a.attester t.id ||
        !attestationDeclared s a || !attestationNamed s.tasks a then
      continue
    let (input, ok) := taskOf s.tasks a.task
    if !ok || input.passedHead != a.sourceHead then
      continue
    let key := s!"attestation:{a.task}:{a.attester}:{a.position}"
    if t.joinedHead != a.readHead && headOf t.joinedInputs key != a.readHead then
      return false
  return true

/-- Go's `neededAttestationHeads`, main's `record.StoredPlan.NeededAttestationHeads` (`record/attestations.go:207-224`
at 22fa0ba1): the heads at which `t`'s implementation inputs passed their attestation by an attester that does not
read `t`, each under its key `attestation:<input>:<attester>:<position>`, in key order: the inputs whose heads
`containsAttestationHeads` asks `t`'s join to hold. -/
def neededAttestationHeads (s : State) (t : Task) : List Input := Id.run do
  let inputs := implementationInputs s.tasks t
  let mut heads : List Input := []
  for a in s.evidence do
    if !inputs.contains a.task || a.verdict != VerdictPass || reads s.tasks a.attester t.id ||
        !attestationDeclared s a || !attestationNamed s.tasks a then
      continue
    let (input, ok) := taskOf s.tasks a.task
    if !ok || input.passedHead != a.sourceHead then
      continue
    heads := putInput heads { key := s!"attestation:{a.task}:{a.attester}:{a.position}", head := a.readHead }
  return heads

/-- Go's `readInputs`, main's `record.StoredPlan.ReadInputs` (`record/attestations.go:166-176` at 22fa0ba1): what an
ancestry read of `t`'s own head compares with it, the inputs its join takes now and the heads at which its inputs were
attested (`neededAttestationHeads`), in key order; not ready while an input is running. -/
def readInputs (s : State) (t : Task) : List Input × Bool := Id.run do
  let (inputs, ready) := joinInputs s.tasks t
  if !ready then
    return ([], false)
  let mut inputs := inputs
  if subOwnerTask t then
    let (_, read, ready) := partsOf s.tasks t.id
    if !ready then return ([], false)
    for p in read.inputs do
      inputs := putInput inputs p.input
  for «in» in neededAttestationHeads s t do
    inputs := putInput inputs «in»
  return (inputs, true)

/-- Go's `readStands`, main's `record.StoredPlan.ReadStands` (`record/attestations.go:178-188` at 22fa0ba1): a read of
`t`'s own current head stands for the inputs `t` needs now. The read covered the joined head (`ownHeadCovered`), and
the inputs it compared (`readCompared`, main's `read:<task>`) are the inputs `t` needs now (`readInputs`), which are
ready. A read answers only for the inputs it compared: where they change, an input passed again or an attestation
added, the read no longer stands, and the head is read again (`queueAttestationRead`); no task is finished
(`passedHeadCurrent`) or returned (`readLacksInput`) on the old answer (cybermonklabs/legion#9982 at 22fa0ba1,
`workflow/attestation.go:220-229`, `:246-253`, `:1009-1012`). -/
def readStands (s : State) (t : Task) : Bool :=
  (readInputs s t).2 && ownHeadCovered t && t.readComparedKnown && t.readCompared == (readInputs s t).1

/-- Go's `carriedTo`: a pass at `head` stands at the head `t`'s own pull request holds: `head` is that head, or only
merges of main lead from `head` to it, whatever they change, as Dispatch answered the read of the pair (each pass, the
owner's acceptance included, carries across a merge of main). The merge's gate reads it at `t`'s joined head
(`passedHeadCurrent`), and the settle reads it at a review's approved head (`settleAttestations`, `Step.lean`). -/
def carriedTo (t : Task) (head : String) : Bool :=
  head == t.pullHead || head != "" && t.forward == ({ «from» := head, to := t.pullHead, carries := true } : Forward)

/-- Go's `movedFrom`: a pass at `head` went stale: `t`'s own pull request is open at another head, and Dispatch answered
the read of the pair that a commit other than a merge of main leads there (such a commit makes the pass stale, so its
step runs again). -/
def movedFrom (t : Task) (head : String) : Bool :=
  t.pullState == PullRequestOpen && head != "" && head != t.pullHead &&
    t.forward == ({ «from» := head, to := t.pullHead, carries := false } : Forward)

/-- Go's `forwardDue`: a pass at `head` waits for the read of whether only merges of main lead from `head` to the head
`t`'s open pull request holds: the pull request stands at another head, and no answer names that pair. -/
def forwardDue (t : Task) (head : String) : Bool :=
  t.pullState == PullRequestOpen && head != "" && head != t.pullHead &&
    (t.forward.«from» != head || t.forward.to != t.pullHead)

/-- Go's `readForward`: the read of whether only merges of main lead from `head` to the head `t`'s own pull request
holds, asked once in a step. -/
def readForward (st : Stepping) (t : Task) (head : String) : Stepping :=
  let read : ReadForward := { task := t.id, «from» := head, to := t.pullHead }
  if st.effects.any (fun e => e.kind == EffectReadForward && e.forward == read) then st
  else (emit st { (default : Effect) with kind := EffectReadForward, forward := read }).2

/-- Go's `passedHeadCurrent`: `t`'s final head, the head of its last own-step pass, is current: a read of it stands for
the inputs `t` needs now (`readStands`), and its pull request, where it has one, stands at that head or at a later head
to which only merges of main lead from it (`carriedTo`). -/
def passedHeadCurrent (s : State) (t : Task) : Bool :=
  t.joinedHead != "" && (t.pullState == "" || carriedTo t t.joinedHead) && readStands s t

/-- Go's `lackingInputs`, main's `lackingInputs` (`workflow/attestation.go:830-840` at 22fa0ba1): each input `t`'s read
compares (`readInputs`) that its head does not contain, neither its joined head nor held under its key, in key order;
what the start of a returned task names for its implementer to merge. -/
def lackingInputs (s : State) (t : Task) : List Input :=
  (readInputs s t).1.filter fun «in» => headOf t.joinedInputs «in».key != «in».head && t.joinedHead != «in».head

/-- Go's `readLacksInput`: `t` implements, its needs are done, a read of its own current head stands for the inputs it
needs now (`readStands`), and that read lacks one of them: one its join takes now (`joinedCurrent`), or the head at
which an input was attested by an attester that does not read `t` (`containsAttestationHeads`). The head cannot
change, so no read of it says otherwise: the settle returns `t` to its last implementation step (`returnLacking`,
`Step.lean`), unless it stands as on main (LEGION's decision of 2026-12-16 22:36Z, INFRA-3570; main's
`workflow/attestation.go:216-229` at 22fa0ba1). -/
def readLacksInput (s : State) (t : Task) : Bool :=
  implements t && readInputsReady s t && readStands s t &&
    (!joinedCurrent s.tasks t || !containsAttestationHeads s t)

/-- Go's `unreadable`, main's (`workflow/attestation.go:1037-1054` at 22fa0ba1): the read of `t`'s head is due but can
never be asked: its needs are done and its join is ready (`readInputs`), no read of its own current head stands for
the inputs it needs now (`readStands`), and no run of `t` at its place stands (`latestRunAt`). `State.runs` holds the
runs of the issue's current generation alone, so a task a re-admission carried into a new generation, its place and
joined head with it, has none, and the read of its head names that run's entry (`queueAttestationRead`). While an
input `t` reads through an attester still runs, its join is not ready and `t` waits. The settle's last pass returns
such a task that implements, passed or waiting for attestation at the merge's gate, to its last implementation step
through the ordinary start (LEGION's decisions of 2026-12-17 06:33Z and 08:05Z), and rejoins such a task that
implements nothing, passed or waiting at the gate (`rejoinAttester`, 08:05Z; main's `:800-804`), unless it stands as on
main (`returnLacking`, `Step.lean`). INFRA-3570. -/
def unreadable (s : State) (t : Task) : Bool :=
  readInputsReady s t && (readInputs s t).2 && !readStands s t && !(latestRunAt s.runs t.id t.«at»).2

/-- Go's `queueAttestationRead`, main's (`workflow/attestation.go:1003-1027` at 22fa0ba1): the ancestry read of `t`'s
head, asked where its needs are done and no read of its own current head stands for the inputs it needs now
(`readStands`), once in a step. A head is read once for those inputs: a read that stands answers for them, whether it
found every one or lacks one (`readLacksInput`). The read names the entry of `t`'s run at its place; where the current
generation holds none, no read is asked (`unreadable`). -/
def queueAttestationRead (st : Stepping) (s : State) (t : Task) (atMergeGate : Bool := false) : Stepping :=
  if !atMergeGate && !inputsDone s.tasks t || readStands s t then st
  else
    let (run, ok) := latestRunAt s.runs t.id t.«at»
    if !ok then st
    else
      let read : ReadInputs := { task := t.id, attempt := t.joinAttempt, position := t.«at», entry := run.entry }
      if st.effects.any (fun e => e.kind == EffectReadInputs && e.inputs == read) then st
      else (emit st { (default : Effect) with kind := EffectReadInputs, inputs := read }).2

def queueGateAttestationRead (st : Stepping) (s : State) (t : Task) : Stepping :=
  queueAttestationRead st s t true

def doneTasks (tasks : List Task) : Nat := Id.run do
  let mut n := 0
  for t in tasks do
    if t.state == TaskDone then
      n := n + 1
  return n

/-- Go's `verifyingWaits`: the tasks that wait for a verifying (`WaitVerifying`), which the settle's loop reads beside
`doneTasks` (`settleRounds`, `Step.lean`). -/
def verifyingWaits (tasks : List Task) : Nat := Id.run do
  let mut n := 0
  for t in tasks do
    if t.wait == WaitVerifying then
      n := n + 1
  return n

/-- One pass of Go's `for` loop in `finishAttested`. -/
def finishPass (st : Stepping) : Stepping := Id.run do
  let round := st.s
  let mut st := st
  for t in round.tasks do
    if !implements t || !stepsPassed t then
      continue
    for a in round.evidence do
      if a.task == t.id && a.sourceHead == t.passedHead && a.verdict == VerdictPass &&
          attestationNamed round.tasks a && attestationDeclared round a then
        st := tellInputHead st t.id t.passedHead "passed" a.readHead
  let mut i := 0
  for t in round.tasks do
    if t.state != TaskPassed then
      i := i + 1
      continue
    st := queueAttestationRead st round t
    if !inputsDone round.tasks t || !joinedCurrent round.tasks t || !taskAttested round t.id ||
        !attesterCovered round t || !containsAttestationHeads round t || !passedHeadCurrent round t then
      i := i + 1
      continue
    let done := st.s.tasks.getD i default
    st := { st with s.tasks := putTask st.s.tasks i { done with state := TaskDone, wait := "" } }
    i := i + 1
  return st

def finishRounds : Nat → Stepping → Stepping
  | 0, st => st
  | fuel + 1, st =>
    let round := st.s
    let st := finishPass st
    if doneTasks st.s.tasks == doneTasks round.tasks then st else finishRounds fuel st

def finishAttested (st : Stepping) : Stepping :=
  finishRounds (st.s.tasks.length + 1) st

def doneState (s : State) (t : Task) : TaskState :=
  if s.attests && !merges t && !noWork s.tasks t then TaskPassed else TaskDone

/-- The merge gate and whether its ancestry read is due (`workflow/attest.go`,
`MergeGateJudgement`). Direct inputs can allow a read before transitive inputs are ready. -/
def mergeGateJudgement (s : State) (id : String) : Bool × Bool :=
  let (t, found) := taskOf s.tasks id
  if !found || !merges t then (false, false)
  else
    let ready := gateInputsReady s.tasks t
    let merged := onMain t
    let read := !merged && !readStands s t && (ready || inputsDone s.tasks t)
    (ready && !auxiliaryPending s t.id 0 && !t.mergeWaitsForReport && (merged ||
      (passedHeadCurrent s t && joinedCurrent s.tasks t &&
        gateAttestationsCovered s t && containsAttestationHeads s t)), read)

def mergeAttested (st : Stepping) (ti : Nat) : Bool × Stepping :=
  let finished := finishAttested st
  let t := finished.s.tasks.getD ti default
  let (ready, read) := mergeGateJudgement finished.s t.id
  (ready, if read then queueGateAttestationRead finished finished.s t else finished)

/-- Go's `waitAttestation`: the task waits for its attestation. It withdraws the starts still owed at its place and
role (entry superseded), as `enter`'s busy branch and `awaitAgent` do before a wait, since a wait's release owes a
fresh entry (LEGION, 2026-12-16 17:05Z, on INFRA-6532's finding that an owed start outlived the occupant this
forgets), then forgets the task's occupant. -/
def waitAttestation (st : Stepping) (ti : Nat) : Stepping :=
  let t := st.s.tasks.getD ti default
  if t.wait != WaitAttestation then
    let st := mootOwed st (fun o => !o.auxiliary && o.task == t.id && o.place == t.«at» &&
      o.role == (stepAt t t.«at»).1.role) Core.EntrySuperseded
    let st := forgetRunningAgent st t.id
    { st with s.tasks := putTask st.s.tasks ti { t with wait := WaitAttestation } }
  else st

/-- Go's `ownPull`: the pull request of `t`'s own branch, which a review round counted on `t` reads.
It follows `returnAttested` in `attest.go`, whose copy is in `Step.lean`. -/
def ownPull (t : Task) : PullRequest :=
  { (default : PullRequest) with state := t.pullState, head := t.pullHead, mergeForward := t.pullMergeForward }

/-- Go's `stepHead`: the head a step's pass names, its row's commit or, at a review, the approved head; where neither
names one, the head of the task's own pull request. -/
def stepHead (t : Task) (step : LineStep) (row : Row) : String := Id.run do
  let mut head := row.commit
  if step.phase == Reviewing && row.decision.state == DecisionApproved then
    head := row.decision.head
  if head == "" && t.pullState != "" then
    head := t.pullHead
  return head

/-- Go's `acceptedHead`: the head the owner's sign-off names, read as the engine's sign-off reads it: from the report of
the step it accepts (the step before the acceptance, the engine's `acceptedRoleOn`), that row's commit or, at a review,
the approved head, else the head of the task's own pull request; at an acceptance that is the task's first step, the
pull request's head alone. The acceptance's own row, the sign-off (the loader's `signOffRows`), names no head. -/
def acceptedHead (rows : List Row) (t : Task) : String :=
  if 1 < t.«at» then
    stepHead t (stepAt t (t.«at» - 1)).1 (rowAt rows t.id (t.«at» - 1) (stepAt t (t.«at» - 1)).1.role)
  else if t.pullState != "" then t.pullHead
  else ""

/-- Go's `namedHead`: the head a pass names, `acceptedHead` at an acceptance, else `stepHead` of the step and its row. -/
def namedHead (rows : List Row) (t : Task) (step : LineStep) (row : Row) : String :=
  if step.phase == Accepting then acceptedHead rows t else stepHead t step row

/-- Go's `passHead`: the head `passAttested` records of a pass, `namedHead`; and, last, at the owner's sign-off of a
task that implements nothing (its acceptance, `Accepting`) where `namedHead` names none, what the task joined, its
joined head: the head the end of its join recorded (the engine's `taskJoined`), its needs' merged work, or the base
head its branch started at where the join merged nothing in (LEGION, 2026-12-20 04:37:26Z, INFRA-6532). So the order
at the sign-off is the engine's: the accepted step's commit or approved head, else the pull request's head, else the
joined head. A planner names no commit, and such a task has no pull request where its branch holds nothing its base
lacks, so `namedHead` is empty there. The joined head never replaces a head `namedHead` names
(`SignOffJoined.lean`, `Faults/SignOffJoinedReplaces.lean`). -/
def passHead (rows : List Row) (t : Task) (step : LineStep) (row : Row) : String :=
  if namedHead rows t step row == "" && step.phase == Accepting && !implements t then t.joinedHead
  else namedHead rows t step row

def passAttested (st : Stepping) (ti : Nat) : Bool × Stepping := Id.run do
  let mut st := st
  let mut t := st.s.tasks.getD ti default
  let lastStep := isStepPlace t t.«at» && !isStepPlace t (t.«at» + 1)
  let implemented := t.«at» == lastImplementation t
  let mut changed := t.wait != ""
  if st.s.attests && isStepPlace t t.«at» && t.wait != WaitAttestation && (implemented || lastStep) then
    let step := (stepAt t t.«at»).1
    let row := rowAt st.s.rows t.id t.«at» step.role
    let head := passHead st.s.rows t step row
    -- The loader's ancestry fact is about the passed head it read (WF-OM1): a new passed head drops it (INFRA-6532,
    -- ProgressProof's control_flag_outlives_head).
    if implemented || !implements t then
      t := { t with passedHead := head, passedHeadOnMain := t.passedHeadOnMain && head == t.passedHead }
    t := { t with joinedHead := head }
    changed := true
  if st.s.attests && merges t && lastStep && t.«at» < Int64.ofNat t.line.length then
    st := { st with s.tasks := putTask st.s.tasks ti t }
    let (attested, st') := mergeAttested st ti
    st := st'
    if !attested then
      return (true, waitAttestation st ti)
    t := st.s.tasks.getD ti default
    changed := t.wait != ""
  if changed then
    t := { t with wait := "" }
    st := { st with s.tasks := putTask st.s.tasks ti t }
  return (false, st)

def firstAttesting (t : Task) : Int64 := Id.run do
  let mut p : Int64 := 1
  for step in t.line do
    if step.attests then
      return p
    p := p + 1
  return 1

end Workflow
