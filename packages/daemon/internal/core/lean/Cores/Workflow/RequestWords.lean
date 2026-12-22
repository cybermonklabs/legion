import Cores.Workflow.Tree

/-!
# `Workflow` request words: the exact copy of `internal/core/workflow/words_request.go`

The words of the three requests between cores and from people that the workflow core takes: the move back
(`request_backward_move`), the retry of a step's worker
(`legion claims retry`) and the scope of an owner's act. Each is today's sentence of the engine, word for word: the
engine's `backwardRefusal`, `backwardReturn`, `returnStep`, `staleBackwardMove`, `backward`'s merged and lingering
refusals and `backwardMoveReason` (`workflow/engine_backward.go`, `line.go`, `effects_notices.go`), its
`restartPhase` and `stepMovedRefusal` (`workflow/engine_retry.go`), its `waitingRefusal` (`awaiting_children.go`), the
held parent's refusal (`intake.RetryOfHeldParent`, `RetryOfHeldParentUntilTreeRuns`), and the scope's refusals and the
architect's request fence (`intake.TaskNotAtPhase`, `TaskRequired`, `TaskOfNoPlan`, `BackwardMove.StaleGeneration`,
`StaleEntry`).
-/

namespace Workflow

/-! ## The scope of an owner's act -/

def taskNotAtPhaseWords (issue task : String) (stands «at» : Phase) : String :=
  if stands == "" then s!"the plan of {issue} holds no task {task}, so it stands at no {«at»}."
  else s!"task {task} of {issue} stands at {stands}, not at {«at»}."

def taskRequiredWords (issue : String) (tasks : List String) («at» : Phase) : String :=
  s!"tasks {", ".intercalate tasks} of {issue} each stand at {«at»}: name the task with task."

def taskOfNoPlanWords (issue task : String) : String :=
  s!"{issue} has no plan of tasks in Legion's record, so it has no task {task}; a call that names no task acts on {issue} itself. This call changed nothing."

/-! ## The architect's request fence -/

def describeEntry (e : StepEntry) : String :=
  if e == default then "no run of a step"
  else s!"run {e.starts} of the {e.kind} at place {e.place} of task {e.task}"

def backwardStaleGenerationWords (issue : String) (asked current : Int64) : String :=
  s!"the backward move was asked for generation {asked} of {issue}, and {issue} is on generation {current} now. Read the issue again before you move it back. This move changed nothing."

def backwardStaleEntryWords (issue : String) (asked current : StepEntry) : String :=
  s!"the backward move was asked of {describeEntry asked} of {issue}, and {issue} stands at {describeEntry current} now. Read the run that stands before you move it back. This move changed nothing."

/-! ## The move back -/

/-- Go's `theRoles`: roles as a refusal names them, "the implementer and the reviewer", "" for none. -/
def theRoles (roles : List String) : String :=
  if roles.length == 0 then "" else "the " ++ " and the ".intercalate roles

def backwardNoToWords (role issue : String) : String :=
  s!"a backward move names the phase it moves to; the {role}'s move of {issue} named none, so it changed nothing"

/-- Each step `w1`, `w2` is named by its plan's word (`stepWord`). -/
def backwardTwoWords (task issue : String) (p1 : Int64) (w1 : String) (p2 : Int64) (w2 : String) («at» : Phase)
    (roles : String) : String :=
  s!"task {task} of {issue} has more than one earlier step that runs as step; the two nearest are {p1} ({w1}) and {p2} ({w2}), " ++
    s!"so a move back to step does not say which one the task returns to; this move changed nothing. A move back from {«at»} names " ++
    s!"the place with request_backward_move and returnTo, sent by {roles}."

def backwardUnservedWords («at» to : Phase) (role issue : String) : String :=
  s!"a backward move reaches an earlier step of the task, at an earlier phase or at step, and no backward row of {«at»} serves {to}; the {role}'s move of {issue} changed nothing"

def backwardNotTheRoleWords («at» : Phase) (issue owners role : String) (to : Phase) : String :=
  s!"a backward move is the role running the issue's phase: {«at»} of {issue} is {owners}, so the {role}'s move to {to} changed nothing"

