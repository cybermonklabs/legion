import Cores.Workflow.Witnesses.RevokeInputs
import Cores.Workflow.Faults.AttestWaitKeepsOwed

/-!
# RevokeWaitKeepsOwed: the revoke with the old attestation wait keeps the attester's owed start

`returnOld` is the copy's `returnAttested` with the attestation wait before LEGION's decision of 2026-12-16 17:05Z
(`AttestWaitKeepsOwed.waitOld`): the attester waits for its attestation and its occupant is forgotten, but the starts
still owed at its place and role stay. A task in a wait holds no live start, so a start left owed to it reserves an
agent that no occupant holds, and the release of its wait owes a fresh entry beside it.

The run: `Witnesses/RevokeInputs`' integration task `t` (its tester attests `a` and `c`, both done) fails `a` at the run
of entry 2, while the start of its entry 1 (`leftoverOwe`) is still owed; rule 17 closes only the starts of the run the
report names, so the revoke meets the leftover start.

- `copy_withdraws`: the copy's step on that report withdraws the leftover start (a moot of its effect, 1), owes `t`
  nothing, makes `t` wait for its attestation, and owes `a` its start at its implementation step.
- `fires`: on the stepping that report hands `returnAttested` (`failBase`), `returnOld` leaves the leftover start owed
  to the waiting `t`; `refutes` is `RevokeRules.RevokeMeetsWait` refusing `returnOld` there.
- `control`: the copy's `returnAttested` meets the statement over every stepping (`RevokeRules.revoke_meets_wait`);
  `control_here` reads it on the same stepping, where the copy leaves `t` owed nothing.
-/

namespace Workflow.Faults.RevokeWaitKeepsOwed

open Workflow Workflow.Witnesses.DoneInputs Workflow.Witnesses.RevokeInputs Workflow.RevokeRules

/-- The start of `t`'s tester run of entry 1, still owed (effect 1). -/
def leftoverOwe : Owed :=
  { (default : Owed) with effect := 1, claim := cTester, task := "t", place := 1, role := Tester, entry := 1 }

/-- `inputs TaskDone TaskDone "" ""` with `t`'s tester run at entry 2 and the start of its entry 1 still owed. -/
def leftover : State :=
  { inputs TaskDone TaskDone "" "" with
    runs := [{ (default : Run) with task := "a", place := 1, role := Implementer, claim := cImplA, entry := 1, given := true },
             { (default : Run) with task := "c", place := 1, role := Implementer, claim := cImplB, entry := 1, given := true },
             { (default : Run) with task := "t", place := 1, role := Tester, claim := cTester, entry := 2, given := true }],
    owed := [leftoverOwe], lastEffect := 1 }

/-- `t`'s tester fails naming `a`, at the run of entry 2. -/
def failsA2 : Report := { failsA with entry := 2, read := { failsA.read with entry := 2 } }

def leftoverOut : State × List Effect := step leftover (NewReport 200 failsA2)

/-- The stepping the report hands `returnAttested`. -/
def base : Stepping := failBase leftover 200 failsA2

/-- The copy's `returnAttested` with the attestation wait before LEGION's decision of 2026-12-16 17:05Z. -/
def returnOld (st : Stepping) (ti : Nat) (carried : Handoff) : Bool × Stepping := Id.run do
  let mut st := st
  let t := st.s.tasks.getD ti default
  if !st.s.attests || implements t || (attestedInputs st.s t t.«at»).length == 0 then
    return (false, st)
  let role := (stepAt t t.«at»).1.role
  let row := rowAt st.s.rows t.id t.«at» role
  let (entry, _) := entryRun st.s.runs t.id t.«at» role
  let failed := failedInputs st.s t t.«at» entry.entry
  if failed.length == 0 then
    return (false, st)
  st := AttestWaitKeepsOwed.waitOld st ti
  for id in failed do
    let (a, _) := evidenceOf st.s.evidence id t.id t.«at»
    st := tellInputHead st id a.sourceHead "failed" a.readHead
  st := returnInputs st failed { (default : FailedInput) with
    task := t.id, place := t.«at», reviewHead := row.decision.head, reviewBody := row.decision.body } carried
  return (true, st)

