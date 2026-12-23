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

private theorem reserveOfTimed {s t : TimedFleet.State} {p event res}
    (edge : TimedFleet.Step s p event t)
    (fresh : res ∈ t.fleet.occupied ∧ res ∉ s.fleet.occupied) :
    Admission.Step s.fleet.admission .daemon (.reserve res.id) t.fleet.admission :=
  (nativeReservationOrigin edge res fresh.1 fresh.2).2.2

private theorem reserveOfObserved {s t : TimedFleet.State} {e res}
    (step : AdmissionControls.DispatchObservation s e t)
    (fresh : res ∈ t.fleet.occupied ∧ res ∉ s.fleet.occupied) : False := by
  cases step <;> exact fresh.2 fresh.1

private theorem finalizationKeepsOccupied {allow s f p e next t}
    (step : NativeFinalization.StepWith allow s f p e next t) :
    t.fleet.occupied = f.fleet.occupied := by
  cases step <;> try rfl
  · unfold NativeFinalization.observeOpenFleet
    split <;> rfl
  · unfold NativeFinalization.recordFleet
    split <;> rfl

private theorem dutiesKeepOccupied {s f z p e next t z'}
    (step : NativeDuties.Step s f z p e next t z') :
    t.fleet.occupied = f.fleet.occupied := by
  cases step <;> try rfl
  case delivery => cases ‹NativeDuties.Duty› <;> rfl
  case finalized =>
    have step := ‹NativeFinalization.Step _ _ _ _ _ _›
    have kept := finalizationKeepsOccupied step
    exact kept

private theorem reserveOfNative {s t : RuleRunner.State} {p event res}
    (edge : RuleRunner.Step Original s p event t)
    (fresh : res ∈ (fleet t).occupied ∧ res ∉ (fleet s).occupied) :
    Admission.Step (fleet s).admission .daemon (.reserve res.id) (fleet t).admission := by
  cases edge <;> try exact (fresh.2 fresh.1).elim
  case fleet => exact reserveOfTimed (Audit.originalStep ‹Audit.MoveWith .original _ _ _ _›) fresh
  case admission =>
    cases ‹AdmissionControls.MoveWith .original _ _ _ _›
    · exact reserveOfTimed ‹TimedFleet.Step _ _ _ _› fresh
    · exact (reserveOfObserved ‹AdmissionControls.DispatchObservation _ _ _› fresh).elim
    all_goals contradiction
  case parent =>
    cases ‹ParentCapacityControls.MoveWith .original _ _ _ _›
    · exact reserveOfTimed ‹TimedFleet.Step _ _ _ _› fresh
    · exact (reserveOfObserved ‹AdmissionControls.DispatchObservation _ _ _› fresh).elim
    · contradiction
  case gap =>
    cases ‹GapControls.Step .original _ _ _ _› <;> first
      | exact (fresh.2 fresh.1).elim
      | exact reserveOfTimed ‹TimedFleet.Step _ _ _ _› fresh
      | contradiction
  case eligibility =>
    expose_names
    rcases applied with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · have projected := nativeReservationOrigin (Audit.originalStep publish) res fresh.1 fresh.2
      cases projected.1
    · exact (fresh.2 fresh.1).elim
  all_goals
    first
    | (cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> exact (fresh.2 fresh.1).elim)
    | (cases ‹WorkerDueSource.Step _ _ _ _ _ _ _› <;> exact (fresh.2 fresh.1).elim)
    | (cases ‹NativeDrain.Step _ _ _ _ _ _› <;> first
        | exact (fresh.2 fresh.1).elim
        | exact reserveOfTimed ‹TimedFleet.Step _ _ _ _› fresh
        | (cases ‹Option Nat› <;> exact (fresh.2 fresh.1).elim))
    | exact (fresh.2 ((dutiesKeepOccupied ‹NativeDuties.Step _ _ _ _ _ _ _ _›) ▸ fresh.1)).elim
    | (cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> first
        | exact (fresh.2 fresh.1).elim
        | exact (fresh.2 ((dutiesKeepOccupied ‹NativeDuties.Step _ _ _ _ _ _ _ _›) ▸ fresh.1)).elim)
    | (cases ‹NativeFinalization.Intake _ _ _ _ _ _› <;> first
        | exact (fresh.2 fresh.1).elim
        | exact (fresh.2 ((finalizationKeepsOccupied ‹NativeFinalization.Step _ _ _ _ _ _›) ▸ fresh.1)).elim)
    | exact (fresh.2 ((finalizationKeepsOccupied ‹NativeFinalization.StepWith _ _ _ _ _ _ _›) ▸ fresh.1)).elim
    | (expose_names; simp [RuleRunner.Rules.creditsWrongDelivery] at fault)
    | contradiction

/-- On an original composed run, every new reservation comes from its
native reserve relation, not from a sender or reconnect effect. -/
theorem originalReservationUsesNativeReserve (r : Runner Original) (n : Nat)
    (res : Admission.Reservation) (new : NewReservation r n res) :
    Admission.Step (fleet (r.state n)).admission .daemon (.reserve res.id)
      (fleet (r.state (n + 1))).admission := by
  have step := r.valid n
  have original : r.policy n = Original := by simp [Runner.policy]
  change ComposedStep (r.policy n) _ _ _ _ _ _ _ at step
  rw [original] at step
  cases sender : r.senderEvent n with
  | none =>
    rw [sender] at step
    exact reserveOfNative step.1 new
  | some action =>
    rw [sender] at step
    exact (new.2 (step.2.1.1 ▸ new.1)).elim

#print axioms originalReservationUsesNativeReserve

end Engine.V7.Proofs.R12b
