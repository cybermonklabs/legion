import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private structure LeaseTables (s : Admission.State) : Prop where
  request : ∀ res ∈ s.occupied, s.requests res.id = some res
  uniqueIssue : ∀ a ∈ s.occupied, ∀ b ∈ s.occupied, a.key.issue = b.key.issue → a = b
  replyRoute : ∀ id reply, s.replies id = some reply → ∃ res, s.requests id = some res ∧ res.route = .needsGrant

private def CurrentKey (s : World) (key : EscalationKey) : Prop :=
  ∃ row, s.dispatch.issues key.issue = some row ∧ key = row.key key.issue ∧ row.active

private def AdmittedAt (s : Admission.State) (key : EscalationKey) : Prop :=
  ∃ res ∈ s.occupied, res.key = key ∧
    (res.route = .alreadyWorking ∨ ∃ grant, s.replies res.id = some (.committed grant))

private def LeaseStep (s t : Admission.State) : Prop :=
  LeaseTables s → LeaseTables t ∧ ∀ key, CurrentKey s.world key → AdmittedAt s key → AdmittedAt t key

private theorem keepsLeaseTables {s t : Admission.State}
    (occupied : t.occupied = s.occupied) (requests : t.requests = s.requests) (replies : t.replies = s.replies) :
    LeaseStep s t := by
  intro old
  refine ⟨⟨?_, ?_, ?_⟩, ?_⟩
  · simpa only [occupied, requests] using old.request
  · simpa only [occupied] using old.uniqueIssue
  · simpa only [requests, replies] using old.replyRoute
  · intro key _ admitted
    simpa only [AdmittedAt, occupied, replies] using admitted

private theorem admissionLease {s t : Admission.State} {p e} (step : Admission.Step s p e t) : LeaseStep s t := by
  cases step <;> try exact keepsLeaseTables rfl rfl rfl
  case reserve =>
    expose_names
    let new : Admission.Reservation := ⟨id, x.key i, x.row.basis, route⟩
    intro old
    have freeId {res : Admission.Reservation} (present : res ∈ s.occupied) : res.id ≠ id := by
      intro same
      have found := old.request res present
      rw [same, fresh] at found
      cases found
    refine ⟨⟨?_, ?_, ?_⟩, ?_⟩
    · intro res present
      rcases List.mem_cons.mp present with rfl | held
      · simp [put]
      · simpa [put, freeId held] using old.request res held
    · intro a aIn b bIn key
      rcases List.mem_cons.mp aIn with rfl | aOld <;> rcases List.mem_cons.mp bIn with rfl | bOld
      · rfl
      · exact (eligible.2.2 b bOld key.symm).elim
      · exact (eligible.2.2 a aOld key).elim
      · exact old.uniqueIssue a aOld b bOld key
    · intro j reply recorded
      obtain ⟨res, found, needs⟩ := old.replyRoute j reply recorded
      have other : j ≠ id := by
        intro same
        rw [same, fresh] at found
        cases found
      exact ⟨res, by simpa [put, other] using found, needs⟩
    · rintro key _ ⟨res, held, keyed, answered⟩
      exact ⟨res, List.mem_cons.mpr (Or.inr held), keyed, answered⟩
  case answer =>
    expose_names
    intro old
    refine ⟨⟨old.request, old.uniqueIssue, ?_⟩, ?_⟩
    · intro j reply recorded
      by_cases same : j = id
      · subst j
        exact ⟨r, sent, route⟩
      · exact old.replyRoute j reply (by simpa [put, same] using recorded)
    · rintro key _ ⟨res, held, keyed, working | ⟨grant, applied⟩⟩
      · exact ⟨res, held, keyed, Or.inl working⟩
      · have distinct : res.id ≠ id := by
          intro same
          rw [same, unanswered] at applied
          cases applied
        exact ⟨res, held, keyed, Or.inr ⟨grant, by simpa [put, distinct] using applied⟩⟩
  case release =>
    expose_names
    intro old
    refine ⟨⟨?_, ?_, old.replyRoute⟩, ?_⟩
    · intro other inAfter
      exact old.request other (List.mem_filter.mp inAfter).1
    · intro a aIn b bIn
      exact old.uniqueIssue a (List.mem_filter.mp aIn).1 b (List.mem_filter.mp bIn).1
    · rintro key ⟨row, found, current, active⟩ ⟨res, present, keyed, paid⟩
      have different : res.key.issue ≠ r.key.issue := by
        intro same
        have selected := old.uniqueIssue res present r held same
        subst r
        rcases reason with ⟨why, refusal⟩ | ⟨readRow, recorded, bad⟩
        · rcases paid with working | ⟨grant, committed⟩
          · obtain ⟨asked, looked, grantRoute⟩ := old.replyRoute res.id (.refused why) refusal
            have same := Option.some.inj ((old.request res present).symm.trans looked)
            subst asked
            cases working.symm.trans grantRoute
          · cases refusal.symm.trans committed
        · rw [keyed, found] at recorded
          have same := Option.some.inj recorded
          subst readRow
          rw [keyed] at bad
          rcases bad with changed | done | backlog | icebox | triage
          · exact changed current.symm
          · simp [Issue.active, done] at active
          · simp [Issue.active, backlog] at active
          · simp [Issue.active, icebox] at active
          · simp [Issue.active, triage] at active
      exact ⟨res, List.mem_filter.mpr ⟨present, by simp [different]⟩, keyed, paid⟩

