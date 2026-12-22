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

def staleGenerationWords (issue : String) (generation reported : Int64) : String :=
  s!"{issue} is on generation {generation} and this completion is generation {reported}'s; the run it reports is over"

def signOffWords (issue : String) : String :=
  s!"the architect accepts {issue} with sign_off, not handoff_complete; this completion changed nothing"

def noStepOfPlanWords (role issue : String) : String :=
  s!"the {role}'s agent runs no step of any task of the plan of {issue}, so the completion completes no phase; this completion changed nothing"

def passedWords (task issue : String) : String :=
  s!"Task {task} of {issue} passed its own steps and waits for attestation. This completion changed nothing."

def lateMemberRefusedWords (issue task role : String) : String :=
  s!"the {role}'s report on task {task} of {issue} serves no run: the steps that run together with it already reported, and their group decided, which ended its step's run; nothing was recorded, and the group's decision stands. End this turn; the daemon sends your next task when there is one"

def notTheStepsWorkerWords (claim role issue worker : String) : String :=
  s!"{claim} is a claim of the {role} of {issue}, and {worker} works its step: only that claim's completion reports the step; this completion changed nothing"

def notCurrentPhaseWords (role : String) (p : Phase) (issue : String) : String :=
  s!"the {role} does not run phase {p} of {issue}; this completion changed nothing"

/-- Go's `NotCurrentStepInstruction`: what a `HANDOFF_NOT_CURRENT_STEP` refusal tells the worker. -/
def notCurrentStepInstruction : String := "end this turn without completing; the daemon sends you any next task itself"

/-- Go's `notCurrentStepWords`: the place the task stands at, `at`, of phase `stands`, is its retro or its merge by that
name, as `returnRefusal` names them, and any other place its step. -/
def notCurrentStepWords (role task issue : String) («at» : Int64) (stands : Phase) : String :=
  let of := if task == "" then issue else s!"task {task} of {issue}"
  let place := if stands == Retro then "the retro" else if stands == Merging then "the merge" else s!"step {«at»}"
  s!"the {role}'s completion is not of the run of {place} of {of}, where the task stands; this completion changed nothing: " ++
    notCurrentStepInstruction

def unraisedEntryWords (issue role : String) (p : Phase) (current serving : Int64) : String :=
  s!"this completion is of entry {serving} of phase {p} of {issue}, and the {role}'s phases row is on entry {current}: the daemon raises that entry in the transaction that composes the entry's task, so no task it hands out carries an entry above it. Nothing was recorded; end this turn without completing and tell the architect"

def staleEntryWords (issue role : String) (p : Phase) (current serving : Int64) (clause : String) : String :=
  s!"{issue} handed the {role} phase {p} again: this completion is of entry {serving}, which is {current - serving} behind the entry {current} the phase is on, and {clause}; nothing was recorded. " ++
    StaleEntryInstruction

def runSupersededWords (issue role : String) (p : Phase) (current superseding : Int64) : String :=
  s!"{issue} owes the {role}'s step of phase {p} a start at entry {superseding}, above the entry {current} of the run this completion is read against: that run is superseded, and the start that supersedes it has not run, so this completion reports no step that stands. Nothing was recorded; end this turn without completing and tell the architect"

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

/-- The engine's `record.PlanStep.Role` of a step, the word a refusal names it by in "step N (word)" (`returnStep`,
`backwardRefusal`, `backwardReturn`): the role the plan names it with. The line's role of the owner's acceptance is its
architect (`record.PlaceRole`), and the plan names it acceptance, the one role the key owner goes with
(`plan/validate_steps.go:79`); every other step's line role is its plan's. -/
def stepWord (step : LineStep) : String := if step.owner then "acceptance" else step.role

/-- The engine's `plan.Step.String` of a step, its word in a refusal's list of the task's steps (`plan.Words`): the
step's word (`stepWord`), then `:` and its key where it has one, `role:key` (`plan/plan.go:58-63`), so the owner's
acceptance is `acceptance:owner`. -/
def stepListWord (step : LineStep) : String :=
  if step.key == "" then stepWord step else stepWord step ++ ":" ++ step.key

def returnNoPlanWords (n : Int64) (issue : String) : String :=
  s!"returnTo is {n}, and {issue} has no plan of tasks in Legion's record, so it has no step to name; send the fail again without returnTo; this report moved nothing"

/-- `steps` is each step of the task as its plan writes it (`stepListWord`), joined by spaces. -/
def returnNoStepWords (n : Int64) (task issue : String) (reported : Phase) (steps : String) : String :=
  s!"returnTo is {n}, and task {task} of {issue} has no step that runs as {reported} now (its steps are {steps}), so this fail names no step of the task to return to; send the fail again without returnTo; this report moved nothing"

def returnPastWords (n : Int64) (task issue : String) (steps : Int64) (sent : String) : String :=
  s!"returnTo is {n}, and task {task} of {issue} has steps 1 to {steps}, so it names no step of the task whose {sent} failed; send the fail again naming an earlier step of that task, or without returnTo; this report moved nothing"

/-- The step `n` is named by its plan's word (`stepWord`), as is a step in `sent`. -/
def returnNotBeforeWords (n : Int64) (word task issue sent : String) : String :=
  s!"returnTo is {n}, and step {n} ({word}) of task {task} of {issue} is not before {sent}, the step that failed; send the fail again naming an earlier step, or without returnTo; this report moved nothing"

def failedTasksUnexpectedWords : String := "this completion attests no current inputs; nothing was recorded"

def reportRequiredWords (role : String) (reported : Phase) (issue word : String) : String :=
  s!"the {role}'s completion of phase {reported} of {issue} carries no report: phase {reported} of {issue} ends with its {word} handoff, so the completion carries its {word} handoff report as one JSON object in report; nothing was recorded"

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

end Workflow
