import Engine.Proofs.R9ARecovery.AdmittedCoverage
import Engine.Proofs.R9ADelivery.ParentLiveDrain
import Engine.Proofs.R9ADelivery.ParentLegacyHistory

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet

private theorem liveDeliveryAlreadyDrainingNative (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input) (fair : Temporal r)
    (coverage : R9ARecovery.AdmittedFenceCoverage r)
    {n id : Nat} {key : EscalationKey} {duty : DutyId}
    (first : FirstExecutable r n key duty) (reader : (world (r.state n)).currentArchitect key id)
    (notLegacy : ¬ LegacyOwnsDeliveryDuty r (project r input) n key duty)
    (phase : IssueDrainPhase (r.state n) key.issue .a2 .a1) :
    DeliveryOutcome r (project r input) n key duty ∨ LiveDepartedDuty r (project r input) n key duty id ∨
    DutyModeDisposition r n key duty ∨ LateDutyCutover r (project r input) n key duty := by
  have durable (notParent : ∀ parent, duty ≠ .parent parent) :
      DeliveryOutcome r (project r input) n key duty ∨ LiveDepartedDuty r (project r input) n key duty id ∨
      DutyModeDisposition r n key duty ∨ LateDutyCutover r (project r input) n key duty := by
    rcases alreadyDrainingA2SettlesDurableDuty r input boot causal fair coverage notParent first.1.1 first.1.2.1 reader phase with
      delivered | recorded | late
    · exact Or.inl delivered
    · exact Or.inr (Or.inr (Or.inl recorded))
    · exact Or.inr (Or.inr (Or.inr late))
  cases duty with
  | work _ => exact durable (fun _ invalid => by cases invalid)
  | refusal _ => exact durable (fun _ invalid => by cases invalid)
  | parent parent =>
    have belongs : parent.parent = key := first.1.1.1
    subst key
    rcases alreadyDrainingA2SettlesParentDuty r input boot causal fair coverage first reader phase with
      delivered | departed | recorded | excluded
    · exact Or.inl delivered
    · exact Or.inr (Or.inl departed)
    · exact Or.inr (Or.inr (Or.inl recorded))
    · exact (notLegacy excluded).elim

private theorem liveDeliveryDuringReverseDrain (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input) (fair : Temporal r)
    (coverage : R9ARecovery.AdmittedFenceCoverage r)
    {n id : Nat} {key : EscalationKey} {duty : DutyId}
    (first : FirstExecutable r n key duty) (reader : (world (r.state n)).currentArchitect key id)
    (notLegacy : ¬ LegacyOwnsDeliveryDuty r (project r input) n key duty)
    (phase : IssueDrainPhase (r.state n) key.issue .a1 .a2) :
    DeliveryOutcome r (project r input) n key duty ∨ LiveDepartedDuty r (project r input) n key duty id ∨
    DutyModeDisposition r n key duty ∨ LateDutyCutover r (project r input) n key duty ∨
    LegacyCarriedDuty r (project r input) n key duty := by
  rcases runningDrainYieldsExactConclusionOrOutcome r input boot causal fair.2.1 coverage
    n key duty id .a1 .a2 first.1.2.1 reader phase with
    delivered | ⟨fence, settled, old, res, aborted, afterFence, beforeInstall, fenced, before,
      _, window, cutover, installed, currentAfter, grant, openRun⟩
  · exact Or.inl delivered
  cases aborted with
  | false =>
    exact reverseFinishSettlesLiveDuty r input boot causal fair coverage first reader notLegacy phase
      ⟨fence, settled, old, res, afterFence, beforeInstall, fenced, before, window, cutover, installed, currentAfter, grant, openRun⟩
  | true =>
    have durable (notParent : ∀ parent, duty ≠ .parent parent) :
        DeliveryOutcome r (project r input) n key duty ∨ LegacyCarriedDuty r (project r input) n key duty := by
      rcases reverseAbortSettlesDurableDuty r input boot causal notParent first reader afterFence beforeInstall fenced before
        window cutover installed currentAfter (fun k lo => (openRun k lo).1) with delivered | carried | excluded
      · exact Or.inl delivered
      · exact Or.inr carried
      · exact (notLegacy excluded).elim
    have result : DeliveryOutcome r (project r input) n key duty ∨ LegacyCarriedDuty r (project r input) n key duty := by
      cases duty with
      | work _ => exact durable (fun _ invalid => by cases invalid)
      | refusal _ => exact durable (fun _ invalid => by cases invalid)
      | parent parent =>
        have belongs : parent.parent = key := first.1.1.1
        subst key
        rcases reverseAbortSettlesParentDuty r input boot causal first reader afterFence beforeInstall fenced before
          window cutover installed currentAfter (fun k lo => (openRun k lo).1) with carried | excluded
        · exact Or.inr carried
        · exact (notLegacy excluded).elim
    exact result.elim Or.inl (fun carried => Or.inr (Or.inr (Or.inr (Or.inr carried))))

