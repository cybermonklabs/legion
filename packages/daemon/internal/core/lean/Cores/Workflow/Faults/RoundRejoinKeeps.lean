import Cores.Workflow.MergeKept
import Cores.Workflow.Rows.Fixtures

/-!
# RoundRejoinKeeps: a rejoin moves an attester off its merge with its reruns still owed

The rejoin before LEGION's answer (a) of 2026-12-18 16:54Z: the settle's rejoin of an attester whose inputs moved
(`rejoinAttester`) sends the task back to its first attesting step with its `reruns` kept. A task that attests an input,
at its merge (3), its review step (2) owed again: the planted rejoin moves it to its testing step (1) with the rerun of
place 2 still owed, so the stale step would run again where the task no longer stands at its merge.

- `refutes`: `RejoinKeepsMerge` refuses this rejoin (a rejoin is a return out of the merge, LEGION's Q2).
- `control`: the copy meets it (`rejoinAttester_keeps_merge`); `control_here` reads it on the same task: the copy's
  rejoin leaves it owing no rerun.
-/

namespace Workflow.Faults.RoundRejoinKeeps

open Workflow Workflow.MergeKept Workflow.Rows.Fixtures

/-- The copy's `rejoinAttester` before 16:54Z: the task's reruns kept. The rest follows the copy at c2101c3a, the end of
an open round obligation (kind `ObligationRound`, INFRA-6532 spec R7, revised 2026-12-19) and the clear of the rejoined
round included. -/
def rejoinAttester (st : Stepping) (ti : Nat) : Stepping := Id.run do
  let mut st := st
  let mut t := st.s.tasks.getD ti default
  let place := firstAttesting t
  let (step, ok) := stepAt t place
  if implements t || !ok then
    return st
  let «from» := standing t
  st := mootOwed st (fun o => o.task == t.id) Core.EntrySuperseded
  if t.round != 0 then
    st := (emit st { (default : Effect) with
      kind := EffectMoot
      moot := { kind := ObligationRound, subject := roundSubject st.s.issue t.id, episode := t.round,
                by_ := Core.NoLongerWanted } }).2
  t := { t with «at» := place, state := TaskRunning, wait := WaitJoin, pass := t.pass + 1,
                joinAttempt := t.joinAttempt + 1, round := 0 }
  st := { st with s.tasks := putTask st.s.tasks ti t }
  st := clearRejoinedRound st t place step
  st := (emit st { (default : Effect) with
    kind := EffectJoin
    join := { task := t.id, attempt := t.joinAttempt, role := step.role, place, phase := step.phase, «from»,
              reason := rejoinReason } }).2
  return st

/-- Test (1, attesting its input), review (2), merge (3): a line that implements nothing. -/
def line : List LineStep :=
  [tester, lineStep Reviewing Reviewer false false TypeReview, lineStep Merging Merger false false ""]

/-- Task `a` at its merge (3), its review step (2) owed again. -/
def atMerge : Stepping :=
  { s := issue [{ task "a" line 3 with reruns := [2] }] [], effects := [], «at» := 300 }

/-- The fault fires: the planted rejoin moves task `a` to its testing step with the rerun of place 2 still owed. -/
theorem fires :
    standing (atMerge.s.tasks.getD 0 default) = Merging ∧ (atMerge.s.tasks.getD 0 default).reruns ≠ [] ∧
    standing ((rejoinAttester atMerge 0).s.tasks.getD 0 default) ≠ Merging ∧
    ((rejoinAttester atMerge 0).s.tasks.getD 0 default).reruns = [2] := by
  decide +kernel

/-- CLOSED: `RejoinKeepsMerge` refuses a rejoin that keeps the owed reruns. -/
theorem refutes : ¬ RejoinKeepsMerge rejoinAttester := fun h => by
  obtain ⟨h1, h2, h3, h4⟩ := fires
  rcases h atMerge 0 h1 h2 with hm | hr
  · exact h3 hm
  · rw [h4] at hr
    exact absurd hr (by decide)

theorem control : RejoinKeepsMerge Workflow.rejoinAttester := rejoinAttester_keeps_merge

/-- The control on the same task: the copy's rejoin leaves task `a` owing no rerun. -/
theorem control_here : ((Workflow.rejoinAttester atMerge 0).s.tasks.getD 0 default).reruns = [] := by
  decide +kernel

/-- info: 'Workflow.Faults.RoundRejoinKeeps.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.RoundRejoinKeeps.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.RoundRejoinKeeps.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.RoundRejoinKeeps.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here

end Workflow.Faults.RoundRejoinKeeps
