import Cores.Workflow.S6Cases

/-!
# S6RetryReadsStepRole: a retry of a held parent that reads its step's own role

The copy's retry before `retryRole` (LEGION, 2026-12-18): its scope and its works check read the role of the step the
task stands at, so a parent held for its children at its merge beside the retro reads as the merger's, and the
implementer, whose retro the hold holds, is told the step is not its own. `fires` is the plant on that parent: the
merger is refused `HELD_FOR_CHILDREN` and the implementer `PHASE_NOT_RESTARTED`. `control` is the copy on the same
retries: the implementer is told the hold. `refutes`: the plant does not answer the codes of
`S6Cases.held_parent_retried_on_both_lines`.
-/

namespace Workflow.Faults.S6RetryReadsStepRole

open Workflow Workflow.Witness Workflow.S6Cases

/-- The copy's `retryScope` before `retryRole`: the third choice reads the step's own role. -/
def scope (s : State) (r : Retry) : Nat := Id.run do
  if r.task != "" then
    let (ti, ok) := taskIndex s.tasks r.task
    if ok then return ti
  if r.claim != "" then
    let mut latest : Option Run := none
    for run in s.runs do
      if run.claim == r.claim && run.role == r.role && latest.all (fun l => run.entry > l.entry) then
        latest := some run
    if let some run := latest then
      let (ti, ok) := taskIndex s.tasks run.task
      if ok then return ti
  let mut i := 0
  for t in s.tasks do
    let (step, ok) := stepAt t t.«at»
    if ok && (t.state == TaskRunning || t.state == TaskHeldForChildren) && step.role == r.role then
      return i
    i := i + 1
  return 0

/-- The copy's `retryJudge` before `retryRole`: the works check reads the step's own role. -/
def judge (s : State) («at» : Core.Time) (r : Retry) : Restart :=
  let ti := scope s r
  let t := s.tasks.getD ti default
  let step := (stepAt t t.«at»).1
  let works := (stepAt t t.«at»).2 && step.role == r.role &&
    (t.state == TaskRunning || t.state == TaskHeldForChildren)
  if s.outOfWorkflow || !works then .refused 409 "PHASE_NOT_RESTARTED" (phaseNotRestartedWords r.role s.issue (stoodAt t))
  else if t.state == TaskHeldForChildren then .refused 409 "HELD_FOR_CHILDREN" (retryHeldParentWords s t)
  else if s.lingers then .refused 409 "TREE_LINGERING" (restartLingeringWords s.tree r.role s.issue)
  else if r.claim != "" && isIssueKey s.issue && stepWorker s t r.role != r.claim then
    .refused 409 "PHASE_NOT_RESTARTED" (stepMovedWords r.role s.issue (stepWorker s t r.role) r.claim)
  else if t.wait == WaitAgent then
    if !r.fresh || (heldStart s t (stepWorker s t r.role) r.reason «at»).2.2 then .nothing
    else .rehold ti { (heldStart s t (stepWorker s t r.role) r.reason «at»).2.1 with
        claim := claimOf s t t.«at», role := step.role, task := t.id, place := t.«at», phase := step.phase, fresh := true }
      (heldStart s t (stepWorker s t r.role) r.reason «at»).1
  else if !runsFreeAt s.tasks t.id t.«at» then
    .refused 409 "PHASE_NOT_RESTARTED" (phaseNotRestartedWords r.role s.issue (stoodAt t))
  else if childrenHold { s, effects := [], «at» } t step.phase then .awaitChildren ti r.reason
  else if !(entryRun s.runs t.id t.«at» r.role).2 || (entryRun s.runs t.id t.«at» r.role).1.entry == 0 then
    .enter ti r.fresh r.reason
  else if owes s.owed (stepWorker s t r.role) (entryRun s.runs t.id t.«at» r.role).1 then
    .resend (retryOwe s t step r)
  else .reowe (retryOwe s t step r) none

/-- The copy, but a retry reads the role of the step its task stands at. -/
def step (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventRetry then restartOut s e.«at» (judge s e.«at» e.retry) else Workflow.step s e

/-- The codes the case states, the planner's to the merger's. -/
def caseCodes : List String :=
  ["PHASE_NOT_RESTARTED", "HELD_FOR_CHILDREN", "PHASE_NOT_RESTARTED", "PHASE_NOT_RESTARTED", "PHASE_NOT_RESTARTED"]

/-- The plant reads the parent held beside the merge as the merger's. -/
theorem fires :
    retryCodes step heldBesideMerge =
      ["PHASE_NOT_RESTARTED", "PHASE_NOT_RESTARTED", "PHASE_NOT_RESTARTED", "PHASE_NOT_RESTARTED", "HELD_FOR_CHILDREN"] := by
  decide +kernel

/-- The control: the copy reads it as the implementer's, on both lines. -/
theorem control : retryCodes Workflow.step heldBesideMerge = caseCodes ∧ retryCodes Workflow.step heldAtRetro = caseCodes := by
  decide +kernel

/-- CLOSED: the plant does not answer the codes of `held_parent_retried_on_both_lines` beside the merge. -/
theorem refutes : retryCodes step heldBesideMerge ≠ caseCodes := by
  decide +kernel

/-- info: 'Workflow.Faults.S6RetryReadsStepRole.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.S6RetryReadsStepRole.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.S6RetryReadsStepRole.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.S6RetryReadsStepRole
