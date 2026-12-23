import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

/-- A handover adds a fresh generation without replacing old stamps. -/
theorem handoverKeepsEffect {s : NativeDrain.State} {f : TimedFleet.State} {owner issue : IssueId}
    {target : OpaqueModeDrain.Mode} {epoch : Nat} {addr : NativeDrain.Addr} {effect : OpaqueModeDrain.Effect}
    (saved : (s.rows issue).effects addr = some effect) :
    ((s.handoverGrants f owner target epoch).rows issue).effects addr = some effect := by
  by_cases same : issue = owner
  · subst issue
    classical
    have notSelected : ¬ (addr.1 = .admissionGrant epoch ∧ s.canHandoverGrant f owner epoch addr.2) := by
      intro eligible
      have exactAddr : addr = (.admissionGrant epoch, addr.2) := Prod.ext eligible.1 rfl
      have absent := eligible.2.2.2.2.2
      rw [← exactAddr, saved] at absent
      cases absent
    simp [NativeDrain.State.handoverGrants, NativeDrain.State.setRows, notSelected, saved]
  · simpa only [NativeDrain.State.handoverGrants, NativeDrain.State.setRows, ite_eq_right same] using saved

theorem handoverKeepsOtherDisposition (s : NativeDrain.State) (f : TimedFleet.State)
    (owner issue : Nat) (addr : NativeDrain.Addr) (target : OpaqueModeDrain.Mode) (epoch : Nat)
    (other : ∀ generation, addr.1 ≠ .admissionGrant generation) :
    ((s.handoverGrants f owner target epoch).rows issue).dispositions addr = (s.rows issue).dispositions addr := by
  by_cases same : issue = owner
  · subst issue
    have distinct : addr ≠ s.oldGrantAddr f owner addr.2 := fun eq => other _ (congrArg Prod.fst eq)
    simp [NativeDrain.State.handoverGrants, NativeDrain.State.setRows, distinct]
  · simp [NativeDrain.State.handoverGrants, NativeDrain.State.setRows, same]

theorem switchAttachedKeepsEffect (s : NativeDrain.State) (f : TimedFleet.State)
    (owner issue : IssueId) (next : OpaqueModeDrain.State) (event : OpaqueModeDrain.Event)
    (addr : NativeDrain.Addr) (effect : OpaqueModeDrain.Effect) (saved : (s.rows issue).effects addr = some effect) :
    ((s.switchAttachedGrants f owner next event).rows issue).effects addr = some effect := by
  cases event <;> try exact saved
  · exact handoverKeepsEffect saved
  · cases phase : next.phase <;> simp only [NativeDrain.State.switchAttachedGrants, phase]
    · exact handoverKeepsEffect saved
    · exact saved

theorem switchAttachedKeepsOtherDisposition (s : NativeDrain.State) (f : TimedFleet.State)
    (owner issue : Nat) (addr : NativeDrain.Addr) (next : OpaqueModeDrain.State) (event : OpaqueModeDrain.Event)
    (other : ∀ generation, addr.1 ≠ .admissionGrant generation) :
    ((s.switchAttachedGrants f owner next event).rows issue).dispositions addr = (s.rows issue).dispositions addr := by
  cases event <;> try rfl
  · exact handoverKeepsOtherDisposition _ _ _ _ _ _ _ other
  · cases phase : next.phase <;> simp only [NativeDrain.State.switchAttachedGrants, phase]
    exact handoverKeepsOtherDisposition _ _ _ _ _ _ _ other

theorem switchAttachedKeepsReceipts (s : NativeDrain.State) (f : TimedFleet.State)
    (owner issue : IssueId) (next : OpaqueModeDrain.State) (event : OpaqueModeDrain.Event) :
    ((s.switchAttachedGrants f owner next event).rows issue).receipts = (s.rows issue).receipts := by
  cases event <;> try rfl
  · exact NativeDrain.State.handoverGrantKeepsReceipts _ _ _ _ _ _
  · cases phase : next.phase <;> simp only [NativeDrain.State.switchAttachedGrants, phase]
    exact NativeDrain.State.handoverGrantKeepsReceipts _ _ _ _ _ _

/-- A handed-over grant records its new typed stamp, not a transport
response or a disposition of that fresh address. The old address alone
gets a handover disposition. -/
theorem handoverStartsUnanswered {s : NativeDrain.State} {f : TimedFleet.State} {i generation id : Nat}
    (target : OpaqueModeDrain.Mode) (eligible : s.canHandoverGrant f i generation id)
    (noReceipt : (s.rows i).receipts (.admissionGrant generation, id) = none)
    (noDisposition : (s.rows i).dispositions (.admissionGrant generation, id) = none) :
    let next := s.handoverGrants f i target generation
    let addr : NativeDrain.Addr := (.admissionGrant generation, id)
    (next.rows i).effects addr = some ⟨id, .admissionGrant generation, target, generation⟩ ∧
    (next.rows i).receipts addr = none ∧ (next.rows i).dispositions addr = none ∧
    (next.rows i).dispositions (s.oldGrantAddr f i id) = some (.grantHandedOver generation) := by
  let addr : NativeDrain.Addr := (.admissionGrant generation, id)
  have different : addr ≠ s.oldGrantAddr f i id := by
    intro same
    exact eligible.2.1 (same ▸ eligible.2.2.2.2)
  obtain ⟨new, old, _⟩ := s.handoverGrantExactly target eligible
  refine ⟨new, ?_, ?_, old⟩
  · exact (congrFun (s.handoverGrantKeepsReceipts f i i target generation) addr).trans noReceipt
  · change ((s.handoverGrants f i target generation).rows i).dispositions addr = none
    simp [NativeDrain.State.handoverGrants, NativeDrain.State.setRows, addr, different, noDisposition]

#print axioms handoverStartsUnanswered

#print axioms handoverKeepsEffect
#print axioms handoverKeepsOtherDisposition
#print axioms switchAttachedKeepsEffect
#print axioms switchAttachedKeepsOtherDisposition
#print axioms switchAttachedKeepsReceipts

end Engine.V7.Contracts.Proofs.R9
