import Cores.Workflow.Rows.FailedFix

/-!
# Planted fault: every return counts a round

`returnWorkCountsAll` is the copy's `returnWork` with the obvious wrong reading of row 5: every
return counts a round, a failed tester's return to its implementer too. `refutes` shows that
`NonFixUncounted`, the rule's other side, does not hold of it, on the tester's failure of `testing`.
-/

namespace Workflow.Faults.FailedFixCountsAll

open Workflow Workflow.Rows Workflow.Rows.FailedFix

def returnWorkCountsAll (st : Stepping) (ti : Nat) (returnTo : Int64) (carried : Handoff) (reason : String)
    (round : Bool) (ended : Notice) (worked : StepRecord) : Stepping := Id.run do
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
  let (target, _) := returnPlace t returnTo
  if target == 0 then
    return st
  t := { t with wait := "" }
  let worked := { worked with result := ResultFailed, returnedTo := target }
  let «from» := t.«at»
  t := { t with «at» := target, pass := t.pass + 1 }
  let (counted, tells) := countRound st.s t st.s.pullRequest «from»
  t := counted
  st := { st with s.tasks := putTask st.s.tasks ti t }
  st := enter st t true carried reason ended
  for e in tells do
    st := (emit st e).2
  st := (emit st { (default : Effect) with kind := EffectEndStep, step := worked }).2
  return st

def testerFailing : Stepping := { s := testing, effects := [], «at» := 200 }

theorem refutes : ¬ NonFixUncounted returnWorkCountsAll := by
  intro h
  have := h testerFailing 0 0 default "" default default (by decide) (by decide) (by decide) (by decide) (by decide)
    (by decide) ⟨0, by unfold ImplBefore; decide⟩ (by decide)
  exact absurd this (by decide)

/-- info: 'Workflow.Faults.FailedFixCountsAll.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.FailedFixCountsAll
