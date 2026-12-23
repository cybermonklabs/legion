import Engine.Proofs.Ownership.QueueOrigins

namespace Engine.V7.Contracts.Ownership

open Engine.V6 TimedFleet

private def ReservationWrite (s t : TimedFleet.State) (label : Option TimedFleet.Event) : Prop :=
  ∀ id res, t.fleet.grants id = some res → s.fleet.grants id = some res ∨
    label = some (.base (.admission (.reserve id))) ∧ s.fleet.grants id = none ∧
      ∃ x, (NativeDrain.world s).dispatch.issues res.key.issue = some x

private theorem stableGrants {s t : TimedFleet.State} {label} (same : t.fleet.grants = s.fleet.grants) :
    ReservationWrite s t label := by
  intro _ _ written
  rw [same] at written
  exact Or.inl written

private theorem fleetReserveWrite {s t : Fleet.State} {p e} (step : Fleet.Step s p e t)
    (id : Nat) (res : Admission.Reservation) (written : t.grants id = some res) :
    s.grants id = some res ∨ e = .admission (.reserve id) ∧ s.grants id = none ∧
      ∃ x, s.engine.world.dispatch.issues res.key.issue = some x := by
  cases step <;> try exact Or.inl written
  case admission =>
    cases ‹Admission.Step _ _ _ _› <;> try exact Or.inl written
    case reserve =>
      expose_names
      by_cases equal : id = id_1
      · subst id
        have new : (⟨id_1, x.key i, x.row.basis, route⟩ : Admission.Reservation) = res :=
          Option.some.inj (by simpa [Fleet.State.applyAdmission, put] using written)
        subst res
        exact Or.inr ⟨rfl, fresh, x, eligible.1.1⟩
      · exact Or.inl (by simpa [Fleet.State.applyAdmission, Fleet.State.admission, put, equal] using written)
    all_goals expose_names; exact (show False from allowed).elim

private theorem timedReserveWrite {s t : TimedFleet.State} {p e} (step : TimedFleet.Step s p e t) :
    ReservationWrite s t (some e) := by
  intro id res known
  rcases fleetReserveWrite (TimedFleet.projectsFleet step) id res known with stable | ⟨label, info⟩
  · exact Or.inl stable
  · refine Or.inr ⟨?_, info⟩
    cases e <;> first | exact congrArg (fun e => some (TimedFleet.Event.base e)) label | cases label

private theorem observedGrants {s t : TimedFleet.State} {e} (move : AdmissionControls.DispatchObservation s e t) :
    t.fleet.grants = s.fleet.grants := by
  cases move <;> rfl

private theorem trainGrants {flag s t f next p e} (move : NativeFinalization.StepWith flag s f p e t next) :
    next.fleet.grants = f.fleet.grants := by
  cases move <;> try rfl
  case observeOpen => unfold NativeFinalization.observeOpenFleet; split <;> rfl
  case record => unfold NativeFinalization.recordFleet; split <;> rfl

private theorem readyGrants {s : TimedFleet.State} {id ticket w} :
    (NativeTiming.acceptReady s id ticket w).fleet.grants = s.fleet.grants := by
  unfold NativeTiming.acceptReady
  split <;> rfl

