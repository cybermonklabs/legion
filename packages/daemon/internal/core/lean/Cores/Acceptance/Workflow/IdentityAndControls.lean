import Cores.Workflow.Proofs
import Cores.Acceptance.Workflow.Transport

/-!
# Acceptance: the identity step against every step-function statement of `step-workflow`, and a control

`idStep` changes nothing and emits nothing at every event.

- `ValidReportAdvances` rejects it (`id_rejects_report`, clause 1: a `returnTo` below 0 is refused with one effect).
- `OpenOnce` rejects it (`id_rejects_open`, its third part: a report the step takes spends its key).
- The other eleven C5-side statements all hold of it (`id_satisfies_rest`): each is a safety shape ("only at",
  "at most", "nothing") that the identity meets. None of them alone states that anything happens.

`dropsPass` is the control v-live-n3 names on a plan that does not attest ("a valid passing report that opens no next
step refutes valid_report_advances"): the planner's valid pass at `Witness.at_ 1`, taken and dropped (key spent,
`movedAt` set, tasks unchanged, nothing emitted). `drops_pass_rejected` proves the statement rejects it, by clause 13.
-/

namespace AccWf.IdentityAndControls

open Workflow Workflow.Witness AwaitAgentRepeat

def idStep (s : State) (_ : Event) : State × List Effect := (s, [])

theorem id_rejects_report : ¬ ValidReportAdvances idStep := by
  intro h
  obtain ⟨_, f, hf, _⟩ := (h.at (at_ 1) 200 { planner with returnTo := -1 }).1 (by decide)
  exact absurd hf (by simp [idStep])

theorem id_rejects_open : ¬ OpenOnce idStep := by
  intro h
  have h3 := (h (at_ 1) (NewReport 200 planner)).2.2 rfl (by decide +kernel) (by decide +kernel)
  exact absurd h3.1 (by decide +kernel)

theorem id_satisfies_rest :
    ResendOpensNothing idStep ∧ CloseOnlyAtOutcome idStep ∧ MootOnlyAtWithdrawal idStep ∧
    WorkPointClosesNothing idStep ∧ RefusedAgainOpensNothing idStep ∧
    SettleStartOnlyEnds idStep ∧ SettleStartLeavesNothingOwed idStep ∧ AwaitAgentOpensOneStart idStep ∧
    AwaitAgentHeldChangesNothing idStep ∧ AwaitAgentAgainChangesNothing idStep ∧ SettleRunEndOwes idStep := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
  · intro s e; dsimp only; intro i hi; exact absurd hi (Nat.not_lt_zero _)
  · intro s e f hf; exact absurd hf List.not_mem_nil
  · intro s e f hf; exact absurd hf List.not_mem_nil
  · intro s e _; exact ⟨fun _ => rfl, fun f hf => absurd hf List.not_mem_nil⟩
  · intro s e _ _ _ f hf; exact absurd hf List.not_mem_nil
  · intro s e _ f hf; exact absurd hf List.not_mem_nil
  · intro s e _ g hg; exact absurd hg List.not_mem_nil
  · intro s e _; exact ⟨by simp [idStep], fun f hf => absurd hf List.not_mem_nil⟩
  · intro s e _ _; rfl
  · intro s e _ _ _; rfl
  · intro s e _ i g hg; simp [idStep] at hg

def dropsPass (s : State) (e : Event) : State × List Effect :=
  if s = at_ 1 ∧ e = NewReport 200 planner then
    ({ s with applied := putApplied s.applied { key := e.report.key, report := e.report.body }, movedAt := e.at }, [])
  else step s e

theorem drops_pass_facts : Valid (at_ 1) planner ∧ Passing (at_ 1) 200 planner ∧ (at_ 1).attests = false ∧
    (dropsPass (at_ 1) (NewReport 200 planner)).2 = [] ∧ (step (at_ 1) (NewReport 200 planner)).2 ≠ [] := by
  decide +kernel

theorem drops_pass_rejected : ¬ ValidReportAdvances dropsPass := by
  intro h
  obtain ⟨hv, hp, ha, he, -⟩ := drops_pass_facts
  have hplain := ((h.at (at_ 1) 200 planner).2.2.2.2.2.2.2.2.2.2.2.2.1 hv hp).1 ha (by decide +kernel)
    (by decide +kernel)
  have hc := (hplain.direct (by decide +kernel)).2
  unfold Advances at hc
  exact advancesFrom_ne hc he

#print axioms id_rejects_report
#print axioms id_rejects_open
#print axioms id_satisfies_rest
#print axioms drops_pass_facts
#print axioms drops_pass_rejected

end AccWf.IdentityAndControls
