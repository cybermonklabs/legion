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

def EffectTell : EffectKind := "tell"
def EffectLateReview : EffectKind := "late_review"
def EffectReadInputs : EffectKind := "read_attestations"
def EffectJoin : EffectKind := "join"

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

def isDone (t : Task) : Bool :=
  t.state == TaskVerifying || t.state == TaskDone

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
`standsOnMain`, `onMainFailure`, `recordMergedDefects`, `returnWork`'s on-main branch, `mergedFailure`, the merge's
gate, the settle's rejoins and holds, the late review, `returnsLacking` and `rejoinsUnread`. A squash merge leaves the
passed head off main, so the merged own pull request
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
    if !ok || !stepsPassed need || need.passedHead == "" then
      return ([], false)
    inputs := putInput inputs { key := id, head := need.passedHead }
    if t.needs.contains id && need.joinedHead != "" && need.joinedHead != need.passedHead then
      inputs := putInput inputs { key := "work:" ++ id, head := need.joinedHead }
  return (inputs, true)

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

/-- Go's `receiptKey`: what a fail's row keeps of the return of it, the entry and join attempt the fail was of,
whether that fail returned the work it names, and the gap of that work as it stood then (`Task.passGap`), which no
return of this release moves (`record.Receipt` writes the same value). -/
def receiptKey (entry attempt : Int64) (returned : Bool) (gap : Int64) : String :=
  s!"{entry}:{attempt}:{if returned then "returned" else "none"}:{gap}"