private theorem nativeReserveWrite {s t : RuleRunner.State} {p event} (edge : RuleRunner.Step Original s p event t) :
    ReservationWrite s.fleet t.fleet event.capturedFleet := by
  cases edge <;> try exact stableGrants rfl
  case fleet => exact timedReserveWrite (Audit.originalStep (by assumption))
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;>
      first | exact timedReserveWrite (by assumption) | exact stableGrants (observedGrants (by assumption)) | contradiction
  case parent =>
    rcases ParentCapacityControls.originalMoves (by assumption) with actual | ⟨_, observed⟩
    · exact timedReserveWrite actual
    · exact stableGrants (observedGrants observed)
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> try exact stableGrants rfl
    case native => exact timedReserveWrite (by assumption)
    case retire =>
      intro id res known
      rcases timedReserveWrite (‹TimedFleet.Step _ _ (.base (.engine (.engine (.attemptEnded _)))) _›) id res known
      with stable | ⟨impossible, _⟩
      · exact Or.inl stable
      · cases impossible
  case workerClock => cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> exact stableGrants rfl
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _› <;> exact stableGrants rfl
  case drain =>
    have addressed := ‹NativeDrain.Event.cutoverIssue _ = _›
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> try solve | exact stableGrants rfl | cases addressed
    case cancelWorkerReservation =>
      expose_names
      cases successor <;> exact stableGrants rfl
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> try exact stableGrants rfl
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    cases ‹NativeDuties.Duty› <;> exact stableGrants rfl
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with actual | ⟨_, same⟩
    · exact stableGrants (trainGrants actual)
    · rw [same]; exact stableGrants rfl
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact stableGrants rfl
    case delivery => cases ‹False›
    case finalized =>
      expose_names
      have fields := trainGrants recorded
      exact stableGrants fields
  case finalization => exact stableGrants (trainGrants (by assumption))
  case creditWrongDelivery => expose_names; simp [RuleRunner.Rules.creditsWrongDelivery] at fault
  case eligibility =>
    expose_names
    rcases applied with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedReserveWrite (Audit.originalStep publish)
    · exact stableGrants rfl

private theorem reserveWriteAt (r : Runner Original) (n : Nat) :
    ReservationWrite (timed (r.state n)) (timed (r.state (n+1))) (r.event n).capturedFleet := by
  cases tag : r.senderEvent n with
  | some a => rw [((r.senderMoveAt n a).mp tag).2.1]; exact stableGrants rfl
  | none =>
    have valid := r.valid n
    rw [tag] at valid
    exact nativeReserveWrite (by simpa only [Runner.policy, ite_self] using valid.1)

/-- A durable reservation comes from a particular ordinary reserve edge.
Neither a handover nor a response can create a replacement reservation. -/
theorem reservationOrigin (r : Runner Original) (boot : Boots r) (n id : Nat) (res : Admission.Reservation)
    (known : (fleet (r.state n)).grants id = some res) :
    ∃ k < n, ∃ x, (r.event k).capturedFleet = some (.base (.admission (.reserve id))) ∧
      (fleet (r.state k)).grants id = none ∧ (fleet (r.state (k+1))).grants id = some res ∧
      (world (r.state k)).dispatch.issues res.key.issue = some x := by
  induction n with
  | zero =>
    obtain ⟨⟨_, _, _, empty⟩, _⟩ := boot
    change (r.state 0).fleet.fleet.grants id = some res at known
    rw [empty] at known
    cases known
  | succ k earlier =>
    rcases reserveWriteAt r k id res known with old | ⟨label, fresh, x, found⟩
    · obtain ⟨m, before, witness⟩ := earlier old
      exact ⟨m, by omega, witness⟩
    · exact ⟨k, by omega, x, label, fresh, known, found⟩

theorem reservationStampedAtOrigin (r : Runner Original) (boot : Boots r) (n id : Nat)
    (res : Admission.Reservation) (known : (fleet (r.state n)).grants id = some res)
    (configured : ∀ n, (r.state n).native.limits.isSome = true) :
    ∃ k < n, ∃ x, (r.event k).capturedFleet = some (.base (.admission (.reserve id))) ∧
      (world (r.state k)).dispatch.issues res.key.issue = some x ∧
      ((r.state (k+1)).native.drain.rows res.key.issue).effects (.admissionGrant x.modeEpoch, id) =
        some ⟨id, .admissionGrant x.modeEpoch, NativeDrain.issueMode x, x.modeEpoch⟩ := by
  obtain ⟨k, prior, x, label, fresh, allocated, issue⟩ := reservationOrigin r boot n id res known
  exact ⟨k, prior, x, label, issue, reserveAuthorQueues r k res.key.issue id x res (configured k)
    label issue fresh allocated rfl⟩

#print axioms reservationOrigin
#print axioms reservationStampedAtOrigin

end Engine.V7.Contracts.Ownership
