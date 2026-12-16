import Cores.Workflow.Rows.Rerun

/-!
# Review of rule 4: the controller is told again at 2H for a step the owner works

Row 4's design (`report-model-rows.md`, "Row 4"): "for a step the owner works, the controller is told at H
instead, and nothing more at 2H". At 8dde7084 `RerunRule` counted a `rerun-controller` notice wherever the count
reached `2H`, owner or not, which was the copy's `rerunTells` (its `2 * h` arm read no `owner`). The review at
9be6a081 showed that copy met the statement (`copy_satisfies := rerun_rule`) and that the statement refused the design
(`refutes_rule : ¬ RerunRule ownerOnce`). eb47b5dc gave the copy the design's `2H` arm, so `ownerOnce` is now the
copy, and `RerunRule`'s controller clause reads the owner at `2H`.

- `tellsTwice`: the witness, the copy's `returnWork` with its `rerunTells` before eb47b5dc (`twiceTells`), the copy
  that met the statement at 8dde7084.
- `copy_tells_once`: the copy's `step` now tells no one at `2H` for a step the owner works; with
  `Rerun.owner_worked` (told at `H`), the controller hears once in one stay.
- `control`: at the count 4, `tellsTwice` tells the controller and the copy tells no one; both write the same count.
- `copy_meets`: `RerunRule` holds of the copy, which follows the design.
- `refutes`: `RerunRule` refuses `tellsTwice`.
-/

namespace Workflow.Faults.ReviewRerunOwner2H

open Workflow Workflow.Rows Workflow.Rows.ReturnRule Workflow.Rows.Rerun Workflow.Rows.Fixtures

/-- The outliner, worked by the owner, before the implementer. -/
def ownerLine : List LineStep := [{ outliner with owner := true }, implementer]

/-- The copy's `step`: the owner's step fails with three runs again counted and the limit 2; the count reaches
4, twice the limit, and no one is told. -/
theorem copy_tells_once :
    let r := step (planState ownerLine 3 2) fails
    (r.1.tasks.getD 0 default).reruns = 4 ∧ toldOf NoticeRerunController "" r.2 = 0 ∧
      r.2.countP isRerunNotice = 0 := by
  decide

/-- The statement holds of the copy, which follows the design. -/
theorem copy_meets : RerunRule returnWork := rerun_rule

/-- The rerun tells before eb47b5dc: as the copy's, except that at `2H` the controller is told whether the owner
works the step or not. -/
def twiceTells (s : State) (t : Task) (again : Bool) : Bool × List Effect :=
  let h := s.rerunFreshAfter
  let step := (stepAt t t.«at»).1
  let notice (to kind why : String) : Effect := { (default : Effect) with
    kind := EffectNotice
    notice := { (default : Notice) with to, kind, task := t.id, place := t.«at», role := step.role, why } }
  let fresh := rerunFreshWords s.issue t.id t.«at» step.role t.reruns
  let still := rerunControllerWords s.issue t.id t.«at» step.role t.reruns
  if !again || h <= 0 then (false, [])
  else if t.reruns == h then
    if step.owner then (true, [notice "" NoticeRerunController fresh])
    else (true, [notice s.owner NoticeRerunFresh fresh])
  else if t.reruns == 2 * h then (false, [notice "" NoticeRerunController still])
  else (false, [])

/-- The copy's `returnWork` with `twiceTells` for `rerunTells`: the copy before eb47b5dc. -/
def tellsTwice (st : Stepping) (ti : Nat) (returnTo : Int64) (carried : Handoff) (reason : String) (round : Bool)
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
  let (fresh, rerunTold) := twiceTells st.s t again
  if fresh then
    let (effects, waited, held) := oweFreshFrom st.effects owed t.id
    st := { st with effects }
    if let some episode := waited then st := setAgentWaitFresh st episode
    if held then st := setChildrenWaitFresh st t.id
  for e in tells ++ rerunTold do
    st := (emit st e).2
  st := (emit st { (default : Effect) with kind := EffectEndStep, step := worked }).2
  return st

/-- The owner's step fails with three runs again counted and the limit 2. -/
def failing : Stepping := { s := planState ownerLine 3 2, effects := [], «at» := 200 }

/-- The control: at the count 4, `tellsTwice` tells the controller and the copy tells no one; both write the same
count. -/
theorem control :
    ((returnWork failing 0 0 default "" false default default).s.tasks.getD 0 default).reruns = 4 ∧
    ((tellsTwice failing 0 0 default "" false default default).s.tasks.getD 0 default).reruns = 4 ∧
    (returnWork failing 0 0 default "" false default default).effects.countP isRerunNotice = 0 ∧
    (tellsTwice failing 0 0 default "" false default default).effects.countP (isNoticeOf NoticeRerunController) = 1 := by
  decide

/-- The statement refuses the copy before eb47b5dc: it tells the controller at `2H` of an owner's step. -/
theorem refutes : ¬ RerunRule tellsTwice := by
  intro h
  obtain ⟨m, hm, -, -, -, -, -, -, -, hc, -, -⟩ := (h failing 0 0 default "" false default default (by decide)
    (by decide) (by decide) (by decide) (by decide) (by unfold ImplementsAtSteps; decide) (by unfold Working; decide)
    (fun h => absurd h (by decide)) (by decide) (by decide) (by decide) (by decide)).2.2.2.2.2
  have hm' : m = (tellsTwice failing 0 0 default "" false default default).effects := by rw [hm]; rfl
  rw [hm'] at hc
  exact absurd hc (by decide)

/-- info: 'Workflow.Faults.ReviewRerunOwner2H.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.ReviewRerunOwner2H
