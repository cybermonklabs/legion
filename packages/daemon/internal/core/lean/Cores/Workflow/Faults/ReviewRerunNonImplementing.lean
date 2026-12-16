import Cores.Workflow.Faults.RerunIgnored

/-!
# Review of rule 4: a task that implements nothing is outside the statement

At 8dde7084 `RerunRule` took `implements T = true` from `ReturnRule` (row 5). Rule 4 counts the runs again of any
step, and the copy runs again a failed step of a task that implements nothing, counts it, starts it fresh at the limit
and tells the owner (`copy_runs_again`, through the copy's `step`). `skipsNonImplementing` is the copy's `returnWork`
for a task that implements and 8a5ec4fb's `returnWork` (`RerunIgnored.ignoredReturn`: no count, no fresh start, no
notice) for one that does not. The review at 9be6a081 proved it met that statement (`skips_rerun`): on every task the
statement read it is the copy (`skips_eq`). It meets `ReturnWhole` (`skips_whole`).

The same tasks' reset at the settle's rejoin (`rejoinAttester`, `Attest.lean:709`, which acts only on a task that
implements nothing) was named by no theorem: `rejoinKeeps`, which keeps the count where the place changes, differs
from the copy on `rejoined` (`rejoin_control`).

`RerunRule` now reads every task whose work goes back (`WorkReturns`) and refuses `skipsNonImplementing`
(`refutes`); `RejoinRule` states the rejoin's count and refuses `rejoinKeeps` (`rejoin_refutes`).
-/

namespace Workflow.Faults.ReviewRerunNonImplementing

open Workflow Workflow.Rows Workflow.Rows.ReturnRule Workflow.Rows.Rerun Workflow.Rows.Fixtures
  Workflow.Faults.RerunIgnored

/-- Rule 4 for a task that implements; nothing of it for a task that does not. -/
def skipsNonImplementing (st : Stepping) (ti : Nat) (returnTo : Int64) (carried : Handoff) (reason : String)
    (round : Bool) (ended : Notice) (worked : StepRecord) : Stepping :=
  if implements (st.s.tasks.getD ti default) = true then returnWork st ti returnTo carried reason round ended worked
  else ignoredReturn st ti returnTo carried reason round ended worked

/-- On every task that implements, the only tasks the statement of 8dde7084 read, `skipsNonImplementing` is the
copy. -/
theorem skips_eq {st : Stepping} {ti : Nat} (rt : Int64) (c : Handoff) (reason : String) (round : Bool)
    (ended : Notice) (worked : StepRecord) (h : implements (st.s.tasks.getD ti default) = true) :
    skipsNonImplementing st ti rt c reason round ended worked = returnWork st ti rt c reason round ended worked :=
  ite_eq_left h

theorem skips_whole : ReturnWhole skipsNonImplementing := by
  refine ⟨fun st ti rt c reason round ended worked h1 h2 h3 h4 h5 h6 h7 h8 => ?_,
    fun st ti rt c reason round ended worked h1 h2 h3 h4 h5 h6 h7 h8 => ?_⟩
  · rw [skips_eq rt c reason round ended worked h3]
    exact return_rule st ti rt c reason round ended worked h1 h2 h3 h4 h5 h6 h7 h8
  · rw [skips_eq rt c reason round ended worked h3]
    exact return_exact st ti rt c reason round ended worked h1 h2 h3 h4 h5 h6 h7 h8

/-- info: 'Workflow.Faults.ReviewRerunNonImplementing.skips_whole' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms skips_whole

/-- Task `a`, the outliner alone (a planning step that neither implements nor attests), one run again counted,
the limit 2. -/
def planOnly : List LineStep := [outliner]

/-- The copy's `step`: the outliner of a task that implements nothing fails; the step runs again, the count
reaches the limit, the start is fresh and the owner is told. -/
theorem copy_runs_again :
    let r := step (planState planOnly 1 2) fails
    implements (planTask planOnly 1) = false ∧
    (r.1.tasks.getD 0 default).«at» = 1 ∧ (r.1.tasks.getD 0 default).reruns = 2 ∧
    r.2.countP (freshStart "a") = 1 ∧ toldOf NoticeRerunFresh owner r.2 = 1 := by
  decide

