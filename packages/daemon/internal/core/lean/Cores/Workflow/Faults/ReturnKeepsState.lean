import Cores.Workflow.Proofs
import Cores.Workflow.Rows.Return
import Cores.Workflow.Witnesses.HeldReview

/-!
# ReturnKeepsState: a return keeps a passed task passed

The planted fault of `returnWork` before CoreDeletions-2's 3b377c07 (Go `returnWork`, `core/workflow/step.go:367-395`
at 1d26d7c0): the return cleared the task's wait and kept its state. A request for changes that returns a passed task
off main (its round still stands: `roundStands` reads the phase of a passed task) so left it passed at the place it
returned to: no start of that place runs it, and the settle reads it as passed work (Go
`TestARequestForChangesReturnsAPassedTaskOffMainRunning`, `passed_return_test.go`, red at e470bdd9). Since 3b377c07 the
return sets the task running (`step.go:389` at c4ff4dda).

- `ReturnRuns`: past a return of inputs that does not apply, with a place to return to, a return enters the task at
  that place with its wait cleared, running, and its pass count raised (`Rows.returnWork_eq`'s right side).
- `fires`: task `a` passed at its review (2) of `Witnesses/Round.lean`'s line, its own pull request open at `h2` and
  not on main; the old return to its implementation (1) leaves `a` passed there.
- `refutes`: the old return breaks `ReturnRuns`; `control`: the copy meets it (`Rows.returnWork_eq`).
- `control_here`: the copy's return on the same stepping leaves `a` running at 1; and on the copy's `step`, a person's
  request for changes returns `a` to 1 running, whether it passed or ran at its review (the Go test's two cases).
-/

namespace Workflow.Faults.ReturnKeepsState

open Workflow Workflow.Rows Workflow.Rows.Fixtures Workflow.Witnesses.Round

/-- The copy's `returnWork` before 3b377c07: the return clears the task's wait and keeps its state; the rest as at
c2101c3a (`returnAttested` reads the return's `reason`). -/
def returnWorkOld (st : Stepping) (ti : Nat) (returnTo : Int64) (carried : Handoff) (reason : String)
    (ended : Notice) (worked : StepRecord) : Stepping := Id.run do
  let waited := (st.s.tasks.getD ti default).wait == WaitAttestation
  let (returned, st) := returnAttested st ti carried reason
  if returned then
    if !waited then
      return (emit st { (default : Effect) with kind := EffectEndStep, step := { worked with result := ResultFailed } }).2
    return st
  let mut st := st
  let mut t := st.s.tasks.getD ti default
  let target := returnPlace t returnTo
  if target == 0 then
    return st
  st := leftFrom st t target
  t := { t with wait := "" }
  let worked := { worked with result := ResultFailed, returnedTo := target }
  t := { t with «at» := target, pass := t.pass + 1 }
  st := { st with s.tasks := putTask st.s.tasks ti t }
  st := enter st t true carried reason ended
  st := (emit st { (default : Effect) with kind := EffectEndStep, step := worked }).2
  return st

/-- The task a return enters: `T`, its wait cleared, running, at `place`, its pass count raised. -/
def returnedTo (T : Task) (place : Int64) : Task :=
  { T with wait := "", state := TaskRunning, «at» := place, pass := T.pass + 1 }

/-- Past a return of inputs that does not apply, with a place to return to, a return enters the task at that place,
its wait cleared, running, and its pass count raised. Since c2101c3a the return of inputs reads the return's `reason`. -/
def ReturnRuns (ret : Stepping → Nat → Int64 → Handoff → String → Notice → StepRecord → Stepping) : Prop :=
  ∀ st ti rt c reason ended worked, returnAttested st ti c reason = (false, st) →
    returnPlace (st.s.tasks.getD ti default) rt ≠ 0 →
    ret st ti rt c reason ended worked =
      tailOf (leftFrom st (st.s.tasks.getD ti default) (returnPlace (st.s.tasks.getD ti default) rt)) ti
        (returnedTo (st.s.tasks.getD ti default) (returnPlace (st.s.tasks.getD ti default) rt)) c reason ended
        { worked with result := ResultFailed, returnedTo := returnPlace (st.s.tasks.getD ti default) rt }

/-- Task `a` at its review (2) in `state`, the reviewer's run raised at 50000 and its row completed at `h2`, its own pull
request open at `h2` and not on main (`Witnesses/HeldReview.lean`'s fixture). -/
def atReview (state : TaskState) : State :=
  { issue [{ task "a" line 2 with state }] [run "a" 1 Implementer 1, Witnesses.HeldReview.reviewerRun] with
    pullRequest := pull "h2" MergeStateClean, rows := [Witnesses.HeldReview.completedRow] }

/-- The stepping a return from `a`'s review starts from. -/
def passedStepping : Stepping := stepping (atReview TaskPassed)

/-- No input returns at `passedStepping`: its plan does not attest. -/
theorem noInputs : returnAttested passedStepping 0 default "the tests fail" = (false, passedStepping) := by
  have h : passedStepping.s.attests = false := rfl
  unfold returnAttested
  simp only [h, Bool.not_false, Bool.true_or, ↓reduceIte, Id.run_pure]

/-- The fault fires: the return names place 1, and the old return leaves `a` passed there. -/
theorem fires :
    returnPlace (passedStepping.s.tasks.getD 0 default) 0 = 1 ∧
    ((returnWorkOld passedStepping 0 0 default "the tests fail" default default).s.tasks.map
      (fun u => (u.«at», u.state))) = [(1, TaskPassed)] := by
  decide +kernel

/-- CLOSED: `ReturnRuns` refuses the old return. -/
theorem refutes : ¬ ReturnRuns returnWorkOld := fun h => by
  obtain ⟨h2, h3⟩ := fires
  have e := h passedStepping 0 0 default "the tests fail" default default noInputs (by rw [h2]; decide)
  rw [e] at h3
  revert h3
  decide +kernel

/-- The control: the copy meets `ReturnRuns` (`Rows.returnWork_eq`). -/
theorem control : ReturnRuns returnWork := fun st ti rt c reason ended worked hret hne =>
  returnWork_eq st ti rt c reason ended worked hret hne

/-- The control on the same stepping: the copy's return leaves `a` running at 1. On the copy's `step`, a person's request
for changes at `h2` returns `a` to 1 running, whether it passed or ran at its review. -/
theorem control_here :
    ((returnWork passedStepping 0 0 default "the tests fail" default default).s.tasks.map
      (fun u => (u.«at», u.state))) = [(1, TaskRunning)] ∧
    (step (atReview TaskPassed) Witnesses.HeldReview.review).1.tasks.map (fun u => (u.«at», u.state)) =
      [(1, TaskRunning)] ∧
    (step (atReview TaskRunning) Witnesses.HeldReview.review).1.tasks.map (fun u => (u.«at», u.state)) =
      [(1, TaskRunning)] := by
  decide +kernel

/-- info: 'Workflow.Faults.ReturnKeepsState.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.ReturnKeepsState.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.ReturnKeepsState.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.ReturnKeepsState.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here

end Workflow.Faults.ReturnKeepsState
