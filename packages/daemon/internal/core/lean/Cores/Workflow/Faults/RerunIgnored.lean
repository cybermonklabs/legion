import Cores.Workflow.Rows.Rerun

/-!
# Row 4 refused: a return that ignores the runs again

`ignoredReturn` is the copy's `returnWork` as it stood at commit 8a5ec4fb, before row 4: it does not count the
run again, does not start it fresh and tells no one. `RerunRule` refuses it: the outliner of task `a` fails, with
the limit 2 and one run again counted, the work goes back to the outliner's own place, and the count stays at 1.
-/

namespace Workflow.Faults.RerunIgnored

open Workflow Workflow.Rows Workflow.Rows.ReturnRule Workflow.Rows.Rerun Workflow.Rows.Fixtures

/-- `returnWork` at commit 8a5ec4fb. -/
def ignoredReturn (st : Stepping) (ti : Nat) (returnTo : Int64) (carried : Handoff) (reason : String) (round : Bool)
    (ended : Notice) (worked : StepRecord) : Stepping := Id.run do
  let (why, isDefect) := defectOf st.s (st.s.tasks.getD ti default) returnTo
  if isDefect then
    let t := st.s.tasks.getD ti default
    let st := (emit st { (default : Effect) with
      kind := EffectRecordDefect, defect := { task := t.id, place := t.«at», why } }).2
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
  t := { t with «at» := target, pass := t.pass + 1 }
  let mut tells : List Effect := []
  if round || counts then
    let (counted, told) := countRound st.s t st.s.pullRequest «from»
    t := counted
    tells := told
  st := { st with s.tasks := putTask st.s.tasks ti t }
  st := enter st t true carried reason ended
  for e in tells do
    st := (emit st e).2
  st := (emit st { (default : Effect) with kind := EffectEndStep, step := worked }).2
  return st

/-- The outliner of task `a` fails with the limit 2 and one run again counted. -/
def failing : Stepping := { s := planState [outliner, implementer] 1 2, effects := [], «at» := 200 }

/-- The control: the copy counts the run again where `ignoredReturn` keeps the count. -/
theorem control :
    ((returnWork failing 0 0 default "" false default default).s.tasks.getD 0 default).reruns = 2 ∧
    ((ignoredReturn failing 0 0 default "" false default default).s.tasks.getD 0 default).reruns = 1 := by
  decide

/-- The run again is not counted: the count stays at 1 where the rule counts 2. -/
theorem refutes : ¬ RerunRule ignoredReturn := by
  intro h
  have hc := (h failing 0 0 default "" false default default (by decide) (by decide) (by decide) (by decide)
    (by decide) (by unfold ImplementsAtSteps; decide) (by unfold Working; decide) (fun h => absurd h (by decide))
    (by decide) (by decide) (by decide) (by decide)).1 (by decide)
  exact absurd hc (by decide)

/-- info: 'Workflow.Faults.RerunIgnored.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.RerunIgnored
