import Cores.Workflow.Types

/-!
# `Workflow` words: the exact copy of `internal/core/workflow/words.go`

Each Go `fmt.Sprintf` is an `s!` string of the same pieces. Go's `%d` of an `int64` and `toString`
of an `Int64` print the same digits, `math.MinInt64` included; `%s` is the string itself.
-/

namespace Workflow

def RatingLeast : Int64 := 1
def RatingMost : Int64 := 5

def StaleEntryInstruction : String := "End this turn without completing. The daemon has queued the task of the entry the phase is on to this claim, and it comes as your next prompt. That task is work of its own: do what it asks at the head it names and complete it with a report of its own, never this completion's report, commit or verdict"

def retryChangedWords (issue : String) : String :=
  s!"the same completion of {issue} was sent again with another report: the daemon holds the first call's report under this completion's key, and a retry sends that report again; nothing was recorded"

def writeFailedWords (issue : String) : String :=
  s!"Dispatch did not take the handoff record of this completion of {issue}; send the same completion again; nothing was recorded"

def staleGenerationWords (issue : String) (generation reported : Int64) : String :=
  s!"{issue} is on generation {generation} and this completion is generation {reported}'s; the run it reports is over"

def signOffWords (issue : String) : String :=
  s!"the architect accepts {issue} with sign_off, not handoff_complete; this completion changed nothing"

def noStepOfPlanWords (role issue : String) : String :=
  s!"the {role}'s agent runs no step of any task of the plan of {issue}, so the completion completes no phase; this completion changed nothing"

def passedWords (task issue : String) : String :=
  s!"Task {task} of {issue} passed its own steps and waits for attestation. This completion changed nothing."

def notTheStepsWorkerWords (claim role issue worker : String) : String :=
  s!"{claim} is a claim of the {role} of {issue}, and {worker} works its step: only that claim's completion reports the step; this completion changed nothing"

def notCurrentPhaseWords (role : String) (p : Phase) (issue : String) : String :=
  s!"the {role} does not run phase {p} of {issue}; this completion changed nothing"

def unraisedEntryWords (issue role : String) (p : Phase) (current serving : Int64) : String :=
  s!"this completion is of entry {serving} of phase {p} of {issue}, and the {role}'s phases row is on entry {current}: the daemon raises that entry in the transaction that composes the entry's task, so no task it hands out carries an entry above it. Nothing was recorded; end this turn without completing and tell the architect"

def staleEntryWords (issue role : String) (p : Phase) (current serving : Int64) (clause : String) : String :=
  s!"{issue} handed the {role} phase {p} again: this completion is of entry {serving}, which is {current - serving} behind the entry {current} the phase is on, and {clause}; nothing was recorded. " ++
    StaleEntryInstruction

def behindClause (recordBacked : Bool) (commit head : String) (movedBack : Bool) : String := Id.run do
  if !recordBacked then
    return "this phase ends with no handoff record this role writes, so nothing this completion names says which entry's work it is"
  if !movedBack && commit != "" && commit == head then
    return ""
  let mut gave := "this completion names no commit"
  if commit != "" then
    gave := "this completion is at commit " ++ commit
  let mut holds := "the record holds no pull request for the issue"
  if head != "" then
    holds := "the pull request the record holds is at head " ++ head
  let mut clause := gave ++ " while " ++ holds
  if movedBack then
    clause := clause ++ ", and the move that handed the phase out again moved the issue back, which asks for this phase's work to be done again, so no verdict on either head answers for it"
  return clause

def lingeringWords (tree role : String) (reported : Phase) (issue : String) : String :=
  s!"the tree {tree} is lingering after it left the workflow, so the {role}'s completion of phase {reported} of {issue} changed nothing"

def returnNoPlanWords (n : Int64) (issue : String) : String :=
  s!"returnTo is {n}, and {issue} has no plan of tasks in Legion's record, so it has no step to name; send the fail again without returnTo; this report moved nothing"

def returnNoStepWords (n : Int64) (task issue : String) (reported : Phase) (roles : String) : String :=
  s!"returnTo is {n}, and task {task} of {issue} has no step that runs as {reported} now (its steps are {roles}), so this fail names no step of the task to return to; send the fail again without returnTo; this report moved nothing"

def returnPastWords (n : Int64) (task issue : String) (steps : Int64) (sent : String) : String :=
  s!"returnTo is {n}, and task {task} of {issue} has steps 1 to {steps}, so it names no step of the task whose {sent} failed; send the fail again naming an earlier step of that task, or without returnTo; this report moved nothing"

