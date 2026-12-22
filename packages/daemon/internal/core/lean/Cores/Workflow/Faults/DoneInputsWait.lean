import Cores.Workflow.Witnesses.DoneInputs
import Cores.Workflow.RevokeRules

/-!
# DoneInputsWait: the attestation wait put back on a failure of done inputs, refuted by clause 23

`waitsOnDone` is `Workflow.step` except at W1's state and event (`Witnesses/DoneInputs.lean`), where it answers what
the copy answered before LEGION's decision of 2026-12-16 07:45Z (the copy at `b6d54bad`): `returnAttested` holds `b`
in its attestation wait and returns nothing, since its one failed input `a` is done, and the same step's settle rejoins
`b` at its tester (`rejoinAttester`), so `b` waits for its join. No start is owed, the failed run's `end_step` returns
nowhere, and the step's only other effect is the join. `waitedOut` is the same value this module built before the
revoke rule: `b` as the report leaves it (its joined head and inputs), waiting for its join, its pass and join attempt
raised; every task else as W1 holds it.

`refutes` reads clause 23 of `valid_report_advances` (`ReturnsInputs`, LEGION's decision of 2026-12-16 16:46Z): `a`,
done and not on main by its own pull request, is revocable, so the answer is the settle of a stepping in which `a` was
entered at its implementation step with its pass raised (`InputReturn`, `entry_keeps`), and the settle keeps the pass of
a task that implements and does not wait for attestation (`settle_keeps_pass`). `a`'s pass is then 1, where the plant
leaves it 0. `waits_differs` is the control: at W1 the plant and the copy answer differently.
-/

namespace Workflow.Faults.DoneInputsWait

open Workflow Workflow.Witnesses.DoneInputs Workflow.RevokeRules

/-- The copy's answer at W1 before the decision of 07:45Z: `b` waiting for its join, its pass and join attempt raised,
nothing owed, the tester's row as the report completed it; the run's `end_step` returning nowhere, then the join. -/
def waitedOut : State × List Effect :=
  let b := taskIn w1Out.1 "b"
  ({ w1Out.1 with
      tasks := [taskIn w1 "a", { b with wait := WaitJoin, joinAttempt := 2, pass := 1 }], owed := [], runs := w1.runs,
      rows := [{ (default : Row) with
        task := "b", place := 2, role := Tester, claim := cTester, commit := "b1", verdict := VerdictFail,
        summary := "tests fail", record := "rec-b", version := 1, report := failBody, session := "s-tester",
        completed := 200, failedTasks := ["a"] }],
      lastEffect := 2 },
   [{ (w1Out.2.getD 2 default) with id := 1 },
    { (default : Effect) with
      id := 2, kind := EffectJoin,
      join := { task := "b", attempt := 2, role := Tester, place := 2, phase := Testing, «from» := Testing,
                reason := rejoinReason } }])

/-- `Workflow.step`, but at W1 the answer before the decision of 07:45Z. -/
def waitsOnDone (s : State) (e : Event) : State × List Effect :=
  if s = w1 ∧ e = w1Event then waitedOut else step s e

theorem plant_at : waitsOnDone w1 (NewReport 200 w1Report) = waitedOut := by
  simp only [waitsOnDone, w1Event, and_self, ↓reduceIte]

/-- The control: at W1 the plant waits and returns nothing, while the copy sends `a` back to its implementation step;
the plant leaves `a` done with its pass 0, the copy's `a` runs with its pass 1. -/
theorem waits_differs :
    waitsOnDone w1 w1Event = waitedOut ∧ waitedOut ≠ w1Out ∧
    (taskIn waitedOut.1 "b").«at» = 2 ∧ (taskIn waitedOut.1 "b").wait = WaitJoin ∧
    owedAt waitedOut.2 "b" 2 = (false, false) ∧ waitedOut.2.map (·.kind) = [EffectEndStep, EffectJoin] ∧
    (waitedOut.1.tasks.getD 0 default).id = "a" ∧ (waitedOut.1.tasks.getD 0 default).pass = 0 ∧
    (taskIn waitedOut.1 "a").state = TaskDone ∧
    (taskIn w1Out.1 "a").state = TaskRunning ∧ (taskIn w1Out.1 "a").pass = 1 := by
  refine ⟨plant_at, ?_⟩
  decide +kernel

/-- Clause 23 refuses the plant: `a` is revocable, so it is entered again at its implementation step with its pass
raised, and the settle keeps that pass. -/
theorem refutes : ¬ ValidReportAdvances waitsOnDone := by
  intro h
  obtain ⟨hv, ha, hnl, hf, himp, hfailed, -⟩ := w1_revokes_its_done_input
  obtain ⟨-, -, -, -, -, -, -, hpass0, -⟩ := waits_differs
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, h23, _⟩ :=
    h.at w1 200 w1Report
  have hin : attestedInputs (failBase w1 200 w1Report).s (failTask w1 200 w1Report)
      (failTask w1 200 w1Report).«at» ≠ [] := by decide +kernel
  have hR := (h23 hv ha hnl hf himp hin (by rw [hfailed]; exact List.cons_ne_nil _ _)).1 (by decide +kernel)
  rw [plant_at] at hR
  unfold ReturnsInputs ReturnsInputsWith at hR
  dsimp only at hR
  obtain ⟨pre, hS, -, -, hids, -, -, -, -, F, R, -, ⟨told, ra, last, O, hF⟩, -, hIR, ⟨L, hpre⟩, -⟩ := hR
  rw [hfailed] at hIR
  unfold InputReturns at hIR
  obtain ⟨s', effs, hI, hnil⟩ := hIR
  unfold InputReturns at hnil
  unfold InputReturn at hI
  rw [hF] at hI
  dsimp only at hI
  obtain ⟨-, hI⟩ := hI
  obtain ⟨s1, entered, hE, -, last', ws, hs'⟩ := hI (by decide +kernel) (by decide +kernel)
  have hk : (taskIndex ((failBase w1 200 w1Report).s.tasks.set (Case.index w1 w1Report)
      { (failBase w1 200 w1Report).s.tasks.getD (Case.index w1 w1Report) default with wait := WaitAttestation })
      "a").1 = 0 := by
    decide +kernel
  have hkept := entry_keeps hE (by rw [LeavesFor_tasks, hF, hk]; dsimp only; decide +kernel)
  rw [hk] at hkept
  have hpt : pre.s.tasks = s1.tasks := by rw [hpre, hnil.1, hs']
  have hN : (pre.s.tasks.map (·.id)).Nodup := by rw [hids]; decide +kernel
  obtain ⟨hp, hline, hwait⟩ := hkept
  have himpA : implements (pre.s.tasks.getD 0 default) = true := by
    unfold implements; rw [hpt, hline]; decide +kernel
  have hwA : (pre.s.tasks.getD 0 default).wait ≠ WaitAttestation := by
    rw [hpt]
    rcases hwait with hw | hw <;> rw [hw] <;> decide +kernel
  have hkeep := (settle_keeps_pass pre hN 0 himpA hwA).2 (by
    intro ⟨f, hf, hk, ht⟩
    have hEffects := congrArg Prod.snd hS
    rw [← hEffects] at hf
    have hId : (pre.s.tasks.getD 0 default).id = "a" := by
      rw [SettleFrame.getD_id hids 0]; decide +kernel
    exact (by decide +kernel : ¬ ∃ e ∈ waitedOut.2, e.kind = EffectJoin ∧ e.join.task = "a")
      ⟨f, List.mem_of_mem_drop hf, hk, ht.trans hId⟩)
  have hout : (waitedOut.1.tasks.getD 0 default).pass = ((settleAttestations pre).s.tasks.getD 0 default).pass :=
    congrArg (fun o : State × List Effect => (o.1.tasks.getD 0 default).pass) hS
  rw [hkeep, hpt, hp, hpass0] at hout
  exact absurd hout (by decide +kernel)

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
