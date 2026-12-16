import Cores.Workflow.Rows.Rerun

/-!
# Row 4 refused: a fresh agent at every multiple of the limit

`everyMultiple` is the copy's `returnWork` with its rerun tells read as "every multiple of `N`": wherever the count
is a positive multiple of the limit, the run again starts fresh and the owner is told. Row 4 starts it fresh only
at `N`, and at `2N` tells the controller. `RerunRule` refuses it: the outliner of task `a` fails with the limit 2
and three runs again counted, the count reaches 4, and the run again starts fresh.
-/

namespace Workflow.Faults.RerunEveryMultiple

open Workflow Workflow.Rows Workflow.Rows.ReturnRule Workflow.Rows.Rerun Workflow.Rows.Fixtures

/-- The rerun tells, fresh with the owner told at every positive multiple of the limit. -/
def everyMultipleTells (s : State) (t : Task) (again : Bool) : Bool × List Effect :=
  let h := s.rerunFreshAfter
  let step := (stepAt t t.«at»).1
  let why := rerunFreshWords s.issue t.id t.«at» step.role t.reruns
  let notice : Notice :=
    { (default : Notice) with to := s.owner, kind := NoticeRerunFresh, task := t.id, place := t.«at», role := step.role, why }
  if !again || h <= 0 then (false, [])
  else if t.reruns % h == 0 then (true, [{ (default : Effect) with kind := EffectNotice, notice }])
  else (false, [])

/-- The copy's `returnWork` with `everyMultipleTells` for `rerunTells`. -/
def everyMultiple (st : Stepping) (ti : Nat) (returnTo : Int64) (carried : Handoff) (reason : String) (round : Bool)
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
  t := { t with «at» := target, pass := t.pass + 1, reruns := if again then t.reruns + 1 else 0 }
  let mut tells : List Effect := []
  if round || counts then
    let (counted, told) := countRound st.s t st.s.pullRequest «from»
    t := counted
    tells := told
  st := { st with s.tasks := putTask st.s.tasks ti t }
  let owed := st.effects.length
  st := enter st t true carried reason ended
  let (fresh, rerunTold) := everyMultipleTells st.s t again
  if fresh then
    let (effects, waited, held) := oweFreshFrom st.effects owed t.id
    st := { st with effects }
    if let some episode := waited then st := setAgentWaitFresh st episode
    if held then st := setChildrenWaitFresh st t.id
  for e in tells ++ rerunTold do
    st := (emit st e).2
  st := (emit st { (default : Effect) with kind := EffectEndStep, step := worked }).2
  return st

/-- The outliner of task `a` fails with the limit 2 and three runs again counted. -/
def failing : Stepping := { s := planState [outliner, implementer] 3 2, effects := [], «at» := 200 }

/-- The control: at the count 4, twice the limit, the copy starts no fresh agent and tells the controller, where
`everyMultiple` starts one and tells the owner. -/
theorem control :
    (returnWork failing 0 0 default "" false default default).effects.countP (freshStart "a") = 0 ∧
    (returnWork failing 0 0 default "" false default default).effects.countP
      (isNoticeOf NoticeRerunController) = 1 ∧
    (everyMultiple failing 0 0 default "" false default default).effects.countP (freshStart "a") = 1 ∧
    (everyMultiple failing 0 0 default "" false default default).effects.countP (isNoticeOf NoticeRerunFresh) = 1 := by
  decide

/-- The run again at twice the limit starts fresh where the rule starts none. -/
theorem refutes : ¬ RerunRule everyMultiple := by
  intro h
  obtain ⟨m, hm, hfr, -⟩ := (h failing 0 0 default "" false default default (by decide) (by decide) (by decide)
    (by decide) (by decide) (by unfold ImplementsAtSteps; decide) (by unfold Working; decide)
    (fun h => absurd h (by decide)) (by decide) (by decide) (by decide) (by decide)).2.2.2.2.2
  have hm' : m = (everyMultiple failing 0 0 default "" false default default).effects := by rw [hm]; rfl
  rw [hm'] at hfr
  exact absurd hfr (by decide)

/-- info: 'Workflow.Faults.RerunEveryMultiple.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.RerunEveryMultiple