def backwardAtNoActWords (n : Int64) (task issue : String) : String :=
  s!"returnTo is {n}, and task {task} of {issue} stands at no act, not at a step; send the move again without returnTo; nothing was recorded"

def backwardReturnNoPlanWords (n : Int64) (issue : String) : String :=
  s!"returnTo is {n}, and {issue} has no plan of tasks in Legion's record, so it has no step to name; send the move again without returnTo; nothing was recorded"

/-- `steps` is each step of the task as its plan writes it (`stepListWord`), joined by spaces. -/
def backwardReturnNoStepWords (n : Int64) (task issue : String) («at» : Phase) (steps : String) : String :=
  s!"returnTo is {n}, and task {task} of {issue} has no step that runs as {«at»} now (its steps are {steps}), so this move names no step of the task to return to; send the move again without returnTo; nothing was recorded"

def backwardReturnPastWords (n : Int64) (task issue : String) (steps : Int64) (sent : String) : String :=
  s!"returnTo is {n}, and task {task} of {issue} has steps 1 to {steps}, so it names no step of the task whose {sent} moves back; send the move again naming an earlier step of that task, or without returnTo; nothing was recorded"

/-- The step `n` is named by its plan's word (`stepWord`), as is a step in `sent`. -/
def backwardReturnNotBeforeWords (n : Int64) (word task issue sent : String) : String :=
  s!"returnTo is {n}, and step {n} ({word}) of task {task} of {issue} is not before {sent}, the step that moves back; send the move again naming an earlier step, or without returnTo; nothing was recorded"

/-- The step `p` is named by its plan's word (`stepWord`). -/
def backwardReturnPhaseWords (n p : Int64) (word task : String) (runs to : Phase) : String :=
  s!"returnTo {n} names step {p} ({word}) of task {task}, which runs as {runs}, and to names {to}; this move changed nothing."

def backwardMergedWords (role issue : String) (to : Phase) : String :=
  s!"the {role}'s move of {issue} to {to} changed nothing: its pull request has merged; a merged change never moves back"

def backwardNoOpenPullWords (task issue : String) : String :=
  s!"task {task} of {issue} has no open pull request with a head for its attester to check; the move changed nothing"

def backwardMergerEntryWords (task issue : String) : String :=
  s!"the request is not of a current merger entry of task {task} of {issue}; the move changed nothing"

def backwardMergerPullWords (task issue : String) : String :=
  s!"the merger's pull request for task {task} of {issue} is not the task's current open pull request at that head; the move changed nothing"

def backwardFixEntryWords (task issue : String) : String :=
  s!"the request is not of a current step of task {task} of {issue} alongside its CI fix; the move changed nothing"

def backwardLingeringWords (tree role : String) (to : Phase) (issue : String) : String :=
  s!"the tree {tree} is lingering after it left the workflow, so the {role}'s backward move to {to} of {issue} changed nothing"

def backwardStaleWords (issue role : String) («at» : Phase) (current served : Int64) : String :=
  s!"{issue} handed the {role} phase {«at»} again: this move back is of entry {served}, which is {current - served} behind the entry {current} the phase is on, so it changed nothing. " ++
    "End this turn without moving the issue. The task of the entry the phase is on is owed to this claim, and the daemon sends it by itself: " ++
    "judge that task's work at the head it names, and move the issue back in its turn if that work calls for it"

def backwardNotTheWorkerWords (by_ role issue worker : String) : String :=
  s!"{by_} is a claim of the {role} of {issue}, and {worker} works its step: only that claim's move sends the step back; this move changed nothing"

/-- Go's `backwardMoveReason`: the move back as the issue shows it, posted on the issue: the phase it left, the one it
went to, the role that asked and that role's own words, or that it gave none. The route trims the reason before the
fact: its bounds are Dispatch's, and Dispatch refuses a reason past them. -/
def backwardMoveReason («from» to : Phase) (role reason : String) : String :=
  let asked := s!"Legion moved this issue from {«from»} back to {to} at the {role}'s request"
  if reason == "" then asked ++ ", which gave no reason."
  else if reason.endsWith "." || reason.endsWith "!" || reason.endsWith "?" then asked ++ ": " ++ reason
  else asked ++ ": " ++ reason ++ "."

