import Cores.Workflow.Witnesses.DoneInputs
import Cores.Workflow.SettleAttest

/-!
# DoneInputsWait: the attestation wait put back on a failure of done inputs, refuted by clause 22

`waitsOnDone` is `Workflow.step` except at W1's state and event (`Witnesses/DoneInputs.lean`), where it answers what
the copy answered before LEGION's decision of 2026-12-16 07:45Z (the copy at `b6d54bad`): `returnAttested` holds `b`
in its attestation wait and returns nothing, since its one failed input `a` is done, and the same step's settle rejoins
`b` at its tester (`rejoinAttester`), so `b` waits for its join. No start is owed, the failed run's `end_step` returns
nowhere, and the step's only other effect is the join. A scratch evaluation of the copy at `b6d54bad` printed the same
output, field for field, as `waitedOut` below.

`refutes` reads clause 22 of `valid_report_advances` (`NormalReturnAttest`, which now holds where every failed input
is done, `FailedInputsDone`): the answer is the settle of the return `ReturnsFrom` states, whose entry fixes its effects
(`SettleAttest.entry_unique`), and the copy's own answer at W1 begins with the start it owes `b`; `waitedOut` begins with
the run's `end_step`. `waits_differs` is the control: at W1 the plant and the copy answer differently.
-/

namespace Workflow.Faults.DoneInputsWait

open Workflow Workflow.Witnesses.DoneInputs

/-- The copy's answer at W1 before the decision: `b` waiting for its join, its pass and join attempt raised, nothing
owed, the tester's row as the report completed it; the run's `end_step` returning nowhere, then the join. -/
def waitedOut : State × List Effect :=
  let b := taskIn w1Out.1 "b"
  ({ w1Out.1 with
      tasks := w1Out.1.tasks.set 1 { b with wait := WaitJoin, joinAttempt := 2 }, owed := [], runs := w1.runs,
      rows := [{ (default : Row) with
        task := "b", place := 2, role := Tester, claim := cTester, commit := "b1", verdict := VerdictFail,
        summary := "tests fail", record := "rec-b", version := 1, report := failBody, session := "s-tester",
        completed := 200, failedTasks := ["a"] }],
      lastEffect := 2 },
   [{ (w1Out.2.getD 3 default) with id := 1, step := { (w1Out.2.getD 3 default).step with returnedTo := 0 } },
    { (default : Effect) with
      id := 2, kind := EffectJoin,
      join := { task := "b", attempt := 2, role := Tester, place := 2, phase := Testing, «from» := Testing,
                reason := rejoinReason } }])

/-- `Workflow.step`, but at W1 the answer before the decision. -/
def waitsOnDone (s : State) (e : Event) : State × List Effect :=
  if s = w1 ∧ e = w1Event then waitedOut else step s e

theorem plant_at : waitsOnDone w1 (NewReport 200 w1Report) = waitedOut := by
  simp only [waitsOnDone, w1Event, and_self, ↓reduceIte]

/-- The control: at W1 the plant waits and returns nothing, while the copy runs `b`'s tester again; the copy's answer
begins with the start it owes `b`, the plant's with the run's `end_step`. -/
theorem waits_differs :
    waitsOnDone w1 w1Event = waitedOut ∧ waitedOut ≠ w1Out ∧
    (taskIn waitedOut.1 "b").«at» = 2 ∧ (taskIn waitedOut.1 "b").wait = WaitJoin ∧
    owedAt waitedOut.2 "b" 2 = (false, false) ∧ waitedOut.2.map (·.kind) = [EffectEndStep, EffectJoin] ∧
    (report w1 200 w1Report).2.head?.map (·.kind) = some EffectOweTask ∧
    waitedOut.2.head?.map (·.kind) = some EffectEndStep := by
  refine ⟨plant_at, ?_⟩
  decide +kernel

/-- Clause 22 refuses the plant: where every failed input is done, the return is the copy's, which owes `b` a start
first. -/
theorem refutes : ¬ ValidReportAdvances waitsOnDone := by
  intro h
  obtain ⟨hv, ha, hnl, hf, -, -, -, hn, -⟩ := w1_runs_its_step_again
  obtain ⟨-, -, -, -, -, -, hrep, hplant⟩ := waits_differs
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, h22, _⟩ :=
    h.at w1 200 w1Report
  obtain ⟨pre, hS, hR⟩ := h22 hv ha hnl hf hn
  obtain ⟨pre0, hS0, hR0⟩ := clause_normalReturnAttest hv ha hnl hf hn
  have hu := SettleAttest.entry_unique hR hR0
  obtain ⟨x, xs, hx⟩ := List.exists_cons_of_ne_nil (returnsFrom_ne rfl hR)
  obtain ⟨m, hm⟩ := settle_grows pre
  obtain ⟨m0, hm0⟩ := settle_grows pre0
  have h2 : waitedOut.2 = x :: (xs ++ m) := by
    have := congrArg Prod.snd hS
    simp only at this
    rw [plant_at, hm, hx] at this
    exact this
  have h20 : (report w1 200 w1Report).2 = x :: (xs ++ m0) := by
    have := congrArg Prod.snd hS0
    simp only at this
    rw [hm0, ← hu.2, hx] at this
    exact this
  rw [h2] at hplant
  rw [h20] at hrep
  simp only [List.head?_cons, Option.map_some, Option.some.injEq] at hplant hrep
  rw [hplant] at hrep
  exact absurd hrep (by decide)

/-- The statement with its cases read from doc.go refuses it too. -/
theorem refutes_rule : ¬ ValidReportAdvancesRule waitsOnDone := fun h =>
  refutes ((validReportAdvancesRule_iff waitsOnDone).1 h)

/-- info: 'Workflow.Faults.DoneInputsWait.waits_differs' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms waits_differs
/-- info: 'Workflow.Faults.DoneInputsWait.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.DoneInputsWait.refutes_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_rule

end Workflow.Faults.DoneInputsWait
