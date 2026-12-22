import Cores.Workflow.Witnesses.RevokeInputs

/-!
# RevokeLoop: today's `allDone -> returnPlace`, the attester run again at the same failing head, refuted by clause 23

`loops` is `Workflow.step` except at `RevokeInputs.done_input_revoked`'s state and report, where it answers what the copy
answered before LEGION's decision of 2026-12-16 16:46Z (the copy at `3f31c33b`, and today's Go at
infra-3570/daemon-cutover 94c0e888, attest.go:711): every failed input of `t` is done (`allDone`), so `returnAttested`
claims nothing and `returnWork` takes `returnPlace`. `t` implements nothing, so no implementation step stands before its
tester and the tester's own place is entered again, its pass raised; `a` stays done. `loopOut` is that answer, built from
the fail's base by `returnPlaceWork`, `returnWork`'s branch after `returnAttested` answers false, then the settle. The
rerun reads the same heads and fails the same way, so the failure loops with nothing sending `a`'s work back.

`refutes` reads clause 23 of `valid_report_advances`: `a` is revocable, so it is entered again at its implementation step
with its pass raised (`InputReturn`, `RevokeRules.entry_keeps`). The settle emits no join for `a` and keeps that pass
(`RevokeRules.settle_keeps_pass`); `loopOut` leaves it 0. `loop_differs` is the control: the plant runs `t` again and
leaves `a` done; the copy sends `a` back and holds `t` in its attestation wait.
-/

namespace Workflow.Faults.RevokeLoop

open Workflow Workflow.Witnesses.DoneInputs Workflow.Witnesses.RevokeInputs Workflow.RevokeRules

/-- `returnWork` after `returnAttested` answered false: the return to `returnPlace`, entered moved back. -/
def returnPlaceWork (st : Stepping) (ti : Nat) (returnTo : Int64) (carried : Handoff) (reason : String)
    (ended : Notice) (worked : StepRecord) : Stepping := Id.run do
  let mut st := st
  let mut t := st.s.tasks.getD ti default
  let target := returnPlace t returnTo
  if target == 0 then
    return st
  t := { t with wait := "" }
  let worked := { worked with result := ResultFailed, returnedTo := target }
  t := { t with «at» := target, pass := t.pass + 1 }
  st := { st with s.tasks := putTask st.s.tasks ti t }
  st := enter st t true carried reason ended
  st := (emit st { (default : Effect) with kind := EffectEndStep, step := worked }).2
  return st

def doneCase : State := inputs TaskDone TaskDone "" ""

/-- The copy's answer before the decision: `t` returned to its own place, then the settle of the attestations. -/
def loopOut : State × List Effect :=
  let X := returnPlaceWork (failBase doneCase 200 failsA) (Case.index doneCase failsA) (failRt doneCase failsA)
    (carried doneCase 200 failsA) (failReason doneCase 200 failsA) (ended doneCase 200 failsA)
    (worked doneCase 200 failsA)
  ((settleAttestations X).s, (settleAttestations X).effects)

/-- `Workflow.step`, but at `t`'s failure of done `a` the answer of `allDone -> returnPlace`. -/
def loops (s : State) (e : Event) : State × List Effect :=
  if s = doneCase ∧ e = NewReport 200 failsA then loopOut else step s e

theorem plant_at : loops doneCase (NewReport 200 failsA) = loopOut := by
  simp only [loops, and_self, ↓reduceIte]

/-- The control: the plant runs `t`'s tester again at its own place, its pass raised and a start owed there, and leaves
`a` done with its pass 0; the copy sends `a` back to its implementation step and holds `t` in its attestation wait. -/
theorem loop_differs :
    loops doneCase (NewReport 200 failsA) = loopOut ∧ loopOut ≠ step doneCase (NewReport 200 failsA) ∧
    (taskIn loopOut.1 "t").«at» = 1 ∧ (taskIn loopOut.1 "t").wait = "" ∧ (taskIn loopOut.1 "t").pass = 1 ∧
    owedAt loopOut.2 "t" 1 = (true, true) ∧
    loopOut.2.map (·.kind) = [EffectOweTask, EffectOpen, EffectNotice, EffectEndStep] ∧
    (loopOut.1.tasks.getD 0 default).id = "a" ∧ (loopOut.1.tasks.getD 0 default).pass = 0 ∧
    (taskIn loopOut.1 "a").state = TaskDone ∧
    (taskIn (step doneCase (NewReport 200 failsA)).1 "a").pass = 1 ∧
    (taskIn (step doneCase (NewReport 200 failsA)).1 "t").wait = WaitAttestation := by
  refine ⟨plant_at, ?_⟩
  decide +kernel

theorem facts :
    Valid doneCase failsA ∧ doneCase.attests = true ∧ ¬ LateReviewed doneCase failsA ∧ FailedAttest doneCase 200 failsA ∧
    implements (failTask doneCase 200 failsA) = false ∧
    attestedInputs (failBase doneCase 200 failsA).s (failTask doneCase 200 failsA)
      (failTask doneCase 200 failsA).«at» ≠ [] ∧
    failedOf (failBase doneCase 200 failsA) (Case.index doneCase failsA) = ["a"] := by
  decide +kernel

/-- Clause 23 refuses the plant: the copy's return of `a` raises its pass, and the settle keeps it. -/
theorem refutes : ¬ ValidReportAdvances loops := by
  intro h
  obtain ⟨hv, ha, hnl, hf, himp, hin, hfailed⟩ := facts
  obtain ⟨-, -, -, -, -, -, -, -, hpass0, -⟩ := loop_differs
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, h23, _⟩ :=
    h.at doneCase 200 failsA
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
  have hk : (taskIndex ((failBase doneCase 200 failsA).s.tasks.set (Case.index doneCase failsA)
      { (failBase doneCase 200 failsA).s.tasks.getD (Case.index doneCase failsA) default with wait := WaitAttestation })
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
    exact (by decide +kernel : ¬ ∃ e ∈ loopOut.2, e.kind = EffectJoin ∧ e.join.task = "a")
      ⟨f, List.mem_of_mem_drop hf, hk, ht.trans hId⟩)
  have hout : (loopOut.1.tasks.getD 0 default).pass = ((settleAttestations pre).s.tasks.getD 0 default).pass :=
    congrArg (fun o : State × List Effect => (o.1.tasks.getD 0 default).pass) hS
  rw [hkeep, hpt, hp, hpass0] at hout
  exact absurd hout (by decide +kernel)

/-- The statement with its cases read from doc.go refuses it too. -/
theorem refutes_rule : ¬ ValidReportAdvancesRule loops := fun h =>
  refutes ((validReportAdvancesRule_iff loops).1 h)

/-- info: 'Workflow.Faults.RevokeLoop.loop_differs' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms loop_differs
/-- info: 'Workflow.Faults.RevokeLoop.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.RevokeLoop.refutes_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_rule

end Workflow.Faults.RevokeLoop
