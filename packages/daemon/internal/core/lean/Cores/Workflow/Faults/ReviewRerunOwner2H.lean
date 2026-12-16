import Cores.Workflow.Rows.Rerun

/-!
# Review of rule 4: the controller is told again at 2H for a step the owner works

Row 4's design (`report-model-rows.md`, "Row 4"): "for a step the owner works, the controller is told at H
instead, and nothing more at 2H". `RerunRule` counts a `rerun-controller` notice wherever the count reaches `2H`,
owner or not, which is the copy's `rerunTells` (its `2 * h` arm reads no `owner`).

- `copy_tells_again`: the copy's `step` tells the controller at `2H` for a step the owner works; with
  `Rerun.owner_worked` (told at `H`), the controller hears twice in one stay.
- `copy_satisfies`: `RerunRule` holds of that copy (it is `rerun_rule`).
- `refutes_rule`: `RerunRule` refuses `ownerOnce`, the copy with the design's words (nothing at `2H` where the owner
  works the step).
-/

namespace Workflow.Faults.ReviewRerunOwner2H

open Workflow Workflow.Rows Workflow.Rows.ReturnRule Workflow.Rows.Rerun Workflow.Rows.Fixtures

/-- The outliner, worked by the owner, before the implementer. -/
def ownerLine : List LineStep := [{ outliner with owner := true }, implementer]

/-- The copy's `step`: the owner's step fails with three runs again counted and the limit 2; the count reaches
4, twice the limit, and the controller is told. -/
theorem copy_tells_again :
    let r := step (planState ownerLine 3 2) fails
    (r.1.tasks.getD 0 default).reruns = 4 ∧ toldOf NoticeRerunController "" r.2 = 1 := by
  decide

/-- The copy meets the statement. -/
theorem copy_satisfies : RerunRule returnWork := rerun_rule

/-- The design's rerun tells: as the copy's, except that no notice is told at `2H` where the owner works the
step. -/
def ownerOnceTells (s : State) (t : Task) (again : Bool) : Bool × List Effect :=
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
  else if t.reruns == 2 * h && !step.owner then (false, [notice "" NoticeRerunController still])
  else (false, [])

/-- The copy's `returnWork` with `ownerOnceTells` for `rerunTells`. -/
def ownerOnce (st : Stepping) (ti : Nat) (returnTo : Int64) (carried : Handoff) (reason : String) (round : Bool)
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
  let (fresh, rerunTold) := ownerOnceTells st.s t again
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

/-- The control: at the count 4 the copy tells the controller and `ownerOnce` tells no one; both write the same
count. -/
theorem control :
    ((returnWork failing 0 0 default "" false default default).s.tasks.getD 0 default).reruns = 4 ∧
    ((ownerOnce failing 0 0 default "" false default default).s.tasks.getD 0 default).reruns = 4 ∧
    (returnWork failing 0 0 default "" false default default).effects.countP (isNoticeOf NoticeRerunController) = 1 ∧
    (ownerOnce failing 0 0 default "" false default default).effects.countP isRerunNotice = 0 := by
  decide

/-- The statement refuses the design's words: it demands the controller's notice at `2H` of an owner's step. -/
theorem refutes_rule : ¬ RerunRule ownerOnce := by
  intro h
  obtain ⟨m, hm, -, -, -, -, -, -, -, hc, -, -⟩ := (h failing 0 0 default "" false default default (by decide)
    (by decide) (by decide) (by decide) (by decide) (by unfold ImplementsAtSteps; decide) (by unfold Working; decide)
    (fun h => absurd h (by decide)) (by decide) (by decide)).2.2.2
  have hm' : m = (ownerOnce failing 0 0 default "" false default default).effects := by rw [hm]; rfl
  rw [hm'] at hc
  exact absurd hc (by decide)

/-- info: 'Workflow.Faults.ReviewRerunOwner2H.refutes_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_rule

end Workflow.Faults.ReviewRerunOwner2H
