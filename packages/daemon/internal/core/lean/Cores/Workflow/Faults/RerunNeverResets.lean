import Cores.Workflow.Rows.Rerun

/-!
# Row 4 refused: a return elsewhere that keeps the count

`neverResets` is the copy's `returnWork` with one change: a return to another place keeps the task's count of runs
again instead of setting it to 0. `RerunRule` refuses it: the tester of task `a` fails with four runs again
counted, the work goes back to the implementer, and the count stays at 4.
-/

namespace Workflow.Faults.RerunNeverResets

open Workflow Workflow.Rows Workflow.Rows.ReturnRule Workflow.Rows.Rerun Workflow.Rows.Fixtures

/-- The copy's `returnWork`, keeping the count where the place changes. -/
def neverResets (st : Stepping) (ti : Nat) (returnTo : Int64) (carried : Handoff) (reason : String) (round : Bool)
    (ended : Notice) (worked : StepRecord) : Stepping := Id.run do
  let (why, isDefect) := defectOf st.s (st.s.tasks.getD ti default) returnTo
  if isDefect then
    let t := st.s.tasks.getD ti default
    let st := recordDefect st { task := t.id, place := t.«at», why }
    return moveOn st ti carried ended { worked with result := ResultFailed }
  let waited := (st.s.tasks.getD ti default).wait == WaitAttestation
  let (returned, st) := returnAttested st ti carried round
  if returned then
    if !waited then
      return (emit st { (default : Effect) with kind := EffectEndStep, step := { worked with result := ResultFailed } }).2
    return st
  let mut st := st
  let mut t := st.s.tasks.getD ti default
  let (target, counts) := returnPlace t returnTo
  if target == 0 then
    return st
  t := { t with wait := "" }
  let worked := { worked with result := ResultFailed, returnedTo := target }
  let «from» := t.«at»
  let again := target == «from»
  t := { t with «at» := target, pass := t.pass + 1, reruns := if again then t.reruns + 1 else t.reruns }
  let mut tells : List Effect := []
  if round || counts then
    let (counted, told) := countRound st.s t st.s.pullRequest «from»
    t := counted
    tells := told
  st := { st with s.tasks := putTask st.s.tasks ti t }
  let owed := st.effects.length
  st := enter st t true carried reason ended
  let (fresh, rerunTold) := rerunTells st.s t again
  if fresh then
    let (effects, waited, held) := oweFreshFrom st.effects owed t.id
    st := { st with effects }
    if let some episode := waited then st := setAgentWaitFresh st episode
    if held then st := setChildrenWaitFresh st t.id
  for e in tells ++ rerunTold do
    st := (emit st e).2
  st := (emit st { (default : Effect) with kind := EffectEndStep, step := worked }).2
  return st

/-- The tester of task `a`, after its implementer, fails with four runs again counted and the limit 5. -/
def failing : Stepping :=
  { s := { issue [{ task "a" [implementer, tester] 2 with reruns := 4 }] [run "a" 2 Tester 1] with
      rerunFreshAfter := 5 }
    effects := [], «at» := 200 }

/-- The control: the copy sets the count to 0 where `neverResets` keeps it, and both return to place 1. -/
theorem control :
    ((returnWork failing 0 0 default "" false default default).s.tasks.getD 0 default).«at» = 1 ∧
    ((returnWork failing 0 0 default "" false default default).s.tasks.getD 0 default).reruns = 0 ∧
    ((neverResets failing 0 0 default "" false default default).s.tasks.getD 0 default).«at» = 1 ∧
    ((neverResets failing 0 0 default "" false default default).s.tasks.getD 0 default).reruns = 4 := by
  decide

/-- The return to another place keeps the count at 4 where the rule sets it to 0. -/
theorem refutes : ¬ RerunRule neverResets := by
  intro h
  have hc := (h failing 0 0 default "" false default default (by decide) (by decide) (by decide) (by decide)
    (by decide) (by unfold ImplementsAtSteps; decide) (by unfold Working; decide) (fun h => absurd h (by decide))
    (by decide) (by decide) (by decide) (by decide)).2.1 (by decide)
  exact absurd hc (by decide)

/-- info: 'Workflow.Faults.RerunNeverResets.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.RerunNeverResets
