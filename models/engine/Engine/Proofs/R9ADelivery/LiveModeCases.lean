import Engine.Proofs.R9ADelivery.AlreadyDraining
import Engine.Proofs.R9ADelivery.LegacyOwnership

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet

/-- The active A2 tag comes from the exact installed generation on the
running architect's reservation, so its native delivery service applies. -/
theorem liveDeliveryWhileNative (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input) (temporal : Temporal r)
    (coverage : R9ARecovery.AdmittedFenceCoverage r)
    {n id : Nat} {key : EscalationKey} {duty : DutyId}
    (first : FirstExecutable r n key duty) (reader : (world (r.state n)).currentArchitect key id)
    (active : ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).phase = .active .a2) :
    DeliveryOutcome r (project r input) n key duty ∨ DepartedDuty r (project r input) n key duty id ∨
      DutyModeDisposition r n key duty := by
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
  rcases runningArchitectEntryHasExactMode r (project r input) boot configured n key id reader first.1.2.1 with
    native | ⟨fence, earlier, _, _, _, _, _, _, window⟩ | ⟨install, earlier, _, _, _, window⟩
  · exact liveNativeEntryOfAdmittedFenceCoverage r input boot causal temporal coverage n key duty id first reader native
  · have draining := (window n earlier (Nat.le_refl _)).2.1
    cases active.symm.trans draining
  · have legacy := (window n earlier (Nat.le_refl _)).1.2.1
    cases active.symm.trans legacy

/-- The actual first conclusion classifies a late birth in a reverse
abort. It is an ownership exclusion, not a native disposition record. -/
theorem reverseAbortOfLateBirthExcludesLive (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input)
    {n fence birth settled old : Nat} {key : EscalationKey} {duty : DutyId}
    {res : Admission.Reservation} {debt : NativeDutyDrain.Debt}
    (afterFence : fence < birth) (beforeQuery : birth < n) (beforeAbort : n ≤ settled)
    (fenced : IssueFenceAt r key.issue old fence .a1 .a2) (before : CutoverRunAt (r.state fence) key old res)
    (writer : r.owner birth = .dispatch) (sameKey : debt.key = key)
    (missing : NativeDutyDrain.source (timed (r.state birth)) duty.native = none)
    (born : NativeDutyDrain.source (timed (r.state (birth + 1))) duty.native = some debt)
    (inside : ∀ k, fence < k → k ≤ settled →
      CutoverRunAt (r.state k) key (old + 1) res ∧ IssueDrainPhase (r.state k) key.issue .a1 .a2 ∧
      ((r.state k).native.drain.ledger (timed (r.state k)) key.issue).epoch = old + 1 ∧
      (timed (r.state k)).current key)
    (abort : CutoverConclusion r settled key.issue (old + 1) .a1 .a2 true)
    (installed : CutoverRunAt (r.state (settled + 1)) key (old + 2) res)
    (currentAfter : (timed (r.state (settled + 1))).current key)
    (stillOpen : ∀ k ≥ n, DutyOpen (r.state k) key duty ∧ ¬ IssueReplaced r k key) :
    LegacyOwnsDeliveryDuty r (project r input) n key duty := by
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
  exact reverseAbortOwnsLateSource r (project r input) boot configured afterFence beforeQuery beforeAbort
    fenced before writer sameKey missing born inside abort installed currentAfter (fun k lo => (stillOpen k lo).1)

#print axioms liveDeliveryWhileNative
#print axioms reverseAbortOfLateBirthExcludesLive

end Engine.V7.Contracts.Proofs.R9ADelivery