/-- What a fail's `returnedFor` says of the return made for it, read against the entry and join attempt the row stands
at and the gap of the input it names: `returned` where its receipt says that fail returned the work it names,
`noReturn` where it says the fail returned nothing, and `unknown` where there is no record of it (a row a release
before the receipt's migration wrote, whose real returns left no receipt) or the receipt answers another fail or a
return that receipt never saw. Two writers leave such a value: a daemon of that release writes its own entry, attempt
and report over a row and keeps the receipt as it stands, and its rejection returns the input through that same row,
raising the task's count alone, which moves the gap. A return of this release, another attester's or a restart's,
raises the count and the shadow together and moves no gap, so the receipt stands through it. Every reading of the
receipt goes through here. -/
inductive ReturnRecord where
  | returned
  | noReturn
  | unknown
  deriving DecidableEq, Repr, Inhabited

def returnRecordOf (v : Option String) (entry attempt gap : Int64) : ReturnRecord :=
  match v with
  | none => .unknown
  | some s =>
    if s == receiptKey entry attempt true gap then .returned
    else if s == receiptKey entry attempt false gap then .noReturn
    else .unknown

/-- Legacy unknown is decided by the flag, not by the text preserved by the codec. -/
theorem unknown_receipt_keeps_legacy_read :
    let a := { (default : Attestation) with returnedValue := "é", returnedKnown := false }
    returnRecordOf a.returnedFor 1 1 0 = .unknown := by
  decide +kernel

/-- Go's `returnedFailure` (`core/workflow/attest.go` at infra-6532/t-g1-wom-p2-mig a4c2beb5): whether an input the
step at `place` of `t` failed on this attempt (`failedInputs` of `entry`) went back for that failure, which its fail
keeps the receipt of (`returnedFor`, written with the return by `returnAttested` here and by the engine's). The
receipt alone ties the return to this failure: an input that went back for an earlier review of the same task stands
passed again by the time this one reads it, at the head this one read, and carries no other mark of it. A request for
changes on GitHub beside fail evidence of a round that returned nothing therefore joins no attester again: the
evidence is GitHub's own, and the report that decided the step stands (LEGION 2026-12-21). A fail of no record
(`unknown`) reads by the rule before the receipt, where the fail evidence of this attempt alone joins the task
again. -/
def returnedFailure (s : State) (t : Task) (place entry : Int64) : Bool :=
  (failedInputs s t place entry).any fun id =>
    let (a, ok) := evidenceOf s.evidence id t.id place
    ok && returnRecordOf a.returnedFor a.entry a.attempt (taskOf s.tasks id).1.passGap != ReturnRecord.noReturn

def putAttestation (evidence : List Attestation) (a : Attestation) : List Attestation :=
  let (old, ok) := evidenceOf evidence a.task a.attester a.position
  if ok && (compare a.attempt old.attempt).then (compare a.entry old.entry) == .lt then evidence
  else put evidence a fun x y =>
    (compare x.task y.task).then <| (compare x.attester y.attester).then (compare x.position y.position)

/-- Go stamps a fail with no receipt of its own as it writes the row (`putAttestation`, which takes the input's gap):
the writer of a fail is the one that knows what the return of it did, and without the stamp the row would read as one
of no record, which joins the task again where a request for changes stands beside it (`returnedFailure`), the
reading that takes nothing back wrongly. A pass and a read return nothing and keep no receipt. The copy's
`putAttestation` is read by proofs of several other modules (the coordinator's choice of 2026-12-21), so the copy stamps here,
at each site that writes evidence through it; the rule and every state either holds are the same. -/
def stampFail (tasks : List Task) (a : Attestation) : Attestation :=
  if a.verdict == VerdictFail && a.returnedValue == "" then
    { a with returnedValue := receiptKey a.entry a.attempt false (taskOf tasks a.task).1.passGap, returnedKnown := true }
  else a

/-- The stamp writes the receipt alone: every other field of the attestation is kept. -/
@[simp] theorem stampFail_task (ts : List Task) (a : Attestation) : (stampFail ts a).task = a.task := by
  unfold stampFail; split <;> rfl
@[simp] theorem stampFail_attester (ts : List Task) (a : Attestation) : (stampFail ts a).attester = a.attester := by
  unfold stampFail; split <;> rfl
@[simp] theorem stampFail_position (ts : List Task) (a : Attestation) : (stampFail ts a).position = a.position := by
  unfold stampFail; split <;> rfl
@[simp] theorem stampFail_entry (ts : List Task) (a : Attestation) : (stampFail ts a).entry = a.entry := by
  unfold stampFail; split <;> rfl
@[simp] theorem stampFail_attempt (ts : List Task) (a : Attestation) : (stampFail ts a).attempt = a.attempt := by
  unfold stampFail; split <;> rfl
@[simp] theorem stampFail_sourceHead (ts : List Task) (a : Attestation) : (stampFail ts a).sourceHead = a.sourceHead := by
  unfold stampFail; split <;> rfl
@[simp] theorem stampFail_readHead (ts : List Task) (a : Attestation) : (stampFail ts a).readHead = a.readHead := by
  unfold stampFail; split <;> rfl
@[simp] theorem stampFail_verdict (ts : List Task) (a : Attestation) : (stampFail ts a).verdict = a.verdict := by
  unfold stampFail; split <;> rfl
@[simp] theorem stampFail_report (ts : List Task) (a : Attestation) : (stampFail ts a).report = a.report := by
  unfold stampFail; split <;> rfl

/-- Go's `markReturned` (`core/workflow/attest.go:1149`): update the receipt on the first row for `input`,
`attester` and `place` in place. The receipt names the row's entry and attempt and the input's unchanged gap. -/
def markReturned : List Attestation → List Task → String → String → Int64 → List Attestation
  | [], _, _, _, _ => []
  | a :: rest, tasks, input, attester, place =>
    if a.task == input && a.attester == attester && a.position == place then
      { a with
        returnedValue := receiptKey a.entry a.attempt true (taskOf tasks input).1.passGap
        returnedKnown := true } :: rest
    else a :: markReturned rest tasks input attester place

/-- The same first-match write as Go's `TestMarkReturnedUpdatesFirstMatchInUnsortedEvidence`. Binary insertion
would add a fifth row because its search misses the two `a` rows after `b` and `c`. -/
theorem markReturned_unsorted :
    let fail : Attestation := { (default : Attestation) with
      task := "a", attester := "m", position := 1, entry := 1, attempt := 1, verdict := VerdictFail }
    let earlier : Attestation := { (default : Attestation) with task := "b" }
    let middle : Attestation := { (default : Attestation) with task := "c" }
    let later := { fail with report := "second match" }
    let evidence := [earlier, middle, fail, later]
    let marked := { fail with returnedValue := "1:1:returned:7", returnedKnown := true }
    markReturned evidence [{ (default : Task) with id := "a", passGap := 7 }] "a" "m" 1 =
      [earlier, middle, marked, later] ∧
    putAttestation evidence marked = [marked, earlier, middle, fail, later] := by
  decide +kernel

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

/-- Go's `mergedDefectWords`: the text of the defect `recordMergedDefects` records where step `place` (`role`) of `task`
failed `failed`, whose work is already on main: it names that task and holds the step's report, its record and summary,
and says where no run of the step was open (`noRun`). -/
def mergedDefectWords (issue task : String) (place : Int64) (role failed summary record : String) (noRun : Bool) :
    String :=
  let source := if noRun then s!"record {record}, no run of the step was open" else s!"record {record}"
  s!"Step {place} ({role}) of task {task} of {issue} failed task {failed}, whose work is already on main, so no return can take it back. Its report ({source}): {summary}"

/-- Go's `ownRequestOnMainWords`: the words told the reviewer of `task`, whose own work is already on main, where a
review of the pull request `pull` at `head` requested changes: the request on GitHub decides nothing, and the verdict of
the step's completion does (INFRA-3570 spec v135, "A review round"). -/
def ownRequestOnMainWords (pull head task : String) : String :=
  s!"A review of {pull} at head {head} requested changes in task {task}'s step. Task {task}'s own work is already on main, " ++
    "and a request for changes on GitHub does not decide this step: the verdict of its completion does. A pass records nothing. " ++
    "A fail records a defect of the issue, which the issue's next change carries. Nothing was sent back."

/-- Go's `inputsRequestOnMainWords`: the words told the reviewer of `task` where a review of the pull request `pull` at
`head` requested changes and every task the request fails, `failed`, is already on main: no return can take that work
back, and the verdict of the step's completion decides what it records (`verdictOf` reads it where GitHub does not
decide). A fail that names no task fails the step's one input, so the reviewer names the tasks it fails only where the
step attests more than one. -/
def inputsRequestOnMainWords (pull head task : String) (failed : List String) : String :=
  s!"A review of {pull} at head {head} requested changes in task {task}'s step, and every task the request fails, {fmtStrings failed}, is already on main, so no return can take that work back. Nothing was sent back. " ++
    "Complete this step with your verdict: a pass records nothing, and a fail records a defect of the issue for each task it fails, which the issue's next change carries; " ++
    "name the tasks it fails where the step attests more than one."

/-- Go's `failStandsOnMainWords`: the words told the agent of `task`'s step at `head` once its fail stands because
every task it fails, `failed`, is already on main (`recordMergedDefects`): `task`'s own work where it fails `task`
alone, else the work of the tasks it fails. -/
def failStandsOnMainWords (task head : String) (failed : List String) : String :=
  if failed == [task] then
    s!"The fail of task {task}'s step at head {head} stands, and task {task}'s own work is already on main, so no return can take that work back. " ++
      "Legion recorded a defect of the issue for it, which the issue's next change carries."
  else
    s!"The fail of task {task}'s step at head {head} stands, and the work of the tasks it fails, {fmtStrings failed}, is already on main, so no return can take that work back. " ++
      "Legion recorded a defect of the issue for each, which the issue's next change carries."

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

/-- Go's `onMainFailure`: the failure names at least one task (`failed`) and every task it names is on main (`onMain`), an
implementing task failed by its own tester or reviewer included. Such a failure holds no task (R7 at INFRA-3570's spec
v129, line 72): no change of that work can answer it, so the defect the issue records of it carries it to the next change
(`recordMergedDefects`). -/
def onMainFailure (s : State) (failed : List String) : Bool :=
  !failed.isEmpty && failed.all fun id => onMain (taskOf s.tasks id).1

/-- Go's `githubDecides`: a request for changes on GitHub, or an approval there, counts in the step `t` stands at as a
verdict on the work of `tasks`: not where `t`'s own work is already on main, nor where every one of `tasks` is. The report
of the step's agent alone decides a step of work on main (INFRA-3570 spec v135, "A review round": "No review on GitHub
decides a round or passes the step"). -/
def githubDecides (s : State) (t : Task) (tasks : List String) : Bool :=
  !onMain t && !onMainFailure s tasks

/-- Go's `passedReviewHead`: the head a review step of `t` passes and ends at, from `row`, its completion, `decided`
where the decision that settles it counts (an approval at the pass, any decision at the end). Where GitHub decides the
step (`githubDecides`), the decision's head where it counts, else the report's commit. Where it does not and `t`'s own
work is not on main (an attester whose inputs are all on main), the head its review read (`joinedHead`), so a
set-aside approval's head does not leave it stuck and no head that no report read is merged: the settle sends the
review back where its pull request moved past that head (`rowLeft`). On main, the decision's head only where no report
names one, else the report's commit, which alone decides it (INFRA-3570 spec v135, "A review round"). -/
def passedReviewHead (s : State) (t : Task) (row : Row) (decided : Bool) : String :=
  if githubDecides s t (attestedInputs s t t.«at») then
    if decided then row.decision.head else row.commit
  else if !onMain t && t.joinedHead != "" then t.joinedHead
  else if decided && row.commit == "" then row.decision.head
  else row.commit

/-- Go's `endingOf`: what a move of `t` out of the step it stands at, `stands`, tells and writes: the phase-finished
notice of the step to the owner, and the end of the step's run (`entry`), from `row`, the step's completion. A review
ends at the head `passedReviewHead` gives, any decision counting. -/
def endingOf (s : State) (t : Task) (stands : Phase) (row : Row) (entry : Run) : Notice × StepRecord := Id.run do
  let (ending, _) := stepAt t t.«at»
  let ended : Notice := { (default : Notice) with
    to := s.owner, kind := NoticePhaseFinished, task := t.id, place := t.«at», role := ending.role, phase := stands,
    summary := row.summary, verdict := row.verdict }
  let mut endCommit := row.commit
  if stands == Reviewing then
    endCommit := passedReviewHead s t row (row.decision.state != "")
  return (ended, { (default : StepRecord) with
    task := t.id, place := t.«at», role := ending.role, claim := row.claim, entry := entry.entry, record := row.record,
    commit := endCommit })

/-- Go's `verdictOf`: the verdict a completion of `role` in `t`'s step, which attests `inputs`, gives that step: a
reviewer's only where GitHub does not decide the step for that work (`githubDecides` false: `t`'s own work is on main,
or every input it attests is), where its report alone decides the round (LEGION, 2026-12-20 18:36Z: for an attester the
work is its inputs); elsewhere the round stays GitHub's for now, so a reviewer's verdict there gives none (INFRA-3570
plan task p-mc-review-pass widens this read). Every other role's verdict is as it reported it. -/
def verdictOf (s : State) (t : Task) (inputs : List String) (role verdict : String) : String :=
  if role == Reviewer && githubDecides s t inputs then "" else verdict

/-- Go's `rowSendsBack`: `row`, the completion of `t`'s step at its place, would send `t` back: a test, step or review
whose verdict is a fail (`verdictOf`, of `t`'s own work), or, where `t` stands at its review and GitHub decides it
(`githubDecides`), the reviewer's row requests changes on `t`'s own pull request, which rejects the round
(`pullRound`). -/
def rowSendsBack (s : State) (t : Task) (row : Row) : Bool :=
  (standing t == Testing || standing t == StepPhase || standing t == Reviewing) &&
      verdictOf s t [t.id] row.role row.verdict == VerdictFail ||
    standing t == Reviewing && row.decision.state == DecisionChangesRequested && githubDecides s t [t.id]

/-- Go's `reportFails`: a completion of `role` in `t`'s step whose verdict is `verdict` and that names `failed` is a
failure of the inputs the step attests: its verdict is a fail (`verdictOf`), or it is a reviewer's that names a task and
does not itself pass, or one beside a request for changes on GitHub where GitHub decides the step (`githubDecides`). A
reviewer's pass that names tasks fails nothing, so `attestationReport` refuses it FAILED_TASKS_NEED_FAILURE, as it
refuses a tester's (LEGION, 2026-12-20 18:36Z). -/
def reportFails (s : State) (t : Task) (inputs : List String) (role verdict : String) (failed : List String)
    (decision : ReviewDecision) : Bool :=
  verdictOf s t inputs role verdict == VerdictFail || role == Reviewer && (failed.length > 0 && verdict != VerdictPass ||
    decision.state == DecisionChangesRequested && githubDecides s t inputs)

/-- Go's `settleAttestations` reading of a rejection from `row`, the completion of `t`'s step at its place, before its
guard for a failure of work on main (`mergedFailure`): its verdict is a fail where the report decides (`verdictOf`, of
the inputs the step attests), or its row holds a request for changes on GitHub where GitHub decides the step
(`githubDecides`), or where it failed an input of this attempt, at the entry of the step's run, that went back for it
(`returnedFailure`, the late path, 78aa5bad), whose return still needs the merged head read. A request beside a report
that decided the step does not join the task again (LEGION 2026-12-20 18:41Z, e14d3d09), and neither does fail evidence
of a round that returned nothing, which leaves an explicit pass standing (LEGION 2026-12-21). -/
def rowRejects (s : State) (t : Task) (row : Row) : Bool :=
  let inputs := attestedInputs s t t.«at»
  let stepEntry := (entryRun s.runs t.id t.«at» (stepAt t t.«at»).1.role).1
  verdictOf s t inputs row.role row.verdict == VerdictFail ||
    row.decision.state == DecisionChangesRequested &&
      (githubDecides s t inputs || returnedFailure s t t.«at» stepEntry.entry)

/-- The attestations a report at `t`'s attesting place keeps, one per input the step attests, of the run `entry` and
`t`'s join attempt, read at the report's commit: `fail` for each input it fails, else `read` for a reviewer's approval
where GitHub decides the step (`githubDecides`; its round's approval passes it), else `pass`. Each is written with no
record of a return, as Go writes it (`ReturnedFor` and `ReturnedKnown` left zero, which the store's column fills for
the row it keeps); a return of the fail writes its receipt (`markReturned`). -/
def attestationsKept (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) : List Attestation := Id.run do
  let inputs := attestedInputs s t t.«at»
  let fails := reportFails s t inputs r.role r.verdict r.failedTasks row.decision
  let failed := (attestationReport t.id inputs r.failedTasks fails).1
  let expected := (completionInputs s t t.«at»).1
  let mut kept : List Attestation := []
  for id in inputs do
    let mut verdict := VerdictPass
    if r.role == Reviewer && !fails && githubDecides s t inputs then
      verdict := VerdictRead
    if failed.contains id then
      verdict := VerdictFail
    kept := kept ++ [{ task := id, attester := t.id, position := t.«at», entry := entry.entry, attempt := t.joinAttempt,
                       sourceHead := headOf expected id, readHead := r.commit, verdict, report := r.record }]
  return kept

/-- Go's `namedFailed`: each task the completion `row` of `t`'s step at its place fails (R24: "its report names each task
that it attests and that failed"): at a step place of a plan that attests, whose step attests inputs, the inputs `row`
names, or its one input where it names none and fails, as `attestationOf` settles them (`attestationReport`); at a step
that attests nothing, `t` itself where `row` would send it back (`rowSendsBack`). -/
def namedFailed (s : State) (t : Task) (row : Row) : List String :=
  let inputs := attestedInputs s t t.«at»
  if !isStepPlace t t.«at» || inputs.length == 0 then
    if rowSendsBack s t row then [t.id] else []
  else
    let fails := reportFails s t inputs row.role row.verdict row.failedTasks row.decision
    let report := attestationReport t.id inputs row.failedTasks fails
    if report.2.1 != "" then [] else report.1

/-- Go's `mergedFailure`: a recorded failure of work on main of this step's current run and join attempt that still
holds no task: the marker belongs to this row's latest run and this join attempt, and every task other than `t` that it
names (`namedFailed`) is still on main. Later ancestry facts alone cannot turn an older failure into a recorded one,
and an input that leaves main again (its base's ancestry cleared) makes the failure one of work not on main, which the
settle judges as any other. A failure of `t`'s own work keeps its mark: `t`'s move on, as after a pass, writes its
passed head, which can clear `t`'s own ancestry fact in the same step, and that must not send back a task the pass
would let go on. A failure recorded with no run of its step (`mainFailureNoRun`, a held claim's completion) stands only
while the step still has no run: a run started there is no longer that failure's run. -/
def mergedFailure (s : State) (t : Task) (row : Row) : Bool :=
  let (entry, ok) := entryRun s.runs t.id row.place row.role
  row.mainFailureRecorded && row.mainFailureNoRun == !ok && row.mainFailureEntry == entry.entry &&
    row.mainFailureAttempt == t.joinAttempt &&
    !(namedFailed s t row).any (fun id => id != t.id && !onMain (taskOf s.tasks id).1)

/-- Go's `stepRole`: the role of the step `t` stands at, "" where `t` stands at no step. -/
def stepRole (t : Task) : String :=
  let (step, ok) := stepAt t t.«at»
  if !ok then "" else step.role

/-- Go's `mayRejoinAttester`: the failure of `t`'s own step, where it stood and was recorded as a defect
(`mergedFailure`), does not hold the rejoin the settle is about to make: that failure sends no task back, so it is no
reason to read `t`'s inputs again, and its report stays (R7). It holds only the rejoin its own row's failure would drive,
at `t`'s place: a join no longer current reads the inputs again whatever the row says, and that rejoin's new attempt
retires the mark. -/
def mayRejoinAttester (s : State) (t : Task) : Bool :=
  !mergedFailure s t (rowAt s.rows t.id t.«at» (stepRole t))

/-- Go's `prName`: a pull request named by its repository and number. -/
def prName (repo : String) (number : Int64) : String :=
  s!"{repo}#{number}"

/-- Go's `cutLast` for a one-character separator, on characters. -/
def cutLast (s : String) (sep : Char) : String × String × Bool :=
  match splitOnce sep s.toList.reverse with
  | none => (s, "", false)
  | some (afterRev, beforeRev) => (String.ofList beforeRev.reverse, String.ofList afterRev.reverse, true)

def isIssueKey (key : String) : Bool := Id.run do
  let (project, number, ok) := cutLast key '-'
  let first := project.toList.headD ' '
  if !ok || project == "" || number == "" || first < 'A' || first > 'Z' then
    return false
  for c in project.toList do
    if (c < 'A' || c > 'Z') && (c < '0' || c > '9') then
      return false
  for c in number.toList do
    if c < '0' || c > '9' then
      return false
  return true

/-- The pull request `pr` merged to main: merged, and not into another issue's branch. -/
def mergedToMain (pr : PullRequest) : Bool :=
  pr.state == PullRequestMerged && !pr.mergedIntoIssueBase

/-- The head that holds the work of `t`, a task whose work is on main, at its own pull request's event `pr`: the merged
head where `pr` merged to main, else the head of its own pull request where that merged to main, else its passed head,
which a person merged outside the pull request (`onMain`). -/
def mainHead (t : Task) (pr : PullRequest) : String :=
  if mergedToMain pr then pr.head else if onMainByOwnPullRequest t then t.pullHead else t.passedHead

/-- Go's `ownPullName`: how a told record and its words name `task`'s own pull request. -/
def ownPullName (task : String) : String :=
  s!"task {task}'s pull request"

/-- The key of `tellOnce`'s told record: the issue of `s`, its generation, `t`, `role` where it is not the reviewer,
`entry`, `t`'s join attempt, the pull request `pull` and the head. Each role numbers its runs' entries apart, so a
tester's run and a reviewer's run of `t` can both be entry 1: the role keeps the tell of one step's agent from standing
for another's at the same head. The reviewer's key names no role, since the engine's tell of a request for changes
shares it. -/
def toldKey (s : State) (t : Task) (entry : Int64) (pull head role : String) : String :=
  let run := if role != Reviewer then s!"{role}:{entry}" else s!"{entry}"
  s!"{s.issue}:{s.generation}:{t.id}:{run}:{t.joinAttempt}:{pull}:{head}"

/-- Go's `tellOnce`: tell `claim`, the worker of `role` in `t`'s step, `body` once: the told record of `kind` is keyed
(`toldKey`) on the issue, its generation, `t`, `role` where it is not the reviewer, `entry`, `t`'s join attempt, the
pull request `pull` and the head, and a second tell with the same key tells nothing. The role message goes only to a
claim, and only where the issue's key is an issue key. -/
def tellOnce (st : Stepping) (t : Task) (kind : String) (entry : Int64) (pull head claim role body : String) :
    Stepping := Id.run do
  let told : Told := { kind, key := toldKey st.s t entry pull head role }
  if st.s.told.contains told then
    return st
  let mut st := { st with s.told := putTold st.s.told told }
  if claim != "" && isIssueKey st.s.issue then
    st := (emit st { (default : Effect) with
      kind := EffectRoleMessage
      message := { «to» := claim, role, body } }).2
  return st

/-- Go's `failureKey`: the key of a failure of `x`'s work on main: the issue, its generation, `x`, `x`'s own pull request
(repo#number, empty where it has none) and `x`'s head on main (`mainHead`). Every fail of that work at that head in that
generation, from any step, run or attester, is one defect of the issue (R7: "the defect names the task"); a later head
of `x` on main is new work. -/
def failureKey (s : State) (x : Task) : String :=
  let pull := if x.pullNumber != 0 then prName x.pullRepo x.pullNumber else ""
  s!"{s.issue}:{s.generation}:{x.id}:{pull}:{mainHead x default}"

/-- Go's `recordDefect`: record a defect of the issue that names `failed`, a task whose work is already on main that step
`t.at` (`role`) of `t` failed at `head`, holding the step's report, its record and summary; the issue's next change
carries it (R22). Its source is the run of the finding: entry 0 and `noRun` where the step has no run, which the
defect's words say. `key` is the report's key where the failure names only work on main (`allOnMain`), else empty. The
defect's failure key is `failed`'s (`failureKey`). -/
def recordDefect (st : Stepping) (t failed : Task) (role head summary record key : String) (allOnMain : Bool) :
    Stepping :=
  let (entry, ok) := entryRun st.s.runs t.id t.«at» role
  (emit st { (default : Effect) with
    kind := EffectRecordDefect
    defect := {
      task := failed.id, role, head, why := mergedDefectWords st.s.issue t.id t.«at» role failed.id summary record !ok,
      sourceTask := t.id, sourcePlace := t.«at», sourceEntry := entry.entry, sourceAttempt := t.joinAttempt,
      reportKey := key, allOnMain, noRun := !ok, failureKey := failureKey st.s failed } }).2

/-- Go's `tellFailStands`: tell `claim`, the agent of `t`'s step of `role`, once that its fail at `head` stands, every task
it fails, `failed`, being already on main: the told record is `tellOnce`'s, on `t`'s own pull request at the head of the
fail, so a request for changes on GitHub at that head and the fail tell once between them (spec v135, "Work on main":
"it tells the step's agent once that the work is on main"). -/
def tellFailStands (st : Stepping) (t : Task) (role head claim : String) (failed : List String) : Stepping :=
  let (entry, _) := entryRun st.s.runs t.id t.«at» role
  tellOnce st t ToldFailureOnMain entry.entry (ownPullName t.id) head claim role (failStandsOnMainWords t.id head failed)

/-- Go's `recordMergedDefects`: record each named task on main, and mark this run's failure only where all named tasks
are on main: the marked row keeps the report's key, by which the runner ties the mark to the defect it recorded for
that report, and the step's agent is told once that its fail stands (`tellFailStands`). No other row keeps a key. -/
def recordMergedDefects (st : Stepping) (t : Task) (row : Row) (r : Report) : Bool × Stepping :=
  let named := namedFailed st.s t row
  let merged := onMainFailure st.s named
  let key := if merged then r.key else ""
  let ids := named.filter fun id => onMain (taskOf st.s.tasks id).1
  let tasks := st.s.tasks
  let st := ids.foldl (fun st id => recordDefect st t (taskOf tasks id).1 r.role r.commit row.summary row.record key merged)
    st
  let st := if merged then
    -- The row the report wrote, with any head a step wrote after it (`reviewedHead`), gets the marker.
    let row := rowAt st.s.rows row.task row.place row.role
    let (entry, ok) := entryRun st.s.runs t.id row.place row.role
    let row := { row with
      reportKey := key, mainFailureRecorded := true, mainFailureNoRun := !ok, mainFailureEntry := entry.entry,
      mainFailureAttempt := t.joinAttempt }
    tellFailStands { st with s.rows := putRow st.s.rows row } t r.role r.commit r.claim named
  else st
  (merged, st)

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
merged pull request as the state holds it: they name the merged head. -/
def mergedAtAnotherHeadWords (task commit : String) (pr : PullRequest) : String :=
  s!"pull request {pr.repo}#{pr.number} of task {task} is merged at head {pr.head}, not at this completion's commit {commit}, so this completion cannot move the task; nothing was recorded. " ++
    s!"If {pr.head} holds your work, complete again with a report whose head is {pr.head}; otherwise your architect decides this issue's phase."

/-- The words of `implementsOnSettledPullRequest`'s refusal of `task`'s completion at `commit`. -/
def settledPullRequestWords (task commit : String) (pr : PullRequest) : String :=
  if pr.state == PullRequestClosed then closedPullRequestWords task pr else mergedAtAnotherHeadWords task commit pr

/-- Go's `attestationOf` (rules 14b and 14c): the evidence a report's taking keeps, and the code and words of its refusal,
"" where none. Before every other clause, a current completion of an implementation whose own pull request is closed
without merging, or merged at another head, is refused (`implementsOnSettledPullRequest`). A failure that names work
already on main is taken as any other: it stands (`recordMergedDefects`). Where GitHub does not decide the step
(`githubDecides`), its decision neither fails nor holds the report, and a reviewer's pass there attests as a pass: the
report alone decides. -/
def attestationOf (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) (current late : Bool) :
    List Attestation × String × String := Id.run do
  if current && implementsOnSettledPullRequest s t r then
    return ([], "HANDOFF_NO_PULL_REQUEST", settledPullRequestWords t.id r.commit s.pullRequest)
  if !current || !s.attests || !isStepPlace t t.«at» then
    if r.failedTasks.length > 0 then
      return ([], "FAILED_TASKS_UNEXPECTED", failedTasksUnexpectedWords)
    return ([], "", "")
  let inputs := attestedInputs s t t.«at»
  -- A pass that names failed tasks contradicts itself, whatever GitHub holds: a request for changes beside it must not
  -- turn the report's own pass into a fail (`reportFails`), so it is refused before the failure is read.
  if r.verdict == VerdictPass && r.failedTasks.length > 0 && inputs.length > 0 then
    return ([], "FAILED_TASKS_NEED_FAILURE", passNamesFailedWords)
  let fails := reportFails s t inputs r.role r.verdict r.failedTasks row.decision
  let (failed, code, words) := attestationReport t.id inputs r.failedTasks fails
  if code != "" then
    return ([], code, words)
  else if r.role == Reviewer && failed.length > 0 && row.decision.state == DecisionApproved &&
      githubDecides s t failed then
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
    st := { st with s.evidence := putAttestation st.s.evidence (stampFail st.s.tasks a) }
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

/-- Go's `attesterCovered`: every input every attesting step of `t` reads is covered at its input's passed head, read at
a head of `t`'s: passed there, or, for an input other than `task` whose work is already on main (`onMain`), failed there,
since such a fail holds no task but the one it fails (R7). `task` is the task the cover is read for: `t` at its own gate
and finish, the attested task at its finish (`taskAttested`), so a fail never lets on the task it fails. -/
def attesterCovered (s : State) (t : Task) (task : String) : Bool := Id.run do
  let mut p : Int64 := 1
  for _ in t.line do
    if isStepPlace t p then
      for id in attestedInputs s t p do
        let (input, _) := taskOf s.tasks id
        let (a, ok) := evidenceOf s.evidence id t.id p
        let covers := a.verdict == VerdictPass || a.verdict == VerdictFail && id != task && onMain input
        if !ok || input.passedHead == "" || id != t.id && !stepsPassed input ||
            a.sourceHead != input.passedHead || !covers || a.readHead == "" then
          return false
    p := p + 1
  return true

/-- One pass of Go's `for grew` loop in `taskAttested` of `task`: `none` where an attester it reaches is not
covered for `task`, else the ids required gains and whether it grew. -/
def attestedPass (s : State) (task : String) (required : List String) : Option (List String × Bool) := Id.run do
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
    if !attesterCovered s attester task then
      return none
    for id in inputs do
      if !required.contains id then
        required := required ++ [id]
        grew := true
  return some (required, grew)

def growAttested (s : State) (task : String) : Nat → List String → Bool
  | 0, _ => true
  | fuel + 1, required =>
    match attestedPass s task required with
    | none => false
    | some (required, grew) => if grew then growAttested s task fuel required else true

def taskAttested (s : State) (task : String) : Bool :=
  growAttested s task (s.tasks.length + 1) [task]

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

/-- Go's `neededAttestationHeads`, main's `record.StoredPlan.NeededAttestationHeads` (`record/attestations.go:207-224`
at 22fa0ba1): the heads at which `t`'s implementation inputs passed their attestation by an attester that does not
read `t`, each under its key `attestation:<input>:<attester>:<position>`, in key order: the inputs whose heads
`containsAttestationHeads` asks `t`'s join to hold. -/
def neededAttestationHeads (s : State) (t : Task) : List Input := Id.run do
  let inputs := implementationInputs s.tasks t
  let mut heads : List Input := []
  for a in s.evidence do
    if !inputs.contains a.task || a.verdict != VerdictPass || reads s.tasks a.attester t.id then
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

/-- Go's `passedHeadCurrent`: `t`'s final head, the head of its last own-step pass, is current: a read of it stands for
the inputs `t` needs now (`readStands`), and its pull request, where it has one, stands at that head (main's
`workflow/attestation.go:246-253` at 22fa0ba1). -/
def passedHeadCurrent (s : State) (t : Task) : Bool :=
  t.joinedHead != "" && (t.pullState == "" || t.pullHead == t.joinedHead) && readStands s t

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
        !attesterCovered round t t.id || !containsAttestationHeads round t || !passedHeadCurrent round t then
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

def merges (t : Task) : Bool :=
  t.line.any fun step => step.phase == Merging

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
    taskAttested st.s t.id && attesterCovered st.s t t.id && containsAttestationHeads st.s t)), st)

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
    -- A review passes at the head `passedReviewHead` gives, an approval counting (`endingOf`).
    if step.phase == Reviewing then
      head := passedReviewHead st.s t row (row.decision.state == DecisionApproved)
    if head == "" && t.pullState != "" then
      head := t.pullHead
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