def returnNotBeforeWords (n : Int64) (role task issue sent : String) : String :=
  s!"returnTo is {n}, and step {n} ({role}) of task {task} of {issue} is not before {sent}, the step that failed; send the fail again naming an earlier step, or without returnTo; this report moved nothing"

def failedTasksUnexpectedWords : String := "this completion attests no current inputs; nothing was recorded"

def reportRequiredWords (role : String) (reported : Phase) (issue word : String) : String :=
  s!"the {role}'s completion of phase {reported} of {issue} carries no report, and the completion of that phase carries its {word} handoff report as one JSON object in report; nothing was recorded"

def reportUnexpectedWords (role : String) (reported : Phase) (issue : String) : String :=
  s!"the {role}'s completion of phase {reported} of {issue} carries a report, and only the completion of a phase that ends with a handoff record, by the role that writes it, carries one; send it again without report; nothing was recorded"

def completionOfWords (reported : Phase) (issue : String) : String :=
  s!"this completion of phase {reported} of {issue}"

def ratingRequiredWords (what : String) : String :=
  s!"{what} carries no rating of the plan, and the completion that ends the retro rates it: rate the plan the issue ran from {RatingLeast} (the plan cost the work) to {RatingMost} (the plan fit the work) in planRating, say why in planReason, and send it again; nothing was recorded"

def ratingUnexpectedWords (what : String) : String :=
  s!"{what} names planRating or planReason, and only the completion that ends the retro rates the plan; send it again without both, and nothing was recorded"

def invalidReturnToWords (returnTo : Int64) : String :=
  s!"returnTo is {returnTo}, and it names a step of the task by its place, 1 for its first; nothing was recorded"

/-- Go's `noInputDefectWords`: the defect a failure of step `place` (`role`) of `task` records where the
step attests no task (`defectOf`); `summary` is the failure's. -/
def noInputDefectWords (issue task : String) (place : Int64) (role summary : String) : String :=
  s!"step {place} ({role}) of task {task} of {issue} failed: {summary}. The step attests no task, so no return takes its work back."

/-- Go's `doneInputsDefectWords`: the defect where each task the failure failed is on main; Go's
`strings.Join(failed, ", ")` is `String.intercalate ", "`. -/
def doneInputsDefectWords (issue task : String) (place : Int64) (role summary : String) (failed : List String) : String :=
  s!"step {place} ({role}) of task {task} of {issue} failed {", ".intercalate failed}: {summary}. Each of them is done and merged on its own, so no return takes its work back."

/-- Go's `headFailedChecksWords`: the failing and cancelled checks a `head_failed` names, each list only
where it holds a check. -/
def headFailedChecksWords (failing cancelled : List String) : String :=
  (if failing.isEmpty then "" else s!"; failing: {", ".intercalate failing}") ++
  (if cancelled.isEmpty then "" else s!"; cancelled: {", ".intercalate cancelled}")

/-- Go's `headFailedWords`: why a `head_failed` event moves work back, which the returned start
carries as its reason, naming the failing and cancelled checks (R7a; LEGION, 22:53Z). -/
def headFailedWords (issue task : String) (hf : HeadFailed) : String :=
  (if hf.kind == HeadFailedMerge then s!"the merge of task {task} of {issue} failed at head {hf.head}"
   else s!"a CI check failed at head {hf.head} of task {task} of {issue}") ++
  headFailedChecksWords hf.failing hf.cancelled

/-- Go's `headFailedDefectWords`: the defect a `head_failed` event records where every task the failed
task reads is on main. -/
def headFailedDefectWords (issue task : String) (hf : HeadFailed) : String :=
  headFailedWords issue task hf ++
    ", and the work of each task it reads is on main, so no return takes it back."

/-- Go's `headFailedMoreWords` (LEGION, 00:01Z): what the worker of a fix already under way is told where
a later settlement of the same head names checks that newly fail. -/
def headFailedMoreWords (issue task head : String) (newly : List String) : String :=
  s!"more checks fail at head {head} of task {task} of {issue}: {", ".intercalate newly}"

/-- Go's `rerunFreshWords`: why a step that ran again `count` times in a row starts a fresh agent. -/
def rerunFreshWords (issue task : String) (place : Int64) (role : String) (count : Int64) : String :=
  s!"step {place} ({role}) of task {task} of {issue} ran again {count} times in a row, so it starts a fresh agent."

/-- Go's `rerunControllerWords`: what the controller is told of a step that keeps running again. -/
def rerunControllerWords (issue task : String) (place : Int64) (role : String) (count : Int64) : String :=
  s!"step {place} ({role}) of task {task} of {issue} ran again {count} times in a row and still fails."

end Workflow