/-- Go's `backwardNoticeWords`: what the move's phase-finished notice tells the owner. -/
def backwardNoticeWords (to : Phase) (ended reason : String) : String :=
  s!"moved back to {to} by the {ended}: {reason}"

/-! ## A move back of a parent waiting on its children -/

def requestBackwardMove : String := "request_backward_move"

/-- Go's `goesBack`: where the return out of awaiting_children takes the start `t` holds. -/
def goesBackWords (t : Task) : String :=
  let back := childrenReturnPlace t
  if back != t.«at» then
    s!"goes back to {startNamed t back} by itself, or to {startNamed t t.«at»}, the start it holds, if its pull request merged during the wait (a merge into another issue's branch is no merge of it)"
  else s!"goes back to {startNamed t t.«at»}, the start it holds, by itself"

/-- Go's `waitingRefusal`'s words for a move back of `requester` while `t` waits in awaiting_children. -/
def waitingRefusalWords (s : State) (t : Task) (requester : String) : String :=
  if s.openChildren.length == 0 then
    s!"{s.issue} waits in awaiting_children, holding the start of {startNamed t t.«at»}, and no Dispatch child of it is open now: at the next admission pass it {goesBackWords t}. " ++
      s!"It stands in no phase that {requestBackwardMove} acts on, so this {requestBackwardMove} changed nothing"
  else
    let ending :=
      if requester == Architect then
        s!"Act on the children: release one that should run, or move one out from under {s.issue} to an issue outside its tree or to no parent. {otherProjectChild} {endChildWords}"
      else s!"The architect of {s.issue} acts on its children; tell it what you found."
    s!"{s.issue} waits in awaiting_children on these open Dispatch children of it: {openChildNames s.openChildren}. " ++
      s!"It stands in no phase that {requestBackwardMove} acts on, so this {requestBackwardMove} changed nothing; once no child under it is open, {s.issue} {goesBackWords t}. {ending}"

/-! ## The retry -/

def phaseNotRestartedWords (role issue : String) (p : Phase) : String :=
  s!"the {role} does not work {issue}'s phase {p}, so nothing restarted it"

/-- Go's `restartsStoppedWords`: the architect's notice that the core owes `o`'s entry no more, the sessions of `o`'s
claim at that run of the step having ended at least `limit` times, whenever each fell: the bound is read per run, and
a count the core keeps can stand above it (`workerLostJudge`). -/
def restartsStoppedWords (issue : String) (o : Owe) (limit : Int64) : String :=
  s!"the {o.role}'s session of task {o.task} of {issue}, the claim {o.claim} at run {o.entry} of the step at place {o.place}, ended at least {limit} times, so the workflow starts it no more. Find what ends it, then escalate (the legion tool's escalate) to ask the controller to retry the claim {o.claim} (legion claims retry) once that is fixed."

def stepMovedWords (role issue now asked : String) : String :=
  s!"the {role}'s step of {issue} is the claim {now}'s now, not {asked}'s, so nothing restarted it"

def restartLingeringWords (tree role issue : String) : String :=
  s!"the tree {tree} is lingering after it left the workflow, so the operator's restart of the {role} of {issue} changed nothing"

/-- Go's `retryHeldParentWords` (`intake.RetryOfHeldParent`, `RetryOfHeldParentUntilTreeRuns`): why a parent held
before its retro is not retried, by the first hold on its acceptance, or, where none holds it, by its tree. -/
def retryHeldParentWords (s : State) (t : Task) : String :=
  let (hold, holds) := retroHoldOf s t
  let before := (heldBefore t).1
  if holds then
    s!"{s.issue} waits before {before} while {(retroHoldTexts hold.code).1 ++ ": " ++ hold.names}. {heldParentRetroStarts} This retry changed nothing."
  else
    let waits :=
      if s.lingers then s!"its tree {s.tree} lingers after its root left the workflow, and Legion starts {before} once the tree runs again"
      else s!"its tree {s.tree} waits in the line to be opened, and Legion starts {before} once the tree runs"
    s!"{s.issue} waits before {before}, and no issue holds it any longer: {waits}. This retry changed nothing."

end Workflow