private theorem liveDeliveryWhileLegacy (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input)
    {n id : Nat} {key : EscalationKey} {duty : DutyId}
    (first : FirstExecutable r n key duty) (reader : (world (r.state n)).currentArchitect key id)
    (notLegacy : ¬ LegacyOwnsDeliveryDuty r (project r input) n key duty)
    (phase : ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).phase = .active .a1) :
    DeliveryOutcome r (project r input) n key duty ∨ LegacyCarriedDuty r (project r input) n key duty := by
  have durable (notParent : ∀ parent, duty ≠ .parent parent) :
      DeliveryOutcome r (project r input) n key duty ∨ LegacyCarriedDuty r (project r input) n key duty := by
    rcases activeLegacySettlesDurableDuty r input boot causal notParent first reader phase with delivered | carried | excluded
    · exact Or.inl delivered
    · exact Or.inr carried
    · exact (notLegacy excluded).elim
  cases duty with
  | work _ => exact durable (fun _ invalid => by cases invalid)
  | refusal _ => exact durable (fun _ invalid => by cases invalid)
  | parent parent =>
    have belongs : parent.parent = key := first.1.1.1
    subst key
    rcases activeLegacySettlesParentDuty r input boot causal first reader phase with carried | excluded
    · exact Or.inr carried
    · exact (notLegacy excluded).elim

/-- The original engine discharges each live duty on the reservation and
mode generation that actually owns it. -/
theorem certifiedLiveDelivery : CertifiedOriginal Temporal LiveDelivery := by
  intro r input boot causal fair n key duty id first reader notLegacy
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
  have coverage := R9ARecovery.admittedFenceCoverage r input boot causal fair
  rcases liveDeliveryObservationMode r boot configured n key.issue with native | legacy | draining | reverse
  · rcases liveDeliveryWhileNative r input boot causal fair coverage first reader native with delivered | departed | recorded
    · exact Or.inl delivered
    · exact Or.inr (Or.inl (Or.inl departed))
    · exact Or.inr (Or.inr (Or.inl recorded))
  · rcases liveDeliveryWhileLegacy r input boot causal first reader notLegacy legacy with delivered | carried
    · exact Or.inl delivered
    · exact Or.inr (Or.inr (Or.inr (Or.inr carried)))
  · rcases liveDeliveryAlreadyDrainingNative r input boot causal fair coverage first reader notLegacy draining with
      delivered | departed | recorded | late
    · exact Or.inl delivered
    · exact Or.inr (Or.inl departed)
    · exact Or.inr (Or.inr (Or.inl recorded))
    · exact Or.inr (Or.inr (Or.inr (Or.inl late)))
  · exact liveDeliveryDuringReverseDrain r input boot causal fair coverage first reader notLegacy reverse

#print axioms certifiedLiveDelivery

end Engine.V7.Contracts.Proofs.R9ADelivery
