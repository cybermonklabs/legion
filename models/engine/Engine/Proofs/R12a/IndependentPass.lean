import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R12a

open Engine.V6
open TimedFleet
open NativeFinalization (DeliveryKey TaskKey)

private theorem implementerStays {s t : NativeFinalization.State} {before after p event}
    {key : DeliveryKey} {task author : Nat}
    (step : NativeFinalization.Step s before p event t after)
    (member : s.isImplementer key task author) : t.isImplementer key task author := by
  cases step <;> try exact member
  case implementation added newTask newAuthor unsealed fresh =>
    by_cases same : (⟨key, task⟩ : TaskKey) = ⟨added, newTask⟩
    · simp [NativeFinalization.State.isImplementer, NativeFinalization.State.addImplementer, put, same] at member ⊢
      exact Or.inr member
    · simpa [NativeFinalization.State.isImplementer, NativeFinalization.State.addImplementer, put, same] using member

private theorem finalizationEdge {s t : RuleRunner.State} {p label}
    (step : RuleRunner.Step Original s p label t) :
    (∃ e fleet, NativeFinalization.Step s.native.finalization s.fleet p e t.native.finalization fleet) ∨
      t.native.finalization = s.native.finalization := by
  cases step <;> try exact Or.inr rfl
  case ingress => cases ‹RuleRunner.Ingress› <;> exact Or.inr rfl
  case gap =>
    cases ‹GapControls.Event› <;> cases configured : (‹RuleRunner.State›).native.limits <;>
      simp [RuleRunner.NativeState.captureGap, RuleRunner.NativeState.captureFleet,
        RuleRunner.NativeState.afterFleet, configured]
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> try exact Or.inr rfl
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    exact Or.inr rfl
  case releaseEndInput =>
    exact Or.inr (by unfold RuleRunner.NativeState.recordReleaseEnd; split <;> rfl)
  case trainInput =>
    rcases (show NativeFinalization.Intake _ _ _ _ _ _ from by assumption).effectOrUnchanged with actual | same
    · exact Or.inl ⟨_, _, actual⟩
    · exact Or.inr same.1
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact Or.inr rfl
    exact Or.inl ⟨_, _, by assumption⟩
  case finalization => exact Or.inl ⟨_, _, by assumption⟩
  case creditWrongDelivery =>
    obtain ⟨_, _, committed, _, record, _⟩ :=
      (show NativeDuties.Step _ _ _ _ _ _ _ _ from by assumption).finalizationExactly
    exact Or.inl ⟨_, committed, record⟩

private theorem originalFinalizationEdge (r : Runner Original) (n : Nat) :
    (∃ e f, NativeFinalization.Step (r.state n).native.finalization (r.state n).fleet
      (r.owner n) e (r.state (n + 1)).native.finalization f) ∨
    (r.state (n + 1)).native.finalization = (r.state n).native.finalization := by
  have valid := r.valid n
  cases tag : r.senderEvent n with
  | none =>
    rw [tag] at valid
    have original : r.policy n = Original := by simp [Runner.policy]
    have step : RuleRunner.Step (r.policy n) (r.state n) (r.owner n) (r.event n) (r.state (n + 1)) := valid.1
    rw [original] at step
    exact finalizationEdge step
  | some action =>
    rw [tag] at valid
    exact Or.inr (congrArg (fun s : RuleRunner.State => s.native.finalization) valid.2.1.1)

private theorem implementerStaysUntil (r : Runner Original) {key task author n m} (bound : n ≤ m)
    (member : (r.state n).native.finalization.isImplementer key task author) :
    (r.state m).native.finalization.isImplementer key task author := by
  induction m with
  | zero => simpa [Nat.eq_zero_of_le_zero bound] using member
  | succ k ih =>
    by_cases prior : n ≤ k
    · rcases originalFinalizationEdge r k with ⟨_, _, step⟩ | same
      · exact implementerStays step (ih prior)
      · simpa only [same] using ih prior
    · have same : n = k + 1 := by omega
      simpa only [same] using member

private theorem sealedImplementers (r : Runner Original) {key check n m} (bound : n ≤ m)
    (approved : (r.state n).native.finalization.approvals key = some check) (task : Nat) :
    (r.state m).native.finalization.approvals key = some check ∧
      (r.state m).native.finalization.implementers ⟨key, task⟩ =
        (r.state n).native.finalization.implementers ⟨key, task⟩ := by
  induction m with
  | zero =>
    have same := Nat.eq_zero_of_le_zero bound
    subst n
    exact ⟨approved, rfl⟩
  | succ k ih =>
    by_cases prior : n ≤ k
    · obtain ⟨standing, fixed⟩ := ih prior
      rcases originalFinalizationEdge r k with ⟨_, _, step⟩ | same
      · exact ⟨step.approvalPreserved key check standing,
          (step.approvedImplementersFixed key check standing task).trans fixed⟩
      · simpa only [same] using And.intro standing fixed
    · have same : n = k + 1 := by omega
      subst n
      exact ⟨approved, rfl⟩

theorem originalIndependentPass (r : Runner Original) (input : InputTrace) : IndependentPass (project r input) := by
  intro n issue pr rev approved
  let key : DeliveryKey := ⟨issue, pr, rev⟩
  change ∃ check, r.event n = .finalization (.approve key check) ∧
    NativeFinalization.ApprovalAt (r.state n).native.finalization (r.state (n + 1)).native.finalization key check at approved
  obtain ⟨check, label, receipt⟩ := approved
  have original : r.policy n = Original := by simp [Runner.policy]
  have step := (r.nativeStepAt n _ label (by intro a impossible; cases impossible)).finalizationEffect
  rw [original] at step
  have native : NativeFinalization.Step (r.state n).native.finalization (r.state n).fleet (r.owner n)
      (.approve key check) (r.state (n + 1)).native.finalization (r.state (n + 1)).fleet := step
  obtain ⟨⟨task, author, membership⟩, independent⟩ := native.approvedEvidenceAt receipt
  refine ⟨⟨task, author, n + 1, membership⟩, ?_⟩
  rintro task ⟨author, m, member⟩
  have atApproval (who : Nat) (j : Nat) (prior : (r.state j).native.finalization.isImplementer key task who) :
      (r.state (n + 1)).native.finalization.isImplementer key task who := by
    by_cases before : j ≤ n + 1
    · exact implementerStaysUntil r before prior
    · have fixed := (sealedImplementers r (by omega : n + 1 ≤ j) receipt.2 task).2
      simpa only [NativeFinalization.State.isImplementer, fixed] using prior
  obtain ⟨verifier, standing, notAuthor⟩ := independent task ⟨author, atApproval author m member⟩
  exact ⟨verifier, standing, fun ⟨j, later⟩ => notAuthor (atApproval verifier j later)⟩

#print axioms originalIndependentPass

end Engine.V7.Contracts.Proofs.R12a
