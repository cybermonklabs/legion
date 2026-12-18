import Cores.Workflow.Stepping
import Cores.Workflow.GoText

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
/-- The wait of a task held at its merge's gate (`passAttested`), and since LEGION's decision of 2026-12-18 03:18Z only
that. -/
def WaitAttestation : String := "attestation"

/-- The wait of an attester whose attestation returned inputs to their implementation (`returnAttested`): it waits
until each input it returned passed again, then joins again (R7, R24). LEGION's decision of 2026-12-18 03:18Z: two wait
kinds, so `WaitAttestation` names the merge's gate alone. -/
def WaitReturned : String := "returned"

/-- `t` waits for attestation of either kind: at its merge's gate or for the inputs it returned. Every reader of the
wait reads both kinds, as each read the one kind before LEGION's decision of 2026-12-18 03:18Z, but `gatedPassed`, which
reads the gate alone. -/
def waitsAttestation (t : Task) : Bool :=
  t.wait == WaitAttestation || t.wait == WaitReturned

def EffectTell : EffectKind := "tell"
def EffectLateReview : EffectKind := "late_review"
def EffectReadInputs : EffectKind := "read_attestations"
def EffectJoin : EffectKind := "join"

def ToldInputHead : String := "attestation-input-told"

def MergeForward.asked (m : MergeForward) : String :=
  if m.role == "" then Implementer else m.role

def implements (t : Task) : Bool :=
  t.line.any fun step => step.implements

def merges (t : Task) : Bool :=
  t.line.any fun step => step.phase == Merging

def stepsPassed (t : Task) : Bool :=
  t.state == TaskPassed || t.state == TaskVerifying || t.state == TaskDone

def isDone (t : Task) : Bool :=
  t.state == TaskVerifying || t.state == TaskDone

/-- Go's `gatedPassed`: `t` merges, runs, and waits for attestation at its last step's place: each of its steps passed
and only its merge's gate holds it (LEGION's decisions of 2026-12-18 02:08Z and 03:12Z). LEGION's words: a task waiting
at its merge's gate has its last step's row completed and, where that step attests, not failed and with no request for
changes (an implementer's verdict is no judgement of its own work, so rule 17 moves it as it stands). The copy and the Go
read the task alone; `GatedRows.gated_row` proves, over every event, that every task the copy holds at its gate has that
row. -/
def gatedPassed (t : Task) : Bool :=
  merges t && t.state == TaskRunning && t.wait == WaitAttestation && isStepPlace t t.«at» &&
    !isStepPlace t (t.«at» + 1)

/-- Go's `inputPassed`: `t`'s steps passed (`stepsPassed`), or it waits at its merge's gate having passed them all
(`gatedPassed`), LEGION's decision of 2026-12-18 02:08Z: a task that needs it may join it and an attester may cover it.
Exactly `joinInputs`, `completionInputs`, `attesterCovered`, `revocable` and `standsOnMain` read it; every other reader
of `stepsPassed` reads `stepsPassed`. -/
def inputPassed (t : Task) : Bool :=
  stepsPassed t || gatedPassed t

/-- Go's `onMainByOwnPullRequest`: `t`'s own pull request merged to main, whoever merged it: merged (`PullState`), and
not into another issue's branch (`PullMergedIntoIssueBase`, which the engine decides when it records the merge), which
is no merge of the task's work. Since LEGION's decision of 2026-12-17 23:45Z it is no longer what "on main" means
(`onMain`): only a move into the task's merge reads it, as the merge already made that the move takes (`takeMerge`,
LEGION's 23:11Z rule that the core decides each merge from that task's own pull request). -/
def onMainByOwnPullRequest (t : Task) : Bool :=
  t.pullState == PullRequestMerged && !t.pullMergedIntoIssueBase

