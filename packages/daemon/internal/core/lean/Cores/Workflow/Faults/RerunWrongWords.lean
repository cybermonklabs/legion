import Cores.Workflow.Rows.Rerun

/-!
# Row 4 refused: the owner told with the controller's words

`wrongWords` is the copy's `returnWork` with one change: the owner's `rerun-fresh` notice carries the words the
controller is told at twice the limit (`rerunControllerWords`, "still fails") instead of the fresh agent's
(`rerunFreshWords`). It tells the right recipient, of the right kind, naming the right task and place, at the right
count, so it met the clauses that pinned only `to`, `task` and `place` (`control`). `RerunRule`, which states each
notice whole, refuses it: the outliner of task `a` fails with the limit 2 and one run again counted.
-/

namespace Workflow.Faults.RerunWrongWords

open Workflow Workflow.Rows Workflow.Rows.ReturnRule Workflow.Rows.Rerun Workflow.Rows.Fixtures

/-- `rerunTells`, with the owner's notice in the controller's words. -/
def wrongWordsTells (s : State) (t : Task) (again : Bool) : Bool × List Effect :=
  let h := s.rerunFreshAfter
  let step := (stepAt t t.«at»).1
  let notice (to kind why : String) : Effect :=
    { (default : Effect) with
      kind := EffectNotice
      notice := { (default : Notice) with to, kind, task := t.id, place := t.«at», role := step.role, why } }
  let fresh := rerunFreshWords s.issue t.id t.«at» step.role t.reruns
  let still := rerunControllerWords s.issue t.id t.«at» step.role t.reruns
  if !again || h <= 0 then (false, [])
  else if t.reruns == h then
    if step.owner then (true, [notice "" NoticeRerunController fresh])
    else (true, [notice s.owner NoticeRerunFresh still])
  else if t.reruns == 2 * h then (false, [notice "" NoticeRerunController still])
  else (false, [])

/-- The copy's `returnWork` with `wrongWordsTells` for `rerunTells`. -/
def wrongWords (st : Stepping) (ti : Nat) (returnTo : Int64) (carried : Handoff) (reason : String) (round : Bool)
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
  let (fresh, rerunTold) := wrongWordsTells st.s t again
  if fresh then
    let (effects, waited, held) := oweFreshFrom st.effects owed t.id
    st := { st with effects }
    if let some episode := waited then st := setAgentWaitFresh st episode
    if held then st := setChildrenWaitFresh st t.id
  for e in tells ++ rerunTold do
    st := (emit st e).2
  st := (emit st { (default : Effect) with kind := EffectEndStep, step := worked }).2
  return st

/-- The outliner of task `a` fails with the limit 2 and one run again counted. -/
def failing : Stepping := { s := planState [outliner, implementer] 1 2, effects := [], «at» := 200 }

/-- The control: `wrongWords` met the clauses that pinned only the recipient, the task and the place of the owner's
notice, and told it as often as the copy; only its words differ from the copy's. -/
theorem control :
    (∀ e ∈ (wrongWords failing 0 0 default "" false default default).effects, isNoticeOf NoticeRerunFresh e = true →
      e.notice.to = failing.s.owner ∧ e.notice.task = (failing.s.tasks.getD 0 default).id ∧
        e.notice.place = (failing.s.tasks.getD 0 default).«at») ∧
    (wrongWords failing 0 0 default "" false default default).effects.countP (isNoticeOf NoticeRerunFresh) = 1 ∧
    (returnWork failing 0 0 default "" false default default).effects.countP (isNoticeOf NoticeRerunFresh) = 1 ∧
    (wrongWords failing 0 0 default "" false default default).effects.map (fun e => { e with notice.why := "" }) =
      (returnWork failing 0 0 default "" false default default).effects.map (fun e => { e with notice.why := "" }) ∧
    (wrongWords failing 0 0 default "" false default default).effects ≠
      (returnWork failing 0 0 default "" false default default).effects := by
  decide

/-- The owner's notice carries the controller's words where the rule's notice carries the fresh agent's. -/
theorem refutes : ¬ RerunRule wrongWords := by
  intro h
  obtain ⟨m, hm, -, -, -, -, -, -, hfn, -⟩ := (h failing 0 0 default "" false default default (by decide)
    (by decide) (by decide) (by decide) (by decide) (by unfold ImplementsAtSteps; decide) (by unfold Working; decide)
    (fun h => absurd h (by decide)) (by decide) (by decide) (by decide) (by decide)).2.2.2.2.2
  have hm' : m = (wrongWords failing 0 0 default "" false default default).effects := by rw [hm]; rfl
  rw [hm'] at hfn
  exact absurd hfn (by decide)

/-- info: 'Workflow.Faults.RerunWrongWords.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.RerunWrongWords
