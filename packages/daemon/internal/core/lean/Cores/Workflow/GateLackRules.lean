import Cores.Workflow.GateUnreadRules

namespace Workflow.GateLackRules

open Workflow.Rows Workflow.LackingRules Workflow.UnreadRules

/-- A merge task whose standing read lacks a required attestation head. -/
def LackGateAttesterCase (s : State) (t : Task) : Prop :=
  s.attests = true ∧ s.lingers = false ∧ onMain t = false ∧ t.state = TaskRunning ∧ t.wait = WaitAttestation ∧
    merges t = true ∧ implements t = false ∧ inputsDone s.tasks t = true ∧ readStands s t = true ∧
    containsAttestationHeads s t = false ∧ (stepAt t (firstAttesting t)).2 = true

instance (s : State) (t : Task) : Decidable (LackGateAttesterCase s t) := by
  unfold LackGateAttesterCase; infer_instance

theorem gateReadLacksHead_iff (s : State) (t : Task) :
    gateReadLacksHead s t = true ↔ t.state = TaskRunning ∧ t.wait = WaitAttestation ∧ merges t = true ∧
      inputsDone s.tasks t = true ∧ readStands s t = true ∧ containsAttestationHeads s t = false := by
  unfold gateReadLacksHead
  simp only [Bool.and_eq_true, Bool.not_eq_true', beq_iff_eq, and_assoc]

theorem rejoinsUnread_of_lackCase {s : State} {t : Task} (h : LackGateAttesterCase s t) :
    rejoinsUnread s t = true := by
  obtain ⟨ha, hl, hm, hr, hw, hmg, hi, hd, hs, hx, -⟩ := h
  have hg : gateReadLacksHead s t = true := (gateReadLacksHead_iff s t).mpr ⟨hr, hw, hmg, hd, hs, hx⟩
  unfold rejoinsUnread
  simp [ha, hl, hm, hr, hw, hmg, hi, hg]

theorem gate_lacking_rejoins : RejoinsIn LackGateAttesterCase returnLacking := fun st hc j hj hu =>
  (((returnLacking_spec st hc).2.1 j hj).2.1 (rejoinsUnread_of_lackCase hu)).1 hu.2.2.2.2.2.2.2.2.2.2

theorem gate_lacking_joins (st : Stepping) (hc : Contract st.s) (j : Nat) (hj : j < st.s.tasks.length)
    (hu : LackGateAttesterCase st.s (st.s.tasks.getD j default)) :
    ((returnLacking st).s.tasks.getD j default).state = TaskRunning ∧
      ((returnLacking st).s.tasks.getD j default).wait = WaitJoin := by
  rw [gate_lacking_rejoins st hc j hj hu]
  exact ⟨rfl, rfl⟩

/-- info: 'Workflow.GateLackRules.gate_lacking_rejoins' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms gate_lacking_rejoins
/-- info: 'Workflow.GateLackRules.gate_lacking_joins' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms gate_lacking_joins

end Workflow.GateLackRules