/-- Go's `onMain`: `t`'s work is already on main: its own pull request merged to main (`onMainByOwnPullRequest`: not
into another issue's branch), or its last passed head is an ancestor of the head of the issue's base branch
(`passedHeadOnMain`, the fact the loader reads with each task from the engine's ancestry read). LEGION's decisions of
2026-12-17 23:45Z and 2026-12-18 00:51Z (R7: "a task whose work is already on main does not return: it merged by
itself, or a person merged it outside Legion's merge"): a squash merge leaves the passed head off main, so the merged
own pull request counts on its own. The one "on main" predicate: `revocable`, `standsOnMain`, the merge's gate,
`onMainFailure`, `returnsLacking` and `rejoinsUnread` read it. -/
def onMain (t : Task) : Bool :=
  onMainByOwnPullRequest t || t.passedHeadOnMain

/-- Go's `revocable`: an input a failure sends back to its last implementation step: its steps passed, or it waits at
its merge's gate having passed them (`inputPassed`, LEGION's decision of 2026-12-18 02:08Z), and its work is not on main
(`onMain`, LEGION's decision of 2026-12-17 23:45Z). -/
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

def lastImplementation (t : Task) : Int64 := Id.run do
  let mut p := Int64.ofNat t.line.length
  for step in t.line.reverse do
    if step.implements then
      return p
    p := p - 1
  return 0

def attestedInputs (s : State) (t : Task) (place : Int64) : List String :=
  if !s.attests then []
  else
    let (step, ok) := stepAt t place
    if !ok || !step.attests then []
    else if implements t then
      if place < lastImplementation t then [] else [t.id]
    else implementationInputs s.tasks t

def putInput (inputs : List Input) («in» : Input) : List Input :=
  put inputs «in» fun x y => compare x.key y.key

def joinInputs (tasks : List Task) (t : Task) : List Input × Bool := Id.run do
  let mut inputs : List Input := []
  for id in t.needs ++ implementationInputs tasks t do
    let (need, ok) := taskOf tasks id
    if !ok || !inputPassed need || need.passedHead == "" then
      return ([], false)
    inputs := putInput inputs { key := id, head := need.passedHead }
    if t.needs.contains id && need.joinedHead != "" && need.joinedHead != need.passedHead then
      inputs := putInput inputs { key := "work:" ++ id, head := need.joinedHead }
  return (inputs, true)

def completionInputs (s : State) (t : Task) (place : Int64) : List Input × Bool := Id.run do
  let mut inputs : List Input := []
  if implements t then
    for «in» in t.joinedInputs do
      if !("attestation:".toList.isPrefixOf «in».key.toList) && !("head:".toList.isPrefixOf «in».key.toList) then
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
def staleReadWords : String := "the ancestry read belongs to another entry, attempt or source head; nothing was recorded"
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

/-- The inputs a failure at `t`'s place fails once the attestations `kept` are kept: its evidence of the run's entry
`entry` and `t`'s join attempt with verdict fail, as `returnAttested` reads it after the report. -/
def failedOnceKept (s : State) (t : Task) (entry : Int64) (kept : List Attestation) : List String :=
  failedInputs { s with evidence := kept.foldl putAttestation s.evidence } t t.«at» entry

/-- Go's `onMainFailure`: `t` implements nothing, its failure fails at least one input once `kept` is kept, and every
input it fails is on main (`onMain`, LEGION's decision of 2026-12-17 23:45Z). Such a failure is main's: no return can
take that work back, so the report is refused (FAILED_INPUTS_ON_MAIN), recording nothing. -/
def onMainFailure (s : State) (t : Task) (entry : Int64) (kept : List Attestation) : Bool :=
  let failed := failedOnceKept s t entry kept
  !implements t && !failed.isEmpty && failed.all fun id => onMain (taskOf s.tasks id).1

def attestationOf (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) (current late : Bool) :
    List Attestation × String × String := Id.run do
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
  else if inputs.length == 0 && !(stepAt t t.«at»).1.implements || late then
    return ([], "", "")
  else if t.wait != "" then
    return ([], "ATTESTATION_WAITING", attestationWaitingWords)
  let (expected, ready) := completionInputs s t t.«at»
  if !ready then
    return ([], "ATTESTATION_INPUT_RUNNING", inputRunningWords)
  let read := r.read
  let proved := read.head != ""
  if proved && (read.task != t.id || read.position != t.«at» || read.entry != entry.entry || read.entry != r.entry ||
      read.attempt != t.joinAttempt || read.head != r.commit || read.inputs != expected) then
    return ([], "ATTESTATION_STALE_READ", staleReadWords)
  for «in» in expected do
    if r.commit == "" || !(r.commit == «in».head || t.joinedHead == r.commit && headOf t.joinedInputs «in».key == «in».head ||
        proved) then
      return ([], "ATTESTATION_OLD_HEAD", oldHeadWords r.commit «in».key «in».head)
  let kept := attestationsKept s t row entry r
  if onMainFailure s t entry.entry kept then
    return ([], "FAILED_INPUTS_ON_MAIN", onMainWords t.id (failedOnceKept s t entry.entry kept))
  return (kept, "", "")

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
    if place == 0 then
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

/-- Go's `standsOnMain`: `t`'s steps passed, or it waits at its merge's gate having passed them (`inputPassed`,
LEGION's decision of 2026-12-18 02:08Z), and its work is on main (`onMain`, LEGION's decision of 2026-12-17 23:45Z),
whoever merged it. No return can bring an input its head lacks (`revocable` is false), and it holds no task that needs
it nor the merge's gate (`inputDone`), so the issue reaches verifying, whose checks raise a defect of main's. It is
done only as any task is, through `finishAttested` (LEGION's decision of 2026-12-16 22:42Z, INFRA-3570). -/
def standsOnMain (t : Task) : Bool :=
  inputPassed t && onMain t

/-- Go's `inputDone`: `need` holds no task that needs it, nor the merge's gate: it is done or verifying, or stands as on
main (`standsOnMain`). -/
def inputDone (need : Task) : Bool :=
  isDone need || standsOnMain need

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

def passedHeadCurrent (t : Task) : Bool :=
  t.joinedHead != "" && (t.pullState == "" || t.pullHead == t.joinedHead) && ownHeadCovered t

def attesterCovered (s : State) (t : Task) : Bool := Id.run do
  let mut p : Int64 := 1
  for _ in t.line do
    if isStepPlace t p then
      for id in attestedInputs s t p do
        let (input, _) := taskOf s.tasks id
        let (a, ok) := evidenceOf s.evidence id t.id p
        if !ok || input.passedHead == "" || id != t.id && !inputPassed input ||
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

def containsAttestationHeads (s : State) (t : Task) : Bool := Id.run do
  let inputs := implementationInputs s.tasks t
  for a in s.evidence do
    if !inputs.contains a.task || a.verdict != VerdictPass || reads s.tasks a.attester t.id then
      continue
    let (input, ok) := taskOf s.tasks a.task
    if !ok || input.passedHead != a.sourceHead then
      continue
    let key := s!"attestation:{a.task}:{a.attester}:{a.position}"
    if t.joinedHead != a.readHead && headOf t.joinedInputs key != a.readHead then
      return false
  return true

/-- Go's `readLacksInput`: `t` implements, its needs are done and its join is ready, a read of its own current head
stands (`ownHeadCovered`), and that read lacks an input `t`'s attesters need: one its join takes now (`joinedCurrent`),
or the head at which an input was attested by an attester that does not read `t` (`containsAttestationHeads`). The
head cannot change, so no read of it says otherwise: the settle returns `t` to its last implementation step
(`returnLacking`, `Step.lean`), unless it stands as on main (LEGION's decision of 2026-12-16 22:36Z, INFRA-3570). -/
def readLacksInput (s : State) (t : Task) : Bool :=
  implements t && inputsDone s.tasks t && (joinInputs s.tasks t).2 && ownHeadCovered t &&
    (!joinedCurrent s.tasks t || !containsAttestationHeads s t)

/-- Go's `unreadable`: the read of `t`'s head is due but can never be asked: its needs are done, no read of its own
current head stands (`ownHeadCovered`), and no run of `t` at its place stands (`latestRunAt`). `State.runs` holds the
runs of the issue's current generation alone, so a task a re-admission carried into a new generation, its place and
joined head with it, has none, and the read of its head names that run's entry (`queueAttestationRead`). The settle's
last pass returns such a task that implements, passed or waiting for attestation at the merge's gate, to its last
implementation step through the ordinary start (LEGION's decisions of 2026-12-17 06:33Z and 08:05Z), and rejoins such
a passed task that implements nothing (`rejoinAttester`, 08:05Z), unless it stands as on main (`returnLacking`,
`Step.lean`). INFRA-3570. -/
def unreadable (s : State) (t : Task) : Bool :=
  inputsDone s.tasks t && !ownHeadCovered t && !(latestRunAt s.runs t.id t.«at»).2

/-- Go's `queueAttestationRead`: the ancestry read of `t`'s head, asked where its needs are done and no read of its own
current head stands (`ownHeadCovered`), once in a step. A head is read once: a read that stands answers for it, whether
it found every input or lacks one (`readLacksInput`). The read names the entry of `t`'s run at its place; where the
current generation holds none, no read is asked (`unreadable`). -/
def queueAttestationRead (st : Stepping) (s : State) (t : Task) : Stepping :=
  if !inputsDone s.tasks t || ownHeadCovered t then st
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

/-- One pass of Go's `for` loop in `finishAttested`. -/
def finishPass (st : Stepping) : Stepping := Id.run do
  let round := st.s
  let mut st := st
  for t in round.tasks do
    if !implements t || !stepsPassed t then
      continue
    for a in round.evidence do
      if a.task == t.id && a.sourceHead == t.passedHead && a.verdict == VerdictPass then
        st := tellInputHead st t.id t.passedHead "passed" a.readHead
  let mut i := 0
  for t in round.tasks do
    if t.state != TaskPassed then
      i := i + 1
      continue
    st := queueAttestationRead st round t
    if !inputsDone round.tasks t || !joinedCurrent round.tasks t || !taskAttested round t.id ||
        !attesterCovered round t || !containsAttestationHeads round t || !passedHeadCurrent t then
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
  if s.attests && !merges t then TaskPassed else TaskDone

/-- Go's `mergeTaken`: `t` merges and its merge was taken: it is done or verifying (a merge ends its task, LEGION's
rule of 2026-12-17 23:11Z, the spec's R22). -/
def mergeTaken (t : Task) : Bool :=
  merges t && isDone t

/-- Go's `othersMerged`: every task of `tasks` that merges, but `t`, has merged (`isDone`). The take of `t`'s merge is
then the issue's last, and only that take moves the issue to verifying: LEGION's rule of 2026-12-17 23:11Z ("a merge
ends its task, not the issue"; "the issue goes to verifying only when each merging task has merged"), the spec's R12
and R22. A take is only of a task whose line merges; for any other the take is the issue's, as before the rule. -/
def othersMerged (tasks : List Task) (t : Task) : Bool :=
  !merges t || tasks.all fun u => u.id == t.id || !merges u || isDone u

/-- Go's `attestsInput`: a step of `w` attests the task of id `id` (`attestedInputs`). -/
def attestsInput (s : State) (w : Task) (id : String) : Bool := Id.run do
  let mut p : Int64 := 1
  for _ in w.line do
    if (attestedInputs s w p).contains id then
      return true
    p := p + 1
  return false

/-- Go's `lastStepPassed`: the merging task `n` passed its last step: its steps passed (passed, verifying or done); it
stands past its steps, at its retro or its merge; or it waits at its merge's gate (`gatedPassed`, LEGION's decisions of
2026-12-18 02:08Z and 03:12Z: its last step's row completed and, where that step attests, not failed and with no request
for changes, `GatedRows.gated_row`). -/
def lastStepPassed (n : Task) : Bool :=
  stepsPassed n || (stepAt n n.«at»).2 && !isStepPlace n n.«at» || gatedPassed n

/-- Go's `needReady`: the need `n` lets `w` start. LEGION's rule of 2026-12-17 23:11Z (item 2), the spec's R7: "Legion
starts a task when each task that it needs passed its last step. Where a task that it needs merges by itself, a task
that attests that task starts then too, and any other task starts when that merge is on main". A need that merges by
itself (`merges`) and that `w` does not attest is ready once its work is on main (`onMain`, LEGION's decision of
23:45Z); one that `w` attests, once it passed its last step (`lastStepPassed`); any other need as the engine's
`needsDone` reads it today: done, or passed on a plan that attests. -/
def needReady (s : State) (w n : Task) : Bool :=
  if merges n && !attestsInput s w n.id then onMain n
  else if merges n then lastStepPassed n
  else isDone n || s.attests && n.state == TaskPassed

/-- Go's `startsReady`: `t` waits for its needs (it stands before its first step, running, waiting for nothing, with a
line and at least one need) and each need is a task of the plan that lets it start (`needReady`). A task with no need
starts at the plan's gate, which the engine opens; this rule is the start of a task that waits for its inputs. -/
def startsReady (s : State) (t : Task) : Bool :=
  t.«at» == 0 && t.state == TaskRunning && t.wait == "" && !t.line.isEmpty && !t.needs.isEmpty &&
    t.needs.all fun id => (taskOf s.tasks id).2 && needReady s t (taskOf s.tasks id).1

/-- doc.go:569-574, the merge's gate of the task at index `ti`: "before it is read, each task whose attestation is
complete is made done, and the ancestry read T's attestation waits for is asked (read_attestations), once in a step",
so the read is asked wherever the gate is read, also where a task it reads is not done and keeps the gate shut. Model
first: LEGION ruled on 2026-12-15 (22:33Z) that the code follows doc.go here; the Go (`attest.go` `mergeAttested`)
follows this copy. Where each task the merging task reads (`reads`: its needs, directly or through others, which hold
its attested inputs) is done or stands as on main, the gate opens on the task's own coverage, or where its work is on
main (`onMain`): such a task stands as merged at its gate, also where the read of its own head lacks an input or no
read of it stands (LEGION's decision of 2026-12-17 04:13Z, the spec's R7 and R24). A task it does not read, another
merging task among them, keeps the gate shut no longer: LEGION's decision of 2026-12-17 23:45Z for several merges
(R7, R12), under which two merging tasks no longer wait for each other at their gates; "on main" is `onMain`, LEGION's
decision of 23:45Z. -/
def mergeAttested (st : Stepping) (ti : Nat) : Bool × Stepping := Id.run do
  let mut st := finishAttested st
  let t := st.s.tasks.getD ti default
  st := queueAttestationRead st st.s t
  for u in st.s.tasks do
    if u.id != t.id && reads st.s.tasks t.id u.id && !inputDone u then
      return (false, st)
  return ((onMain t || (passedHeadCurrent t && inputsDone st.s.tasks t && joinedCurrent st.s.tasks t &&
    taskAttested st.s t.id && attesterCovered st.s t && containsAttestationHeads st.s t)), st)

/-- Go's `waitAttestation`: the task waits with the wait `w`, at its merge's gate (`WaitAttestation`, `passAttested`)
or for the inputs it returned (`WaitReturned`, `returnAttested`; LEGION's decision of 2026-12-18 03:18Z). It withdraws
the starts still owed at its place and role (entry superseded), as `enter`'s busy branch and `awaitAgent` do before a
wait, since a wait's release owes a fresh entry (LEGION, 2026-12-16 17:05Z, on INFRA-6532's finding that an owed start
outlived the occupant this forgets), then forgets the task's occupant. -/
def waitAttestation (st : Stepping) (ti : Nat) (w : String := WaitAttestation) : Stepping :=
  let t := st.s.tasks.getD ti default
  if t.wait != w then
    let st := mootOwed st (fun o => o.task == t.id && o.place == t.«at» && o.role == (stepAt t t.«at»).1.role) Core.EntrySuperseded
    let st := forgetRunningAgent st t.id
    { st with s.tasks := putTask st.s.tasks ti { t with wait := w } }
  else st

/-- Go's `ownPull`: the pull request of `t`'s own branch, which a review round counted on `t` reads.
It follows `returnAttested` in `attest.go`, whose copy is in `Step.lean`. -/
def ownPull (t : Task) : PullRequest :=
  { (default : PullRequest) with state := t.pullState, head := t.pullHead, mergeForward := t.pullMergeForward }

def passAttested (st : Stepping) (ti : Nat) : Bool × Stepping := Id.run do
  let mut st := st
  let mut t := st.s.tasks.getD ti default
  let lastStep := isStepPlace t t.«at» && !isStepPlace t (t.«at» + 1)
  let implemented := t.«at» == lastImplementation t
  let mut changed := t.wait != ""
  if st.s.attests && isStepPlace t t.«at» && t.wait != WaitAttestation && (implemented || lastStep) then
    let step := (stepAt t t.«at»).1
    let row := rowAt st.s.rows t.id t.«at» step.role
    let mut head := row.commit
    if step.phase == Reviewing && row.decision.state == DecisionApproved then
      head := row.decision.head
    if head == "" && t.pullState != "" then
      head := t.pullHead
    if implemented || !implements t then
      t := { t with passedHead := head }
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

def rejoinAttester (st : Stepping) (ti : Nat) : Stepping := Id.run do
  let mut st := st
  let mut t := st.s.tasks.getD ti default
  let place := firstAttesting t
  let (step, ok) := stepAt t place
  if implements t || !ok then
    return st
  let «from» := standing t
  st := mootOwed st (fun o => o.task == t.id) Core.EntrySuperseded
  t := { t with «at» := place, state := TaskRunning, wait := WaitJoin, pass := t.pass + 1, joinAttempt := t.joinAttempt + 1 }
  st := { st with s.tasks := putTask st.s.tasks ti t }
  st := (emit st { (default : Effect) with
    kind := EffectJoin
    join := { task := t.id, attempt := t.joinAttempt, role := step.role, place, phase := step.phase, «from»,
              reason := rejoinReason } }).2
  return st

end Workflow
