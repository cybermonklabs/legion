import Cores.Workflow.Rows.FailedFix

/-!
# Planted fault: a failed fix's return to the step before it counts no round (today's rule)

`returnWorkToday` is the copy's `returnWork` as LEGION's no-stop core left it (cc1283c4,
`core/step.go:337-390` at 9b29d915): `returnPlace` says only whether the step runs again itself, so
a failed fix that returns to an earlier implementation step counts no round. `refutes` shows that
`FailedFixRule` (row 5) does not hold of it, on the fixer's failure of `refixing`.
-/

namespace Workflow.Faults.FailedFixUncounted

open Workflow Workflow.Rows Workflow.Rows.FailedFix

def returnPlaceToday (t : Task) (returnTo : Int64) : Int64 × Bool :=
  if returnTo > 0 then (returnTo, false)
  else
    let target := returnTarget t
    if target != 0 then (target, false) else (t.«at», true)

def returnWorkToday (st : Stepping) (ti : Nat) (returnTo : Int64) (carried : Handoff) (reason : String)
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
  let (target, again) := returnPlaceToday t returnTo
  if target == 0 then
    return st
  t := { t with wait := "" }
  let worked := { worked with result := ResultFailed, returnedTo := target }
  let «from» := t.«at»
  t := { t with «at» := target, pass := t.pass + 1 }
  let mut tells : List Effect := []
  if round || again then
    let (counted, told) := countRound st.s t st.s.pullRequest «from»
    t := counted
    tells := told
  st := { st with s.tasks := putTask st.s.tasks ti t }
  st := enter st t true carried reason ended
  for e in tells do
    st := (emit st e).2
  st := (emit st { (default : Effect) with kind := EffectEndStep, step := worked }).2
  return st

def fixerFailing : Stepping := { s := refixing, effects := [], «at» := 200 }

/-- Today's rule returns the fixer's work to the coder's step and leaves the task's rounds at 0. -/
theorem today_counts_nothing :
    ((returnWorkToday fixerFailing 0 0 default "" false default default).s.tasks.getD 0 default).«at» = 1 ∧
      ((returnWorkToday fixerFailing 0 0 default "" false default default).s.tasks.getD 0 default).rounds = 0 := by
  decide

theorem refutes : ¬ FailedFixRule returnWorkToday := by
  intro h
  have := (h fixerFailing 0 0 default "" false default default (by decide) (by decide)
    (by unfold FixAt; decide) (by decide)).2.2.1 (by decide)
  exact absurd this (by decide)

/-- info: 'Workflow.Faults.FailedFixUncounted.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.FailedFixUncounted
