import Engine.Proofs.R9.ExecutableOutboxes
import Engine.Proofs.R9.WakeRegistrationOrigin

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

/-- An accepted registration, a pending terminal request, or an open
canonical duty prevents the corresponding idle-choice scope. The
accepted registration is the actual slot wait, not the latest intent. -/
theorem workingReaderObligationsOrIdle (r : Runner Original) (b : Boundary) (boot : Boots r)
    (wake : WakeProgress r b) (terminal : r9C r) (n : Nat) (key : EscalationKey) (reader : Nat)
    (current : (timed (r.state n)).current key) (admitted : (fleet (r.state n)).hasAdmittedSlot key)
    (running : (world (r.state n)).currentArchitect key reader) :
    ExecutableDuty r b n key ∨
      (∃ ask, RegisteredWait (r.state n) key ask ∧ (world (r.state n)).dispatch.personAnswers ask = none) ∨
      (∃ duty, DutyOpen (r.state n) key duty) ∨ NativeChoice.ready (timed (r.state n)) key := by
  classical
  by_cases registration : ∃ id ask, (world (r.state n)).daemon.personWaits key.issue = some id ∧
      (world (r.state n)).dispatch.personAsks id = some ask ∧ ask.key = key
  · obtain ⟨id, ask, accepted, saved, belongs⟩ := registration
    have registered : RegisteredWait (r.state n) key id :=
      ⟨ask, saved, belongs, committedAskIsAuthored r boot n id ask saved, accepted, current⟩
    cases answered : (world (r.state n)).dispatch.personAnswers id with
    | none => exact Or.inr (Or.inl ⟨id, registered, answered⟩)
    | some mark =>
      cases mark
      have serve : WakeResponsibilityEnds r n key id ∨
          (JointWakeAvailability r n key id → ∃ m ≥ n, ExactNativeWake r n m key id) := by
        rcases wake n key id registered answered with ended | offer
        · exact Or.inl ended
        · apply Or.inr
          intro available
          obtain ⟨m, later, selected, _⟩ := offer available
          exact ⟨m, later, selected⟩
      exact Or.inl (Or.inr (Or.inr (Or.inr (Or.inl ⟨id, registered, answered, serve⟩))))
  by_cases pending : ∃ id req, (fleet (r.state n)).finalRequests id = some req ∧ req.key = key ∧
      (fleet (r.state n)).finalReplies id = none
  · obtain ⟨id, req, queued, belongs, unanswered⟩ := pending
    exact Or.inl (pendingTerminalClassifies r b terminal n key id req queued belongs unanswered)
  by_cases openDuty : ∃ duty, DutyOpen (r.state n) key duty
  · exact Or.inr (Or.inr (Or.inl openDuty))
  refine Or.inr (Or.inr (Or.inr ⟨⟨current, admitted, ?_, ?_, ?_⟩, reader, running⟩))
  · intro id ask accepted saved belongs
    exact registration ⟨id, ask, accepted, saved, belongs⟩
  · intro id req recorded belongs unanswered
    exact pending ⟨id, req, recorded, belongs, unanswered⟩
  · intro duty opened
    apply openDuty
    cases duty with
    | work id => exact ⟨.work id, opened⟩
    | refusal id => exact ⟨.refusal id, opened⟩
    | parent id => exact ⟨.parent id, opened⟩

/-- The Working branch uses the current reader and the same open duty
to which the exact native or typed mode outcome pertains. -/
theorem workingReaderDutyClassifies (r : Runner Original) (b : Boundary) (n : Nat)
    (key : EscalationKey) (reader : Nat) (duty : DutyId)
    (current : (timed (r.state n)).current key) (running : (world (r.state n)).currentArchitect key reader)
    (opened : DutyOpen (r.state n) key duty)
    (outcome : DeliveryOutcome r b n key duty ∨ DepartedDuty r b n key duty reader ∨
      DutyModeDisposition r n key duty ∨ LateDutyCutover r b n key duty ∨ LegacyCarriedDuty r b n key duty) :
    ExecutableDuty r b n key := by
  exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr
    (Or.inl ⟨reader, running, Or.inl ⟨duty, opened, outcome⟩, current⟩))))))

/-- The current reader's classification reduces to the actual open-duty
service or the idle-choice service, without conflating an answered wait
with an idle issue. -/
theorem workingReaderOfDutyAndIdleService (r : Runner Original) (b : Boundary) (boot : Boots r)
    (wake : WakeProgress r b) (terminal : r9C r) (n : Nat) (key : EscalationKey) (reader : Nat)
    (current : (timed (r.state n)).current key) (admitted : (fleet (r.state n)).hasAdmittedSlot key)
    (running : (world (r.state n)).currentArchitect key reader)
    (deliver : ∀ duty, DutyOpen (r.state n) key duty →
      DeliveryOutcome r b n key duty ∨ DepartedDuty r b n key duty reader ∨
        DutyModeDisposition r n key duty ∨ LateDutyCutover r b n key duty ∨ LegacyCarriedDuty r b n key duty)
    (choose : NativeChoice.ready (timed (r.state n)) key → PendingChoice r n key) :
    ExecutableDuty r b n key ∨
      ∃ ask, RegisteredWait (r.state n) key ask ∧ (world (r.state n)).dispatch.personAnswers ask = none := by
  rcases workingReaderObligationsOrIdle r b boot wake terminal n key reader current admitted running with
    executable | wait | ⟨duty, opened⟩ | idle
  · exact Or.inl executable
  · exact Or.inr wait
  · exact Or.inl (workingReaderDutyClassifies r b n key reader duty current running opened (deliver duty opened))
  · exact Or.inl (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (choose idle)))))))))

#print axioms workingReaderOfDutyAndIdleService

#print axioms workingReaderObligationsOrIdle
#print axioms workingReaderDutyClassifies

end Engine.V7.Contracts.Proofs.R9
