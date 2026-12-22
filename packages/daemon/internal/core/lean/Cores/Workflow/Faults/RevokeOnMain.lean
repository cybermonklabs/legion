import Cores.Workflow.Witnesses.RevokeInputs

/-!
# RevokeOnMain: a revoke that also sends back an input already on main by its own pull request, refuted by clause 23

`skipsNothing` is `Workflow.step` except at `RevokeInputs.on_main_input_skipped`'s state and report, where it answers as
a revoke filter that reads only whether the input's steps passed would: it sends back `a`, whose own pull request merged,
as well as `c`. `skipOut` is that answer: the copy's answer at the same state with `a`'s pull request open, which no
step of that answer reads but the filter, with `a`'s pull request then marked merged again.

`refutes` reads clause 23: `a` is not revocable, so its return leaves the stepping as it was (`InputReturn`'s first
case), `c`'s entry writes no other task (`RevokeRules.entry_others`), and the settle emits no join for `a`, so its pass
stays 0 (`RevokeRules.settle_keeps_pass`), where the plant raises it to 1. `skip_differs` is the control.
-/

namespace Workflow.Faults.RevokeOnMain

open Workflow Workflow.Witnesses.DoneInputs Workflow.Witnesses.RevokeInputs Workflow.RevokeRules

def onMainCase : State := inputs TaskDone TaskDone PullRequestMerged ""

/-- The answer of a filter that does not skip an input on main: both inputs sent back, `a`'s pull request merged. -/
def skipOut : State × List Effect :=
  let o := step (inputs TaskDone TaskDone "" "") (NewReport 200 tReport)
  ({ o.1 with tasks := o.1.tasks.set 0 { o.1.tasks.getD 0 default with pullState := PullRequestMerged } }, o.2)

def skipsNothing (s : State) (e : Event) : State × List Effect :=
  if s = onMainCase ∧ e = NewReport 200 tReport then skipOut else step s e

theorem plant_at : skipsNothing onMainCase (NewReport 200 tReport) = skipOut := by
  simp only [skipsNothing, and_self, ↓reduceIte]

/-- The control: the plant sends `a` back, its pass raised, while the copy leaves `a` as it was. -/
theorem skip_differs :
    skipsNothing onMainCase (NewReport 200 tReport) = skipOut ∧ skipOut ≠ step onMainCase (NewReport 200 tReport) ∧
    (skipOut.1.tasks.getD 0 default).id = "a" ∧ (skipOut.1.tasks.getD 0 default).pass = 1 ∧
    (skipOut.1.tasks.getD 0 default).pullState = PullRequestMerged ∧ (taskIn skipOut.1 "a").state = TaskRunning ∧
    owedAt skipOut.2 "a" 1 = (true, false) ∧
    ((step onMainCase (NewReport 200 tReport)).1.tasks.getD 0 default).pass = 0 := by
  refine ⟨plant_at, ?_⟩
  decide +kernel

theorem facts :
    Valid onMainCase tReport ∧ onMainCase.attests = true ∧ ¬ LateReviewed onMainCase tReport ∧
    FailedAttest onMainCase 200 tReport ∧ implements (failTask onMainCase 200 tReport) = false ∧
    attestedInputs (failBase onMainCase 200 tReport).s (failTask onMainCase 200 tReport)
      (failTask onMainCase 200 tReport).«at» ≠ [] ∧
    failedOf (failBase onMainCase 200 tReport) (Case.index onMainCase tReport) = ["a", "c"] := by
  decide +kernel

/-- Clause 23 refuses the plant: `a` is not revocable, so nothing writes it, and the settle keeps its pass. -/
theorem refutes : ¬ ValidReportAdvances skipsNothing := by
  intro h
  obtain ⟨hv, ha, hnl, hf, himp, hin, hfailed⟩ := facts
  obtain ⟨-, -, -, hpass1, -⟩ := skip_differs
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, h23, _⟩ :=
    h.at onMainCase 200 tReport
  have hR := (h23 hv ha hnl hf himp hin (by rw [hfailed]; exact List.cons_ne_nil _ _)).1 (by decide +kernel)
  rw [plant_at] at hR
  unfold ReturnsInputs ReturnsInputsWith at hR
  dsimp only at hR
  obtain ⟨pre, hS, -, -, hids, -, -, -, -, F, R, -, ⟨told, ra, last, O, hF⟩, -, hIR, ⟨L, hpre⟩, -⟩ := hR
  rw [hfailed] at hIR
  unfold InputReturns at hIR
  obtain ⟨s', effs, hI, hrest⟩ := hIR
  unfold InputReturn at hI
  rw [hF] at hI
  dsimp only at hI
  obtain ⟨hskip, -⟩ := hI
  obtain ⟨hs', -⟩ := hskip (Or.inl (by decide +kernel))
  unfold InputReturns at hrest
  obtain ⟨s'', effs', hI2, hnil⟩ := hrest
  unfold InputReturns at hnil
  unfold InputReturn at hI2
  rw [hs'] at hI2
  dsimp only at hI2
  obtain ⟨-, hI2⟩ := hI2
  obtain ⟨s1, entered, hE, -, last', ws, hs1⟩ := hI2 (by decide +kernel) (by decide +kernel)
  have h0 := entry_others hE (j := 0) (by decide +kernel)
  have hpt : pre.s.tasks = s1.tasks := by rw [hpre, hnil.1, hs1]
  have hN : (pre.s.tasks.map (·.id)).Nodup := by rw [hids]; decide +kernel
  have himpA : implements (pre.s.tasks.getD 0 default) = true := by
    rw [hpt, h0, LeavesFor_tasks]; dsimp only; decide +kernel
  have hwA : (pre.s.tasks.getD 0 default).wait ≠ WaitAttestation := by
    rw [hpt, h0, LeavesFor_tasks]; dsimp only; decide +kernel
  have hkeep := (settle_keeps_pass pre hN 0 himpA hwA).2 (by
    intro ⟨f, hf, hk, ht⟩
    have hEffects := congrArg Prod.snd hS
    rw [← hEffects] at hf
    have hId : (pre.s.tasks.getD 0 default).id = "a" := by
      rw [SettleFrame.getD_id hids 0]; decide +kernel
    exact (by decide +kernel : ¬ ∃ e ∈ skipOut.2, e.kind = EffectJoin ∧ e.join.task = "a")
      ⟨f, List.mem_of_mem_drop hf, hk, ht.trans hId⟩)
  have hout : (skipOut.1.tasks.getD 0 default).pass = ((settleAttestations pre).s.tasks.getD 0 default).pass :=
    congrArg (fun o : State × List Effect => (o.1.tasks.getD 0 default).pass) hS
  rw [hkeep, hpt, h0, LeavesFor_tasks, hpass1] at hout
  dsimp only at hout
  exact absurd hout (by decide +kernel)

/-- The statement with its cases read from doc.go refuses it too. -/
theorem refutes_rule : ¬ ValidReportAdvancesRule skipsNothing := fun h =>
  refutes ((validReportAdvancesRule_iff skipsNothing).1 h)

/-- info: 'Workflow.Faults.RevokeOnMain.skip_differs' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms skip_differs
/-- info: 'Workflow.Faults.RevokeOnMain.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.RevokeOnMain.refutes_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_rule

end Workflow.Faults.RevokeOnMain