/-- The same failure through `returnWork`. -/
def failingNI : Stepping := { s := planState planOnly 1 2, effects := [], «at» := 200 }

/-- The control: on it the copy counts, starts fresh and tells; `skipsNonImplementing` does none of these. -/
theorem control :
    ((returnWork failingNI 0 0 default "" false default default).s.tasks.getD 0 default).reruns = 2 ∧
    (returnWork failingNI 0 0 default "" false default default).effects.countP (freshStart "a") = 1 ∧
    (returnWork failingNI 0 0 default "" false default default).effects.countP isRerunNotice = 1 ∧
    ((skipsNonImplementing failingNI 0 0 default "" false default default).s.tasks.getD 0 default).reruns = 1 ∧
    (skipsNonImplementing failingNI 0 0 default "" false default default).effects.countP (freshStart "a") = 0 ∧
    (skipsNonImplementing failingNI 0 0 default "" false default default).effects.countP isRerunNotice = 0 := by
  decide

/-- The statement refuses `skipsNonImplementing`: the outliner's work goes back to its own place, and the count
stays at 1 where the rule counts 2. -/
theorem refutes : ¬ RerunRule skipsNonImplementing := by
  intro h
  have hc := (h failingNI 0 0 default "" false default default (by decide) (by decide) (by decide) (by decide)
    (by decide) (by unfold ImplementsAtSteps; decide) (by unfold Working; decide) (fun h => absurd h (by decide))
    (by decide) (by decide) (by decide) (by decide)).1 (by decide)
  exact absurd hc (by decide)

/-- info: 'Workflow.Faults.ReviewRerunNonImplementing.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

/-- The copy's `rejoinAttester`, keeping the count of runs again wherever the task rejoins. -/
def rejoinKeeps (st : Stepping) (ti : Nat) : Stepping := Id.run do
  let mut st := st
  let mut t := st.s.tasks.getD ti default
  let place := firstAttesting t
  let (step, ok) := stepAt t place
  if implements t || !ok then
    return st
  let «from» := standing t
  st := mootOwed st (fun o => o.task == t.id) Core.EntrySuperseded
  t := { t with «at» := place, state := TaskRunning, wait := WaitJoin, pass := t.pass + 1,
                joinAttempt := t.joinAttempt + 1 }
  st := { st with s.tasks := putTask st.s.tasks ti t }
  st := (emit st { (default : Effect) with
    kind := EffectJoin
    join := { task := t.id, attempt := t.joinAttempt, role := step.role, place, phase := step.phase, «from»,
              reason := rejoinReason } }).2
  return st

/-- Task `a` of the outliner and the tester (its first attesting step, place 2), at the outliner with three runs
again counted. -/
def rejoined : Stepping :=
  { s := planState [outliner, tester] 3 2, effects := [], «at» := 200 }

/-- The control: the rejoin moves `a` to place 2; the copy sets the count to 0, `rejoinKeeps` keeps 3. -/
theorem rejoin_control :
    ((rejoinAttester rejoined 0).s.tasks.getD 0 default).«at» = 2 ∧
    ((rejoinAttester rejoined 0).s.tasks.getD 0 default).reruns = 0 ∧
    ((rejoinKeeps rejoined 0).s.tasks.getD 0 default).«at» = 2 ∧
    ((rejoinKeeps rejoined 0).s.tasks.getD 0 default).reruns = 3 := by
  decide

/-- The rejoin's statement refuses `rejoinKeeps`: `a` moves from place 1 to place 2 with its count kept at 3. -/
theorem rejoin_refutes : ¬ RejoinRule rejoinKeeps := by
  intro h
  have hc := (h rejoined 0).2.1 (by decide)
  exact absurd hc (by decide)

/-- info: 'Workflow.Faults.ReviewRerunNonImplementing.rejoin_refutes' depends on axioms: [propext] -/
#guard_msgs in #print axioms rejoin_refutes

end Workflow.Faults.ReviewRerunNonImplementing
