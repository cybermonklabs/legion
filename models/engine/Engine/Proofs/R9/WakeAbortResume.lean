import Engine.Proofs.R9.WakeDrainArchitect
import Engine.Proofs.R9.WorkingAdmission
import Engine.Proofs.R9.WorkingLegacy
import Engine.Proofs.R9.WorkingOutcomes

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

/-- The actual abort installs the same admitted run under A2. Its exact
settled ticket cannot be replaced by a native launch inside the drain.
An accepted unanswered wait may suspend the open duty on that same slot. -/
theorem wakeAbortRestoresNativeResponsibility (r : Runner Original) (input : InputTrace) (boot : Boots r)
    {limits : Limits} (config : (r.state 0).native.limits = some limits) (k m id epoch : Nat)
    (key : EscalationKey) (ticket : StartClock) (res : Admission.Reservation) (later : k < m)
    (pending : (timed (r.state k)).pending id ticket) (belongs : ticket.key = key) (role : ticket.role = .architect)
    (settled : StartSettled r (project r input) k id ticket) (result : ObservedEndedTicket r k id ticket)
    (drain : ∀ j, k < j → j ≤ m → IssueDrainPhase (r.state j) key.issue .a2 .a1)
    (conclusion : CutoverConclusion r m key.issue (epoch + 1) .a2 .a1 true)
    (slot : CutoverRunAt (r.state (m + 1)) key (epoch + 2) res)
    (paid : res.route = .alreadyWorking ∨ ∃ reply, (fleet (r.state (k + 1))).grantReplies res.id = some (.committed reply)) :
    ArchitectOwed (r.state (m + 1)) key ∨
      ∃ wait, RegisteredWait (r.state (m + 1)) key wait ∧
        (world (r.state (m + 1))).dispatch.personAnswers wait = none := by
  obtain ⟨⟨row, saved, same, stamp⟩, occupied, resKey⟩ := slot
  have payment : res.route = .alreadyWorking ∨
      ∃ reply, (fleet (r.state (m + 1))).grantReplies res.id = some (.committed reply) :=
    paid.imp (fun working => working) (fun ⟨reply, stored⟩ =>
      ⟨reply, Outbox.grantReplyPersists r (k + 1) res.id (.committed reply) stored (m + 1) (by omega)⟩)
  have admitted : (fleet (r.state (m + 1))).hasAdmittedSlot key := ⟨res, occupied, resKey, payment⟩
  have current := admittedWorkingIsCurrent r boot (m + 1) key row admitted saved same
  have phase := conclusion.2.2.2.2.2.1
  have generation := conclusion.2.2.2.2.2.2.1
  have issue := congrArg EscalationKey.issue resKey
  have align := heldReservationActiveModeAligned r boot config (m + 1) res occupied row .a2
    (by rw [issue]; exact saved) (by rw [issue]; exact phase)
  have native : row.stepless = true := by
    cases flag : row.stepless <;> simp [NativeDrain.issueMode, flag] at align ⊢
  have owns : RuleRunner.nativeDeciderOwns (r.state (m + 1)).native.drain (timed (r.state (m + 1))) key :=
    ⟨row, saved, same.symm, native, phase, generation.trans stamp.symm⟩
  by_cases wait : (world (r.state (m + 1))).openPersonWait key
  · exact Or.inr (unansweredOpenWaitClassifies r boot (m + 1) key current wait)
  · have idle := endedWakeStaysWithoutArchitectInDrain r input boot config k m id key ticket later
      pending belongs role settled result drain
    obtain ⟨x, found, keyOfRow, active⟩ := current
    exact Or.inl ⟨⟨x, res, occupied, resKey, found, keyOfRow.symm, active, wait, payment⟩, idle, owns⟩

#print axioms wakeAbortRestoresNativeResponsibility

end Engine.V7.Contracts.Proofs.R9
