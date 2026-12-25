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
def ToldGateStalled : String := "attestation-gate-stalled"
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
  stepsPassed t && !onMain t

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

def lastImplementation (t : Task) : Int64 := Id.run do
  let mut p := Int64.ofNat t.line.length
  for step in t.line.reverse do
    if step.implements then
      return p
    p := p - 1
  return 0

def stepAttestationInputs (tasks : List Task) (t : Task) (place : Int64)
    (filterInputs : List String → List String) : List String :=
  let (step, ok) := stepAt t place
  if !ok || !step.attests then []
  else if implements t then
    if place < lastImplementation t then [] else [t.id]
  else filterInputs (implementationInputs tasks t)

/-- Go's `plannedAttestedInputs` (`packages/daemon/internal/core/workflow/attest.go:336` at 6f857d22)
is the input selection read by `currentAttestationPass` at line 349. -/
def plannedAttestedInputs (tasks : List Task) (t : Task) (place : Int64) : List String :=
  stepAttestationInputs tasks t place id

def attestedInputs (s : State) (t : Task) (place : Int64) : List String :=
  if !s.attests then [] else plannedAttestedInputs s.tasks t place

theorem attestedInputs_eq (s : State) (t : Task) (place : Int64) :
    attestedInputs s t place =
      (if !s.attests then [] else
        let (step, ok) := stepAt t place
        if !ok || !step.attests then []
        else if implements t then
          if place < lastImplementation t then [] else [t.id]
        else implementationInputs s.tasks t) := rfl

def putInput (inputs : List Input) («in» : Input) : List Input :=
  put inputs «in» fun x y => compare x.key y.key

/-- The live work inputs used by coverage checks and completions, without the gate's captured join inputs. -/
def workInputs (tasks : List Task) (t : Task) : List Input × Bool := Id.run do
  let mut inputs : List Input := []
  for id in t.needs ++ implementationInputs tasks t do
    let (need, ok) := taskOf tasks id
    if !ok || !stepsPassed need || need.passedHead == "" then
      return ([], false)
    inputs := putInput inputs { key := id, head := need.passedHead }
    if t.needs.contains id && need.joinedHead != "" && need.joinedHead != need.passedHead then
      inputs := putInput inputs { key := "work:" ++ id, head := need.joinedHead }
  return (inputs, true)


/-- The join takes its live work inputs plus the attestation heads the gate captured for the join. -/
def joinInputs (tasks : List Task) (t : Task) : List Input × Bool := Id.run do
  let (inputs, ready) := workInputs tasks t
  if !ready then return ([], false)
  let mut inputs := inputs
  for «in» in t.gateSnapshot.needed do
    inputs := putInput inputs «in»
  return (inputs, true)

