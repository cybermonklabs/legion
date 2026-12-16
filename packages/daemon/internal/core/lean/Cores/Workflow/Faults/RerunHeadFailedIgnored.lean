import Cores.Workflow.Rows.RerunHeadFailed
import Cores.Workflow.Rows.Fixtures

/-!
# Row 4 on a failed head refused: a return to the task's own place that does not count

`ignoredHeadFailed` is the copy's `headFailed` as it counted before db9a2752: its arm for a task that implements
sets the count of runs again to 0 wherever the work goes back to. `RerunHeadFailed` refuses it: the CI of task `a`,
which implements at place 1 with one run again counted and the limit 2, fails at its current head; the work goes
back to `a`'s own place, and the count stays at 0 where the rule counts 2.
-/

namespace Workflow.Faults.RerunHeadFailedIgnored

open Workflow Workflow.Rows Workflow.Rows.Fixtures Workflow.Rows.HeadFailed Workflow.Rows.ReturnRule
  Workflow.Rows.FailedFix Workflow.Rows.Rerun Workflow.Rows.RerunHeadFailed

/-- The copy's `headFailed` with the count of runs again set to 0 on every return. -/
def ignoredHeadFailed (s : State) («at» : Core.Time) (hf : HeadFailed) : State × List Effect := Id.run do
  let (ti, found) := taskIndex s.tasks hf.task
  let t := s.tasks.getD ti default
  if !found || s.lingers || hf.head == "" || hf.head != t.pullHead ||
      !(t.state == TaskRunning || t.state == TaskPassed) || !(stepAt t t.«at»).2 then
    return (s, [])
  if t.lastReturn.head == hf.head then
    return repeatHeadFailed s «at» ti t hf
  let why := headFailedWords s.issue t.id hf
  let returned : HeadReturn := { head := hf.head, failing := hf.failing }
  let mut st : Stepping := { s, effects := [], «at» }
  st := mootOwed st (fun o => o.task == t.id) Core.EntrySuperseded
  st := forgetRunningAgent st t.id
  if implements t then
    let (target, _) := returnPlace t 0
    let again := target == t.«at»
    let (counted, tells) := countRound st.s
      { t with «at» := target, state := TaskRunning, wait := "", pass := t.pass + 1, passedHead := "",
               reruns := 0, lastReturn := returned } (ownPull t)
      t.«at»
    st := { st with s.tasks := putTask st.s.tasks ti counted }
    let owed := st.effects.length
    st := enter st counted true default why default
    let (fresh, rerunTold) := rerunTells st.s counted again
    if fresh then
      let (effects, waited, held) := oweFreshFrom st.effects owed t.id
      st := { st with effects }
      if let some episode := waited then st := setAgentWaitFresh st episode
      if held then st := setChildrenWaitFresh st t.id
    for e in tells ++ rerunTold do
      st := (emit st e).2
    st := endOpenRuns st t.id t.«at» target
    return (st.s, st.effects)
  let inputs := implementationInputs s.tasks t
  if inputs.all (fun id => onMain (taskOf s.tasks id).1) then
    let defectWhy := headFailedDefectWords s.issue t.id hf
    st := recordDefect st { task := t.id, place := t.«at», why := defectWhy }
    let cancelled := { t with state := TaskCancelled, wait := "", passedHead := "", joinedHead := "", joinedInputs := [] }
    st := { st with s.tasks := putTask st.s.tasks ti cancelled }
    st := (emit st { (default : Effect) with
      kind := EffectCancelTask, defect := { task := t.id, place := t.«at», why := defectWhy } }).2
    st := endOpenRuns st t.id t.«at» 0
    return (st.s, st.effects)
  let waiting := { t with state := TaskPassed, wait := "", joinedHead := "", joinedInputs := [], lastReturn := returned }
  st := { st with s.tasks := putTask st.s.tasks ti waiting }
  st := returnInputs st inputs { (default : FailedInput) with task := t.id, place := t.«at» } true default why
  st := endOpenRuns st t.id t.«at» 0
  return (st.s, st.effects)

/-- The copy's `step` with `ignoredHeadFailed` for a `head_failed`. -/
def stepIgnored (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventHeadFailed then ignoredHeadFailed s e.«at» e.headFailed else step s e

/-- Task `a`, implementing at place 1 at head `a1`, with one run again counted and the limit 2. -/
def implementing : State :=
  { issue [{ task "a" [implementer, tester] 1 with pullHead := "a1", reruns := 1 }] [run "a" 1 Implementer 1] with
    rerunFreshAfter := 2 }

/-- `a`'s CI fails at `a1`. -/
def ciAt : HeadFailed := { task := "a", head := "a1", kind := HeadFailedCI }

/-- The control: on the same failed head, the copy goes back to place 1, counts 2, starts a fresh agent and tells
the owner; `ignoredHeadFailed` goes back to place 1 too and counts 0, starts no fresh agent and tells no one. -/
theorem control :
    let c := step implementing (NewHeadFailed 200 ciAt)
    let f := stepIgnored implementing (NewHeadFailed 200 ciAt)
    (c.1.tasks.getD 0 default).«at» = 1 ∧ (c.1.tasks.getD 0 default).reruns = 2 ∧
      c.2.countP (freshStart "a") = 1 ∧ c.2.countP (isNoticeOf NoticeRerunFresh) = 1 ∧
      (f.1.tasks.getD 0 default).«at» = 1 ∧ (f.1.tasks.getD 0 default).reruns = 0 ∧
      f.2.countP (freshStart "a") = 0 ∧ f.2.countP (isNoticeOf NoticeRerunFresh) = 0 := by
  decide

/-- The return to `a`'s own place leaves the count at 0 where the rule counts 2. The state keeps the contract on
effect ids (it holds no agent wait and owes nothing), and `a`'s work goes back to place 1, its own. -/
theorem refutes : ¬ RerunHeadFailed stepIgnored := by
  intro h
  have hcur : CurrentHead implementing ciAt := by decide
  obtain ⟨-, hag, -⟩ := (h implementing 200 ciAt hcur).2 (by decide) (by decide) (by decide) (by decide)
    (by decide) _ (returnPlace_spec _ 0 (by decide) (by decide)).1 (by unfold Working; decide)
  exact absurd (hag (by decide)) (by decide)

/-- info: 'Workflow.Faults.RerunHeadFailedIgnored.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.RerunHeadFailedIgnored
