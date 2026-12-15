import Cores.Workflow.Proofs
import Cores.Acceptance.Workflow.Transport
import Cores.Acceptance.Workflow.StillDropsMergerOwed

/-!
# Acceptance at 4426a10b6bae: W1's frame holds only on a plan that does not attest

W1 was closed by stating the whole output state of a report that moves nothing (`Stays`, `DeferOutcome`:
`∃ L, s' = TakenState s t r L`) and of a stuck round (`StuckOutcome`). Those are the `s.attests = false` halves of the
clauses (`PlanCases`, `Proofs.lean:7058-7059`). The attesting halves state the stepping `pre` before the settle, and
pin only `applied`, `movedAt`, `runs`, `owed`, the task places (`NoTaskMoves`) and the effects: `StaysAttest`
(`Proofs.lean:5840-5844`), `StuckAttest` (`:5990-5997`), `HeldAnyOutcome` (`:6825-6832`), `LateReviewOutcome`
(`:3694-3698`). `mergerOwed`, `receipts`, `rows` and `agentWaiters` of `pre`, and so of the output, are free.
Attestation is the default for new runs (accept-workflow B1), so the plan that attests is the common one.

`s1` is W1b's `twoTasks` (`Cores/Acceptance/Workflow/StillDropsMergerOwed.lean`) on a plan that attests: task `a`
verifies, its merger owed; task `b`'s tester reports no verdict (valid, still). `broken` is `Workflow.step` with one
change, W1b's: at that report it clears `mergerOwed`. `satisfies_report` proves the registered `ValidReportAdvances`
holds of it (clause 16's attesting half and clause 28 through `StaysAttest`, the settle of `pre'`, the copy's
`afterTaken` with `mergerOwed` cleared); `satisfies_c5` the other fifteen statements. `merger_completion_lost`: the
merger's completion of `a` then is refused, where after the copy it asks `judge_close`.
-/

namespace AccCoreWf.AttestingStillDropsMergerOwed

open Workflow Workflow.Witness AccWf.StillDropsMergerOwed

def s1 : State := { twoTasks with attests := true }
def e1 : Event := NewReport 200 stillB

def broken (s : State) (e : Event) : State × List Effect :=
  if s = s1 ∧ e = e1 then ({ (step s e).1 with mergerOwed := false }, (step s e).2) else step s e

/-- The stepping before the settle that `broken`'s answer settles from. -/
def pre' : Stepping := { afterTaken s1 200 stillB with s.mergerOwed := false }

theorem case_facts : Valid s1 stillB ∧ s1.attests = true ∧ ¬ LateReviewed s1 stillB ∧ Still s1 200 stillB ∧
    StillAttest s1 200 stillB ∧ s1.mergerOwed = true ∧ (step s1 e1).1.mergerOwed = true ∧
    (step s1 e1).1.applied ≠ s1.applied := by
  decide +kernel

theorem broken_other {s : State} {e : Event} (h : ¬ (s = s1 ∧ e = e1)) : broken s e = step s e := by
  simp only [broken, h, ↓reduceIte]

theorem planted : broken s1 (NewReport 200 stillB) = ({ (step s1 e1).1 with mergerOwed := false }, (step s1 e1).2) := by
  simp only [broken, e1, and_self, ↓reduceIte]

theorem pre_settles : Settles pre' ({ (step s1 e1).1 with mergerOwed := false }, (step s1 e1).2) := by
  unfold Settles; decide +kernel

/-- `broken`'s answer meets `StaysAttest` with `pre'`. -/
theorem stays : StaysAttest s1 200 stillB ({ (step s1 e1).1 with mergerOwed := false }, (step s1 e1).2) [] := by
  refine ⟨pre', pre_settles, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by unfold NoTaskMoves; decide +kernel, by unfold Same; decide +kernel, fun _ => settleFacts_of pre_settles ?_⟩
  decide +kernel

theorem satisfies_report : ValidReportAdvances broken := by
  intro s t r
  by_cases h : s = s1 ∧ NewReport t r = e1
  · obtain ⟨hs, he⟩ := h
    have ht : t = 200 := congrArg Event.at he
    have hr : r = stillB := congrArg Event.report he
    subst hs ht hr
    have hc := valid_report_advances s1 200 stillB
    unfold ValidReportAdvancesAt at hc ⊢
    rw [planted]
    obtain ⟨c1, c2, c3, c4, c5, c6, c7, c8, c9, c10, c11, c12, c13, c14, c15, c16, c17, c18, c19, c20, c21, c22,
      c23, c24, c25, c26, c27, c28, c29, c30, c31, c32, c33, c34, c35, c36⟩ := hc
    refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
      ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
    all_goals first
      | exact fun h => absurd h (by decide +kernel)
      | exact fun _ h => absurd h (by decide +kernel)
      | exact fun _ _ h => absurd h (by decide +kernel)
      | exact fun _ _ _ h => absurd h (by decide +kernel)
      | exact fun _ _ _ _ h => absurd h (by decide +kernel)
      | exact fun _ _ _ _ _ h => absurd h (by decide +kernel)
      | skip
    -- clause 16 (still), clause 23 (the allocator), clause 28 (still on a plan that attests)
    · intro _ _
      exact ⟨fun ha => absurd ha (by decide), fun _ => Or.inr stays⟩
    · exact c23
    · intro _ _ _ _
      exact stays
  · have heq : broken s (NewReport t r) = step s (NewReport t r) := broken_other h
    have hc := valid_report_advances s t r
    unfold ValidReportAdvancesAt at hc ⊢
    rw [heq]
    exact hc

theorem satisfies_c5 : AccWf.Transport.AllC5 broken := by
  refine AccWf.Transport.c5_of_report_state broken (fun s e hk => broken_other fun h => hk (by rw [h.2]; rfl))
    (fun s e => ?_) (fun s e => ?_) (fun s e ha => broken_other fun h => ?_)
  · by_cases h : s = s1 ∧ e = e1
    · simp only [broken, h, and_self, ↓reduceIte]
    · rw [broken_other h]
  · by_cases h : s = s1 ∧ e = e1
    · simp only [broken, h, and_self, ↓reduceIte]
    · rw [broken_other h]
  · obtain ⟨rfl, rfl⟩ := h
    exact case_facts.2.2.2.2.2.2.2 ha

/-- After the copy, the merger's completion of `a` asks `judge_close`; after `broken` it is refused. -/
theorem merger_completion_lost :
    (step (step s1 e1).1 (NewReport 300 merger)).2.map (·.kind) = [EffectJudgeClose, EffectReportStep] ∧
    (step (broken s1 e1).1 (NewReport 300 merger)).2.map (·.kind) = [EffectRefuse] := by
  decide +kernel

/-- info: 'AccCoreWf.AttestingStillDropsMergerOwed.case_facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms case_facts
/-- info: 'AccCoreWf.AttestingStillDropsMergerOwed.stays' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stays
/--
info: 'AccCoreWf.AttestingStillDropsMergerOwed.satisfies_report' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms satisfies_report
/-- info: 'AccCoreWf.AttestingStillDropsMergerOwed.satisfies_c5' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms satisfies_c5
/--
info: 'AccCoreWf.AttestingStillDropsMergerOwed.merger_completion_lost' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms merger_completion_lost

end AccCoreWf.AttestingStillDropsMergerOwed
