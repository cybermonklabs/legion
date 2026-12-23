import Engine.Proofs.R12b.Admission

namespace Engine.V7.Proofs.R12b

open Engine.V6 Contracts TimedFleet

private theorem uniqueInsertion {s t : Admission.State} {p : Part} {e : Admission.Action}
    (edge : Admission.Step s p e t) (res : Admission.Reservation)
    (new : res ∈ t.occupied) (absent : res ∉ s.occupied) :
    p = .daemon ∧ e = .reserve res.id := by
  cases edge <;> try exact (absent new).elim
  case reserve =>
    rcases List.mem_cons.mp new with inserted | before
    · subst res
      exact ⟨rfl, rfl⟩
    · exact (absent before).elim
  case release => exact (absent (List.mem_filter.mp new).1).elim

/-- An actual new occupied record has a matching native reserve edge and
ID, even when the fleet is observed through the timed projection. -/
theorem nativeReservationOrigin {s t : TimedFleet.State} {p : Part} {e : TimedFleet.Event}
    (edge : TimedFleet.Step s p e t) (res : Admission.Reservation)
    (new : res ∈ t.fleet.occupied) (absent : res ∉ s.fleet.occupied) :
    p = .daemon ∧ e = .base (.admission (.reserve res.id)) ∧
    Admission.Step s.fleet.admission .daemon (.reserve res.id) t.fleet.admission := by
  have admitted := Fleet.stepProjectsAdmission (TimedFleet.projectsFleet edge)
  obtain ⟨owner, label⟩ := uniqueInsertion admitted res new absent
  have labelIsReserve : e = .base (.admission (.reserve res.id)) := by
    cases e with
    | base action =>
      cases action with
      | admission a => cases label; rfl
      | _ => cases label
    | _ => cases label
  subst e
  change p = .daemon at owner
  subst p
  exact ⟨rfl, rfl, admitted⟩

#print axioms nativeReservationOrigin

end Engine.V7.Proofs.R12b