/-- The copy's step on the report: the leftover start withdrawn (a moot of effect 1), `t` owed nothing and waiting for
its attestation, `a` back at its implementation step and owed its start there. -/
theorem copy_withdraws :
    Valid leftover failsA2 ∧ FailedAttest leftover 200 failsA2 ∧ ¬ LateReviewed leftover failsA2 ∧
    failedOf base (Case.index leftover failsA2) = ["a"] ∧ base.s.owed = [leftoverOwe] ∧
    leftoverOut.2.any (fun f => f.kind == EffectMoot && f.moot.episode == 1) = true ∧
    leftoverOut.1.owed.all (fun o => o.task != "t") = true ∧
    (taskIn leftoverOut.1 "t").wait = WaitAttestation ∧ (taskIn leftoverOut.1 "a").state = TaskRunning ∧
    (taskIn leftoverOut.1 "a").«at» = 1 ∧ owedAt leftoverOut.2 "a" 1 = (true, false) ∧
    owedAt leftoverOut.2 "t" 1 = (false, false) := by
  decide +kernel

/-- The hypotheses of `RevokeMeetsWait` on `base` at `t`'s index, 2. -/
theorem base_facts :
    Rows.Contract base.s ∧ 2 < base.s.tasks.length ∧ base.s.attests = true ∧
    implements (base.s.tasks.getD 2 default) = false ∧
    attestedInputs base.s (base.s.tasks.getD 2 default) (base.s.tasks.getD 2 default).«at» ≠ [] ∧
    failedFor base 2 ≠ [] ∧ (base.s.tasks.getD 2 default).wait ≠ WaitAttestation := by
  refine ⟨?_, ?_⟩
  · unfold Rows.Contract Rows.ImplementsAtSteps
    decide +kernel
  · decide +kernel

/-- The old wait keeps `t`'s leftover start owed at its place and role, with `t` waiting for its attestation. -/
theorem fires :
    ((returnOld base 2 default).2.s.tasks.getD 2 default).wait = WaitAttestation ∧
    (returnOld base 2 default).2.s.owed.contains leftoverOwe = true ∧
    OwedAt (returnOld base 2 default).2.s (base.s.tasks.getD 2 default) := by
  refine ⟨by decide +kernel, by decide +kernel, ?_⟩
  unfold OwedAt
  decide +kernel

/-- CLOSED: `RevokeMeetsWait` refuses the revoke with the old wait. Its effects have ids above 0, from a last id at or
above 0. -/
theorem refutes : ¬ RevokeMeetsWait returnOld := fun h => by
  obtain ⟨hC, hti, ha, himp, hin, hf, hw⟩ := base_facts
  have hpos : Progress.IdsPositive ((returnOld base 2 default).2.effects.drop base.effects.length) := by
    unfold Progress.IdsPositive
    decide +kernel
  have h0 : 0 ≤ base.s.lastEffect.toInt := by decide +kernel
  exact (h base 2 default hC hti ha himp hin hf hw hpos h0).1 fires.2.2

/-- The control: the copy's `returnAttested` meets the statement over every stepping. -/
theorem control : RevokeMeetsWait returnAttested := revoke_meets_wait

/-- The control on the same stepping: the copy leaves `t` owed nothing at its place and role, where the old wait keeps
the leftover start, and `a` started at its implementation step. -/
theorem control_here :
    ¬ OwedAt (returnAttested base 2 default).2.s (base.s.tasks.getD 2 default) ∧
    (returnAttested base 2 default).2.s.owed.contains leftoverOwe = false ∧
    Started (base.s.tasks.getD 0 default) (returnAttested base 2 default).2.s
      ((returnAttested base 2 default).2.s.tasks.getD 0 default) := by
  obtain ⟨hC, hti, ha, himp, hin, hf, hw⟩ := base_facts
  have hpos : Progress.IdsPositive ((returnAttested base 2 default).2.effects.drop base.effects.length) := by
    unfold Progress.IdsPositive
    decide +kernel
  have h0 : 0 ≤ base.s.lastEffect.toInt := by decide +kernel
  have h := control base 2 default hC hti ha himp hin hf hw hpos h0
  have hidx : (taskIndex base.s.tasks "a").1 = 0 := by decide +kernel
  have hmem : "a" ∈ failedFor base 2 := by decide +kernel
  have hs := h.2 (by decide +kernel) "a" hmem (by rw [hidx]; decide +kernel) (by rw [hidx]; decide +kernel)
  rw [hidx] at hs
  exact ⟨h.1, by decide +kernel, hs⟩

/-- info: 'Workflow.Faults.RevokeWaitKeepsOwed.copy_withdraws' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_withdraws
/-- info: 'Workflow.Faults.RevokeWaitKeepsOwed.base_facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms base_facts
/-- info: 'Workflow.Faults.RevokeWaitKeepsOwed.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.RevokeWaitKeepsOwed.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.RevokeWaitKeepsOwed.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.RevokeWaitKeepsOwed.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here

end Workflow.Faults.RevokeWaitKeepsOwed
