import Cores.Workflow.AuxiliaryAttestation
import Cores.Workflow.GateRepair

namespace Workflow.GateRepair

open AuxiliaryAttestation SettleAttest

/-- Progress in the abstract carrier: selecting a finished off-main attester uses its
ordinary rejoin, asks exactly that attester's first join, and leaves the auxiliary ledger
unchanged. This does not claim a `NextMove` of the operational state. -/
theorem abstractCarrier_offMainMove (admit : AuxAdmit) (c : AuxCarrier) (i : Nat)
    (hi : i < c.st.s.tasks.length)
    (allowed : finishedRejoinAllowed (c.st.s.tasks.getD i default) = true)
    (first : (stepAt (c.st.s.tasks.getD i default) (firstAttesting (c.st.s.tasks.getD i default))).2 = true) :
    let t := c.st.s.tasks.getD i default
    let out := applyRepairMove admit c (.rejoin i)
    out.entries = c.entries ∧ out.st.s.tasks.getD i default = Rejoined t ∧
      ∃ e ∈ out.st.effects, e.kind = EffectJoin ∧ e.join.task = t.id ∧
        e.join.place = firstAttesting t ∧ e.join.attempt = t.joinAttempt + 1 := by
  dsimp only [applyRepairMove]
  simp only [rejoinFinishedAt, allowed, ↓reduceIte]
  have hImpl : implements (c.st.s.tasks.getD i default) = false := by
    simp only [finishedRejoinAllowed, Bool.and_eq_true, Bool.not_eq_true'] at allowed
    exact allowed.1.2
  have exactTask := (LackingRules.rejoinAttester_spec c.st i hi hImpl).2.2.1.1 first
  refine ⟨trivial, exactTask, ?_⟩
  rw [rejoin_full c.st i hImpl first]
  simp only [rejoinedFrom]
  refine ⟨_, ?_, ?_⟩
  · first
    | exact List.mem_append_right _ (List.mem_append_right _ (List.mem_singleton_self _))
    | exact List.mem_append_right _ (List.mem_singleton_self _)
  · exact ⟨rfl, rfl, rfl, rfl⟩

#print axioms abstractCarrier_offMainMove

end Workflow.GateRepair