private theorem transportLeaseTarget {s t u : Admission.State}
    (carry : LeaseStep s t) (held : u.occupied = t.occupied) (asked : u.requests = t.requests)
    (answered : u.replies = t.replies) : LeaseStep s u := by
  intro old
  obtain ⟨next, still⟩ := carry old
  refine ⟨⟨?_, ?_, ?_⟩, ?_⟩
  · simpa only [held, asked] using next.request
  · simpa only [held] using next.uniqueIssue
  · simpa only [asked, answered] using next.replyRoute
  · simpa only [AdmittedAt, held, answered] using still

private theorem fleetLease {s t : Fleet.State} {p e} (step : Fleet.Step s p e t) : LeaseStep s.admission t.admission := by
  cases step <;> try exact keepsLeaseTables rfl rfl rfl
  case admission =>
    expose_names
    exact transportLeaseTarget (admissionLease move) rfl rfl rfl

private theorem timedLease {s t : TimedFleet.State} {p e} (step : TimedFleet.Step s p e t) :
    LeaseStep s.fleet.admission t.fleet.admission :=
  fleetLease (TimedFleet.projectsFleet step)

private theorem observedLease {s t : TimedFleet.State} {e} (step : AdmissionControls.DispatchObservation s e t) :
    LeaseStep s.fleet.admission t.fleet.admission := by
  cases step <;> exact keepsLeaseTables rfl rfl rfl

private theorem finalizationLease {flag s t f next p event}
    (step : NativeFinalization.StepWith flag s f p event t next) : LeaseStep f.fleet.admission next.fleet.admission := by
  cases step <;> try exact keepsLeaseTables rfl rfl rfl
  case observeOpen => unfold NativeFinalization.observeOpenFleet; split <;> exact keepsLeaseTables rfl rfl rfl
  case record => unfold NativeFinalization.recordFleet; split <;> exact keepsLeaseTables rfl rfl rfl

private theorem nativeLease {s t : RuleRunner.State} {p e} (move : RuleRunner.Step Original s p e t) :
    LeaseStep s.fleet.fleet.admission t.fleet.fleet.admission := by
  cases move <;> try exact keepsLeaseTables rfl rfl rfl
  case fleet => exact timedLease (Audit.originalStep (by assumption))
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact timedLease (by assumption)
    | exact observedLease (by assumption)
    | contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first
    | exact keepsLeaseTables rfl rfl rfl
    | exact timedLease (by assumption)
    | contradiction
  case parent =>
    rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with actual | ⟨_, observed⟩
    · exact timedLease actual
    · exact observedLease observed
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> simp only [RuleRunner.Rules.afterWorkerClock] <;>
      exact keepsLeaseTables rfl rfl rfl
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›; exact keepsLeaseTables rfl rfl rfl
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> first
    | exact keepsLeaseTables rfl rfl rfl
    | exact timedLease (by assumption)
    | contradiction
    | (expose_names; cases successor <;> exact keepsLeaseTables rfl rfl rfl)
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> try exact keepsLeaseTables rfl rfl rfl
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    cases ‹NativeDuties.Duty› <;> exact keepsLeaseTables rfl rfl rfl
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with actual | ⟨_, rfl⟩
    · exact finalizationLease actual
    · exact keepsLeaseTables rfl rfl rfl
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact keepsLeaseTables rfl rfl rfl
    case delivery => contradiction
    case finalized =>
      expose_names
      exact transportLeaseTarget (finalizationLease recorded) rfl rfl rfl
  case finalization => exact finalizationLease (by assumption)
  case eligibility =>
    rcases ‹(_ ∧ _) ∨ (_ ∧ _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedLease (Audit.originalStep (by assumption))
    · exact keepsLeaseTables rfl rfl rfl
  case creditWrongDelivery => simp [RuleRunner.Rules.creditsWrongDelivery] at *

private theorem leaseStepAt (r : Runner Original) (n : Nat) :
    LeaseStep (fleet (r.state n)).admission (fleet (r.state (n + 1))).admission := by
  cases tag : r.senderEvent n with
  | some action => rw [((r.senderMoveAt n action).mp tag).2.1]; exact keepsLeaseTables rfl rfl rfl
  | none =>
    have valid := r.valid n
    rw [tag] at valid
    exact nativeLease (by simpa only [Runner.policy, ite_self] using valid.1)

private theorem bootedLeases (r : Runner Original) (boot : Boots r) (n : Nat) :
    LeaseTables (fleet (r.state n)).admission := by
  induction n with
  | zero =>
    obtain ⟨⟨_, _, _, empty⟩, _⟩ := boot
    change LeaseTables (r.state 0).fleet.fleet.admission
    rw [empty]
    refine ⟨?_, ?_, ?_⟩
    · intro _ absent
      cases absent
    · intro _ absent
      cases absent
    · intro _ _ absent
      cases absent
  | succ n old => exact (leaseStepAt r n old).1

/-- A slot admitted to this exact current run survives the next original
edge. A release for some different run or issue cannot take it. -/
theorem currentAdmittedSlotPersists (r : Runner Original) (boot : Boots r) (n : Nat) (key : EscalationKey)
    (current : (timed (r.state n)).current key) (slot : (fleet (r.state n)).hasAdmittedSlot key) :
    (fleet (r.state (n + 1))).hasAdmittedSlot key :=
  (leaseStepAt r n (bootedLeases r boot n)).2 key current slot

#print axioms currentAdmittedSlotPersists

end Engine.V7.Contracts.Proofs.R9A