/-- Go's `completionInputs`: the inputs a completion of `t`'s step at `place` reads. A task that implements reads its
joined inputs but the keys of what was read of them: an attestation head (`attestation:`), the head its own read covered
(`head:`) and the digest of the inputs that read compared (`read:`), as main's `record.StoredPlan.CompletionInputs`
leaves them out (cybermonklabs/legion#9982, 22fa0ba1, `record/attestations.go:121`), and as the completion route's proof
does (`api/attestation.go`). A task that implements nothing reads its current work inputs. -/
def completionInputs (s : State) (t : Task) (place : Int64) : List Input × Bool := Id.run do
  let mut inputs : List Input := []
  if implements t then
    for «in» in t.joinedInputs do
      if !("attestation:".toList.isPrefixOf «in».key.toList) && !("head:".toList.isPrefixOf «in».key.toList) &&
          !("read:".toList.isPrefixOf «in».key.toList) then
        inputs := inputs ++ [«in»]
  else
    let (joined, ready) := workInputs s.tasks t
    inputs := joined
    if !ready then
      return ([], false)
  for id in attestedInputs s t place do
    let (input, _) := taskOf s.tasks id
    if input.passedHead == "" || id != t.id && !stepsPassed input then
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
def staleReadRemedy : String :=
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

/-- Go's `inputHeads`: each input's key at its head, in their order. -/
def inputHeads (inputs : List Input) : String :=
  "[" ++ ", ".intercalate (inputs.map fun «in» => «in».key ++ " at " ++ «in».head) ++ "]"

/-- Go's `otherStepOfEntry`: the task and the step of the run of another step than `run` whose start raised entry `e`,
the entry `r`'s claim serves: the step the route resolved for `r` (`r.task` and `r.place`) where it is not `run`'s, else,
where `e` is above 0, the run in `runs` of `r`'s claim and role at `e` whose task or place is not `run`'s (a claim that
serves no entry serves no run's); false where neither is. -/
def otherStepOfEntry (runs : List Run) (r : Report) (e : Int64) (run : Run) : String × Int64 × Bool := Id.run do
  if r.place != 0 && (r.task != run.task || r.place != run.place) then
    return (r.task, r.place, true)
  for other in runs do
    if e != 0 && other.claim == r.claim && other.role == r.role && other.entry == e &&
        (other.task != run.task || other.place != run.place) then
      return (other.task, other.place, true)
  return ("", 0, false)

/-- Go's `entryStale`: `r`'s entry, the one its claim serves, stands for no entry of `run`, the run of the step `r` is
read against: both entries are above 0, as rule 8 requires, `r`'s is not `run`'s, and it is not one below it that no
run of another step raised. -/
def entryStale (runs : List Run) (run : Run) (r : Report) : Bool :=
  r.entry != 0 && run.entry != 0 && r.entry != run.entry &&
    !(r.entry < run.entry && !(otherStepOfEntry runs r r.entry run).2.2)

/-- Go's `staleReadField`: the first field of what `r` read or serves that is not what `t`'s step attests at `r`'s
commit, `r` read against `run`. -/
def staleReadField (runs : List Run) (t : Task) (run : Run) (r : Report) (expected : List Input) : String :=
  let read := r.read
  let other := otherStepOfEntry runs r r.entry run
  if read.task != t.id then
    s!"the ancestry read is of task {read.task}, and this completion is of task {t.id}; nothing was recorded"
  else if read.position != t.«at» then
    s!"the ancestry read is of step {read.position} of task {t.id}, and the task stands at step {t.«at»}; nothing was recorded"
  else if read.entry != run.entry then
    s!"the ancestry read is of entry {read.entry}, and step {t.«at»} of task {t.id} runs at entry {run.entry}; nothing was recorded"
  else if entryStale runs run r then
    if other.2.2 then
      s!"this completion is of entry {r.entry}, the entry of the run of step {other.2.1} of task {other.1}, and step {t.«at»} of task {t.id} runs at entry {run.entry}; nothing was recorded"
    else
      s!"this completion is of entry {r.entry}, and step {t.«at»} of task {t.id} runs at entry {run.entry}; nothing was recorded"
  else if read.attempt != t.joinAttempt then
    s!"the ancestry read is of join attempt {read.attempt} of task {t.id}, and its join is at attempt {t.joinAttempt} now; nothing was recorded"
  else if read.head != r.commit then
    s!"the ancestry read is of head {read.head}, and this completion is at commit {r.commit}; nothing was recorded"
  else
    s!"the ancestry read compared the input heads {inputHeads read.inputs}, and step {t.«at»} of task {t.id} attests {inputHeads expected} now; nothing was recorded"

/-- Go's `staleReadWords`: the first field that differs (`staleReadField`), then what the worker does: where `r` is of
the run of another step than `run`'s (`otherStepOfEntry`), the route reads a retry against that step again while the
claim serves its entry, so the turn ends, as rule 9a's refusal of a report of another step says
(`notCurrentStepInstruction`); else how to retry the completion (`staleReadRemedy`). -/
def staleReadWords (runs : List Run) (t : Task) (run : Run) (r : Report) (expected : List Input) : String :=
  if (otherStepOfEntry runs r r.entry run).2.2 then
    staleReadField runs t run r expected ++ ": " ++ notCurrentStepInstruction
  else
    staleReadField runs t run r expected ++ ". " ++ staleReadRemedy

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

/-- The attestations a report at `t`'s attesting place keeps, one per input the step attests, of the run `entry` and
`t`'s join attempt, read at the report's commit: `fail` for each input it fails, else `read` for a reviewer's approval,
else `pass`. -/
def attestationsKept (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) : List Attestation := Id.run do
  let inputs := attestedInputs s t t.«at»
  let fails := r.verdict == VerdictFail ||
    r.role == Reviewer && (r.failedTasks.length > 0 || row.decision.state == DecisionChangesRequested)
  let failed := (attestationReport t.id inputs r.failedTasks fails).1
  let expected := (completionInputs s t t.«at»).1
  let mut kept : List Attestation := []
  for id in inputs do
    let mut verdict := VerdictPass
    if r.role == Reviewer && !fails then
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
  standing t == Implementing &&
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
  if proved && (read.task != t.id || read.position != t.«at» || read.entry != entry.entry || entryStale s.runs entry r ||
      read.attempt != t.joinAttempt || read.head != r.commit || read.inputs != expected) then
    return ([], "ATTESTATION_STALE_READ", staleReadWords s.runs t entry r expected)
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
    if run.task == task && run.place == place && (!ran || run.entry > found.entry) then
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

/-- Go's `inputDone`: `need` holds no task that needs it, nor the merge's gate: it is done or verifying, or stands as on
main (`standsOnMain`). -/
def inputDone (need : Task) : Bool :=
  isDone need || standsOnMain need

def inputsDone (tasks : List Task) (t : Task) : Bool :=
  t.needs.all fun id => (taskOf tasks id).2 && inputDone (taskOf tasks id).1

def joinedCurrent (tasks : List Task) (t : Task) : Bool := Id.run do
  let (inputs, ready) := workInputs tasks t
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

def attesterCovered (s : State) (t : Task) : Bool := Id.run do
  let mut p : Int64 := 1
  for _ in t.line do
    if isStepPlace t p then
      for id in attestedInputs s t p do
        let (input, _) := taskOf s.tasks id
        let (a, ok) := evidenceOf s.evidence id t.id p
        if !ok || input.passedHead == "" || id != t.id && !stepsPassed input ||
            a.sourceHead != input.passedHead || a.verdict != VerdictPass || a.readHead == "" then
          return false
    p := p + 1
  return true

/-- One pass of Go's `for grew` loop in `taskAttested`: `none` where an attester it reaches is not
covered, else the ids required gains and whether it grew. -/
def attestedPass (s : State) (required : List String) : Option (List String × Bool) := Id.run do
  let mut required := required
  let mut grew := false
  for attester in s.tasks do
    if !attester.line.any (fun step => step.attests) then
      continue
    let mut inputs := [attester.id]
    if !implements attester then
      inputs := implementationInputs s.tasks attester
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

/-- The current plan still names this input at the attester's recorded step. -/
def attestationNamed (tasks : List Task) (a : Attestation) : Bool :=
  let (attester, found) := taskOf tasks a.attester
  found && (plannedAttestedInputs tasks attester a.position).contains a.task

theorem implementationInputs_congr_needs {tasks : List Task} {t u : Task} (h : t.needs = u.needs) :
    implementationInputs tasks t = implementationInputs tasks u := by
  unfold implementationInputs needsFuel
  rw [h]

/-- The predicate depends only on the attesting task's identity, line, and resolved inputs. -/
theorem attestationNamed_congr {tasks tasks' : List Task} (a : Attestation)
    (hfound : (taskOf tasks a.attester).2 = (taskOf tasks' a.attester).2)
    (hid : (taskOf tasks a.attester).1.id = (taskOf tasks' a.attester).1.id)
    (hline : (taskOf tasks a.attester).1.line = (taskOf tasks' a.attester).1.line)
    (hinputs : implementationInputs tasks (taskOf tasks a.attester).1 =
      implementationInputs tasks' (taskOf tasks' a.attester).1) :
    attestationNamed tasks a = attestationNamed tasks' a := by
  rcases ht : taskOf tasks a.attester with ⟨t, found⟩
  rcases hu : taskOf tasks' a.attester with ⟨u, found'⟩
  simp only [ht, hu] at hfound hid hline hinputs
  have hstep : stepAt t a.position = stepAt u a.position := by unfold stepAt; rw [hline]
  have himpl : implements t = implements u := by unfold implements; rw [hline]
  have hlast : lastImplementation t = lastImplementation u := by unfold lastImplementation; rw [hline]
  have hread : plannedAttestedInputs tasks t a.position = plannedAttestedInputs tasks' u a.position := by
    unfold plannedAttestedInputs stepAttestationInputs
    rw [hstep, himpl, hlast, hid, hinputs]
  simp only [attestationNamed, ht, hu, hfound, hread]

theorem implementationInputs_congr_needs {tasks : List Task} {t u : Task} (h : t.needs = u.needs) :
    implementationInputs tasks t = implementationInputs tasks u := by
  unfold implementationInputs needsFuel
  rw [h]

/-- The predicate depends only on the attesting task's identity, line, and resolved inputs. -/
theorem attestationNamed_congr {tasks tasks' : List Task} (a : Attestation)
    (hfound : (taskOf tasks a.attester).2 = (taskOf tasks' a.attester).2)
    (hid : (taskOf tasks a.attester).1.id = (taskOf tasks' a.attester).1.id)
    (hline : (taskOf tasks a.attester).1.line = (taskOf tasks' a.attester).1.line)
    (hinputs : implementationInputs tasks (taskOf tasks a.attester).1 =
      implementationInputs tasks' (taskOf tasks' a.attester).1) :
    attestationNamed tasks a = attestationNamed tasks' a := by
  rcases ht : taskOf tasks a.attester with ⟨t, found⟩
  rcases hu : taskOf tasks' a.attester with ⟨u, found'⟩
  simp only [ht, hu] at hfound hid hline hinputs
  have hstep : stepAt t a.position = stepAt u a.position := by unfold stepAt; rw [hline]
  have himpl : implements t = implements u := by unfold implements; rw [hline]
  have hlast : lastImplementation t = lastImplementation u := by unfold lastImplementation; rw [hline]
  have hread : attestedInputs { (default : State) with tasks := tasks, attests := true } t a.position =
      attestedInputs { (default : State) with tasks := tasks', attests := true } u a.position := by
    unfold attestedInputs
    rw [hstep, himpl, hlast, hid, hinputs]
  simp only [attestationNamed, ht, hu, hfound, hread]

def merges (t : Task) : Bool :=
  t.line.any fun step => step.phase == Merging

/-- Go's `heldAttestationHeads`: `t`'s join holds each head from a passing step that the current plan
still names for the input and whose task does not read `t`. -/
def heldAttestationHeads (s : State) (t : Task) : Bool := Id.run do
  let inputs := implementationInputs s.tasks t
  for a in s.evidence do
    if !inputs.contains a.task || a.verdict != VerdictPass || reads s.tasks a.attester t.id ||
        !attestationNamed s.tasks a then
      continue
    let (input, ok) := taskOf s.tasks a.task
    if !ok || input.passedHead != a.sourceHead then
      continue
    let key := s!"attestation:{a.task}:{a.attester}:{a.position}"
    if t.joinedHead != a.readHead && headOf t.joinedInputs key != a.readHead then
      return false
  return true

/-- A task that implements or merges must hold the attestation heads from `heldAttestationHeads`.
A task that does neither is not held to those heads. The first task that implements or merges on
each path to the merge is held to them instead. This lets sibling testers finish without each
having to hold the other's head. The scope applies only to the fence, not the inputs that a read
of `t`'s head compares (`readInputs`, through `neededAttestationHeads`). -/
def containsAttestationHeads (s : State) (t : Task) : Bool :=
  !(implements t || merges t) || heldAttestationHeads s t

/-- The heads at which `t`'s implementation inputs passed attestation by a step that still attests
that input in the current plan and does not read `t`. Each head is under its key
`attestation:<input>:<attester>:<position>`, in key order. -/
def neededAttestationHeads (s : State) (t : Task) : List Input := Id.run do
  let inputs := implementationInputs s.tasks t
  let mut heads : List Input := []
  for a in s.evidence do
    if !inputs.contains a.task || a.verdict != VerdictPass || reads s.tasks a.attester t.id ||
        !attestationNamed s.tasks a then
      continue
    let (input, ok) := taskOf s.tasks a.task
    if !ok || input.passedHead != a.sourceHead then
      continue
    heads := putInput heads { key := s!"attestation:{a.task}:{a.attester}:{a.position}", head := a.readHead }
  return heads

/-- Go's `readInputs`, main's `record.StoredPlan.ReadInputs` (`record/attestations.go:166-176` at 22fa0ba1): what an
ancestry read of `t`'s own head compares with it, its current work inputs and the heads at which its inputs were
attested (`neededAttestationHeads`), in key order; not ready while an input is running. -/
def readInputs (s : State) (t : Task) : List Input × Bool := Id.run do
  let (inputs, ready) := workInputs s.tasks t
  if !ready then
    return ([], false)
  let mut inputs := inputs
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
needs now (`readStands`), and that read lacks one of them: one its join takes now (`joinedCurrent`), or a head
required by a test or review step of the current plan (`containsAttestationHeads`). The head cannot
change, so no read of it says otherwise: the settle returns `t` to its last implementation step (`returnLacking`,
`Step.lean`), unless it stands as on main (LEGION's decision of 2026-12-16 22:36Z, INFRA-3570; main's
`workflow/attestation.go:216-229` at 22fa0ba1). -/
def readLacksInput (s : State) (t : Task) : Bool :=
  implements t && inputsDone s.tasks t && readStands s t &&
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
  inputsDone s.tasks t && (readInputs s t).2 && !readStands s t && !(latestRunAt s.runs t.id t.«at»).2

/-- The run-dependent half of `queueAttestationRead`: callers check the needs and standing read first.
The Bool is true where this step has already asked, or now asks, the read. -/
def queueAttestationReadAtRun (st : Stepping) (s : State) (t : Task) : Stepping × Bool :=
  let (run, ok) := latestRunAt s.runs t.id t.«at»
  if !ok then (st, false)
  else
    let read : ReadInputs := { task := t.id, attempt := t.joinAttempt, position := t.«at», entry := run.entry }
    if st.effects.any (fun e => e.kind == EffectReadInputs && e.inputs == read) then (st, true)
    else ((emit st { (default : Effect) with kind := EffectReadInputs, inputs := read }).2, true)

/-- Go's `queueAttestationRead`, main's (`workflow/attestation.go:1003-1027` at 22fa0ba1): the ancestry read of `t`'s
head, asked where its needs are done and no read of its own current head stands for the inputs it needs now
(`readStands`), once in a step. A head is read once for those inputs: a read that stands answers for them, whether it
found every one or lacks one (`readLacksInput`). The read names the entry of `t`'s run at its place; where the current
generation holds none, no read is asked (`unreadable`). -/
def queueAttestationRead (st : Stepping) (s : State) (t : Task) : Stepping :=
  if !inputsDone s.tasks t || readStands s t then st
  else
    let (run, ok) := latestRunAt s.runs t.id t.«at»
    if !ok then st
    else
      let read : ReadInputs := { task := t.id, attempt := t.joinAttempt, position := t.«at», entry := run.entry }
      if st.effects.any (fun e => e.kind == EffectReadInputs && e.inputs == read) then st
      else (emit st { (default : Effect) with kind := EffectReadInputs, inputs := read }).2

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
      if a.task == t.id && a.sourceHead == t.passedHead && a.verdict == VerdictPass && attestationNamed round.tasks a then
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

/-- Go's `WaitsAtMergeGate`: `t` waits for attestation at its merge's gate: its line merges, its place is its last step
with a place of its line after it, and its step waits for attestation. -/
def waitsAtMergeGate (t : Task) : Bool :=
  t.wait == WaitAttestation && merges t && isStepPlace t t.«at» && !isStepPlace t (t.«at» + 1) &&
    t.«at» < Int64.ofNat t.line.length

/-- Go's `passMoved` (`settle.go`): `t`'s pass went stale: `t` passed or waits at its merge's gate
(`waitsAtMergeGate`), a read of its own joined head, the head of its last own pass, stands (`readStands`), and a commit
that is no merge of main moved its own pull request off that head (`movedFrom`), so no read of that head makes it
current (`passedHeadCurrent`) and its steps run again. -/
def passMoved (s : State) (t : Task) : Bool :=
  (t.state == TaskPassed || waitsAtMergeGate t) && readStands s t && movedFrom t t.joinedHead

def gateReadLacksHead (s : State) (t : Task) : Bool :=
  t.state == TaskRunning && t.wait == WaitAttestation && merges t && inputsDone s.tasks t && readStands s t &&
    !containsAttestationHeads s t

def gateSnapshotOf (s : State) (t : Task) (inputs : List Input) : Task :=
  let stands := ownHeadCovered t && t.readComparedKnown && t.readCompared == inputs
  let needed := inputs.filter fun «in» => "attestation:".toList.isPrefixOf «in».key.toList &&
    (!stands || headOf t.joinedInputs «in».key != «in».head && t.joinedHead != «in».head)
  let snapshot : GateSnapshot := {
    present := true
    head := t.joinedHead
    generation := s.generation
    compared := inputs
    needed := needed
  }
  { t with gateSnapshot := snapshot }

def gateSnapshot (s : State) (t : Task) : Task := Id.run do
  let (inputs, ready) := readInputs s t
  if !ready then return t
  return gateSnapshotOf s t inputs

/-- An identical captured join cannot bring in new heads while its task head and compared inputs are unchanged. -/
def gateSnapshotSame (s : State) (t : Task) : Bool := Id.run do
  if !t.gateSnapshot.present || t.joinedHead == "" || t.gateSnapshot.head != t.joinedHead ||
      t.gateSnapshot.generation != s.generation then return false
  let (inputs, ready) := readInputs s t
  if !ready then return false
  for «in» in inputs do
    if headOf t.gateSnapshot.compared «in».key != «in».head then return false
  return t.gateSnapshot.compared.length == inputs.length

def gateRejoinReason (s : State) (t : Task) : String := Id.run do
  let stands := readStands s t
  let mut heads : List String := []
  for «in» in neededAttestationHeads s t do
    if !stands || headOf t.joinedInputs «in».key != «in».head && t.joinedHead != «in».head then
      heads := heads ++ [«in».key ++ "=" ++ «in».head]
  if heads.isEmpty then return rejoinReason
  return rejoinReason ++ " Required attestation heads: " ++ String.intercalate ", " heads ++
    ". If the join conflicts, merge those heads into the task's branch and resolve the conflicts before testing."

def gateStalledNotice (s : State) (t : Task) : Notice :=
  let why := if !readStands s t then
    s!"task {t.id} of {s.issue} has no current ancestry read after its join. Check its inputs or stop the task."
  else
    let heads := ((lackingInputs s t).filter fun «in» =>
      "attestation:".isPrefixOf «in».key).map fun «in» => «in».key ++ "=" ++ «in».head
    s!"task {t.id} of {s.issue} still lacks required attestation heads after its join: inputs not contained: {String.intercalate ", " heads}. Make the task's branch contain those heads or stop the task."
  { (default : Notice) with
    to := s.owner, kind := "task-join-failed", task := t.id, place := t.«at», role := Architect, why := why }

/-- Both stall notices use the same issue, generation, task and join attempt key. -/
def tellGateNotice (st : Stepping) (t : Task) (notice : Notice) : Stepping := Id.run do
  let told : Told := { kind := ToldGateStalled, key := s!"{st.s.issue}:{st.s.generation}:{t.id}:{t.joinAttempt}" }
  if st.s.told.contains told then return st
  let st := { st with s.told := putTold st.s.told told }
  return (emit st { (default : Effect) with kind := EffectNotice, notice := notice }).2

def tellGateStalled (st : Stepping) (t : Task) : Stepping :=
  tellGateNotice st t (gateStalledNotice st.s t)

/-- The blocked-work notice reads the task's compared inputs; its caller has established that read stands. -/
def gateWorkStalledNotice (st : State) (t : Task) : Notice :=
  let heads := (t.readCompared.filter fun «in» =>
    !("attestation:".toList.isPrefixOf «in».key.toList) &&
      headOf t.joinedInputs «in».key != «in».head && t.joinedHead != «in».head).map
        fun «in» => «in».key ++ "=" ++ «in».head
  { (default : Notice) with
    to := st.owner, kind := "task-join-failed", task := t.id, place := t.«at», role := Architect,
    why := s!"task {t.id} of {st.issue} still lacks required work after its join: inputs not contained: {String.intercalate ", " heads}. Resolve the join conflict or stop the task." }

def tellGateWorkStalled (st : Stepping) (t : Task) : Stepping :=
  tellGateNotice st t (gateWorkStalledNotice st.s t)

def doneState (s : State) (t : Task) : TaskState :=
  if s.attests && !merges t then TaskPassed else TaskDone

/-- doc.go:569-574, the merge's gate of the task at index `ti`: "before it is read, each task whose attestation is
complete is made done, and the ancestry read T's attestation waits for is asked (read_attestations), once in a step",
so the read is asked wherever the gate of a task not on main is read, also where another task is not done and keeps
the gate shut. Model first: LEGION ruled on 2026-12-15 (22:33Z) that the code follows doc.go here; the Go (`attest.go`
`mergeAttested`) follows this copy. Where each other task is done or stands as on main, the gate opens on the task's own
coverage, or where its work is on main (`onMain`): such a task stands as merged at its gate, also where the read of its
own head lacks an input or no read of it stands, so its merge, the merge already made, moves the issue to verifying
(LEGION's decision of 2026-12-17 04:13Z, the spec's R7 and R24 at v104; "to main" at v105). No read of such a task is
asked at its gate: no read of its head can send merged work back (main's `mergeAttested`,
`workflow/attestation.go:867-871` at cybermonklabs/legion#9982's 22fa0ba1, read through `onMain`). -/
def mergeAttested (st : Stepping) (ti : Nat) : Bool × Stepping := Id.run do
  let mut st := finishAttested st
  let t := st.s.tasks.getD ti default
  st := if onMain t then st else queueAttestationRead st st.s t
  for u in st.s.tasks do
    if u.id != t.id && !inputDone u then
      return (false, st)
  return ((onMain t || (passedHeadCurrent st.s t && inputsDone st.s.tasks t && joinedCurrent st.s.tasks t &&
    taskAttested st.s t.id && attesterCovered st.s t && containsAttestationHeads st.s t)), st)

/-- Go's `waitAttestation`: the task waits for its attestation. It withdraws the starts still owed at its place and
role (entry superseded), as `enter`'s busy branch and `awaitAgent` do before a wait, since a wait's release owes a
fresh entry (LEGION, 2026-12-16 17:05Z, on INFRA-6532's finding that an owed start outlived the occupant this
forgets), then forgets the task's occupant. -/
def waitAttestation (st : Stepping) (ti : Nat) : Stepping :=
  let t := st.s.tasks.getD ti default
  if t.wait != WaitAttestation then
    let st := mootOwed st (fun o => o.task == t.id && o.place == t.«at» && o.role == (stepAt t t.«at»).1.role) Core.EntrySuperseded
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
