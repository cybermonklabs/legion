import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.Outbox

open Engine.V6 TimedFleet

/-- A successful canonical answer still sees the original todo basis. In
particular, eligibility alone does not revive a stale reservation. -/
theorem committedGrantHasTodoBasis (s : Admission.State) (res : Admission.Reservation)
    (grant : V3.Grant) (reply : (s.answer res).1 = .committed grant) :
    ∃ row, s.world.dispatch.issues res.key.issue = some row ∧
      row.row.basis = res.basis ∧ row.row.status = .todo ∧ row.row.managed = true := by
  cases found : s.world.dispatch.issues res.key.issue with
  | none => simp [Admission.State.answer, found] at reply
  | some row =>
    simp only [Admission.State.answer, found] at reply
    split at reply
    · split at reply
      · cases reply
      · rename_i next written accepted
        unfold V3.grantAdmission at accepted
        split at accepted
        · rename_i relevant
          exact ⟨row, rfl, relevant.1, relevant.2.1, relevant.2.2.1⟩
        · cases accepted
    · cases reply

#print axioms committedGrantHasTodoBasis

end Engine.V7.Contracts.Proofs.Outbox
