import Engine.Contracts

namespace Engine.V7.Contracts.Ownership

open Engine.V6 TimedFleet NativeFinalization

/-- Lift the only three runner routes that can update the train records. The
fleet state in a duties commit also includes its separately owned obligation. -/
private theorem nativeFinalizationFrame {rules : Rules} {s t : RuleRunner.State} {p e}
    (edge : RuleRunner.Step rules s p e t) :
    t.native.finalization = s.native.finalization ∨
    ∃ event f, NativeFinalization.Step s.native.finalization s.fleet p event t.native.finalization f := by
  cases edge <;> try exact Or.inl rfl
  case gap =>
    rename_i label _ _ _ _ _ _ _ _
    cases configured : s.native.limits <;> cases label <;>
      simp [RuleRunner.NativeState.captureGap, RuleRunner.NativeState.captureFleet,
        RuleRunner.NativeState.afterFleet, configured]
  case ingress => cases ‹RuleRunner.Ingress› <;> exact Or.inl rfl
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _›
    case deliver delivery => exact Or.inl delivery.deliveryExactly.2.1
    all_goals exact Or.inl rfl
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with actual | ⟨same, _⟩
    · exact Or.inr ⟨_, _, actual⟩
    · exact Or.inl same
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact Or.inl rfl
    exact Or.inr ⟨_, _, by assumption⟩
  case finalization => exact Or.inr ⟨_, _, by assumption⟩

private theorem finalizationFrame (r : Runner Original) (n : Nat) :
    (r.state (n+1)).native.finalization = (r.state n).native.finalization ∨
    ∃ e f, NativeFinalization.Step (r.state n).native.finalization (r.state n).fleet (r.owner n) e
      (r.state (n+1)).native.finalization f := by
  cases tag : r.senderEvent n with
  | some action =>
    have same := ((r.senderMoveAt n action).mp tag).2.1
    exact Or.inl (congrArg (fun x : RuleRunner.State => x.native.finalization) same)
  | none =>
    have move := r.valid n
    rw [tag] at move
    exact nativeFinalizationFrame move.1

private theorem neverLosesImplementer {s t : NativeFinalization.State} {f next p e}
    (step : NativeFinalization.Step s f p e t next) (key : DeliveryKey) (task who : Nat)
    (known : s.isImplementer key task who) : t.isImplementer key task who := by
  cases step <;> try exact known
  case implementation actual other author unsealed fresh =>
    by_cases same : (⟨key, task⟩ : TaskKey) = ⟨actual, other⟩
    · change who ∈ (put s.implementers ⟨actual, other⟩
          (some (author :: (s.implementers ⟨actual, other⟩).getD [])) ⟨key, task⟩).getD []
      rw [put, ite_eq_left same]
      have membership : who ∈ (s.implementers ⟨key, task⟩).getD [] := known
      rw [same] at membership
      exact List.mem_cons_of_mem _ membership
    · simpa [NativeFinalization.State.isImplementer, NativeFinalization.State.addImplementer, put, same] using known

private theorem implementerMonotone (r : Runner Original) (key : DeliveryKey) (task who n m : Nat)
    (order : n ≤ m) (known : (r.state n).native.finalization.isImplementer key task who) :
    (r.state m).native.finalization.isImplementer key task who := by
  induction m with
  | zero =>
    have same : n = 0 := by omega
    simpa [same] using known
  | succ k ih =>
    by_cases earlier : n ≤ k
    · rcases finalizationFrame r k with same | ⟨_, _, move⟩
      · rw [same]; exact ih earlier
      · exact neverLosesImplementer move key task who (ih earlier)
    · have same : n = k+1 := by omega
      simpa [same] using known

private theorem sealedFromApproval (r : Runner Original) (key : DeliveryKey) (check n m : Nat)
    (order : n ≤ m) (sealed : (r.state n).native.finalization.approvals key = some check) :
    (r.state m).native.finalization.approvals key = some check ∧
    ∀ task, (r.state m).native.finalization.implementers ⟨key, task⟩ =
      (r.state n).native.finalization.implementers ⟨key, task⟩ := by
  induction m with
  | zero =>
    have same : n = 0 := by omega
    subst n
    exact ⟨sealed, fun _ => rfl⟩
  | succ k ih =>
    by_cases earlier : n ≤ k
    · have prior := ih earlier
      rcases finalizationFrame r k with same | ⟨_, _, move⟩
      · rw [same]; exact prior
      · exact ⟨move.approvalPreserved key check prior.1,
          fun task => (move.approvedImplementersFixed key check prior.1 task).trans (prior.2 task)⟩
    · have same : n = k+1 := by omega
      subst n
      exact ⟨sealed, fun _ => rfl⟩

theorem implementerAtApproval (r : Runner Original) (key : DeliveryKey) (check n task who : Nat)
    (sealed : (r.state (n+1)).native.finalization.approvals key = some check) :
    (∃ m, (r.state m).native.finalization.isImplementer key task who) ↔
      (r.state (n+1)).native.finalization.isImplementer key task who := by
  constructor
  · rintro ⟨m, known⟩
    by_cases order : m ≤ n+1
    · exact implementerMonotone r key task who m (n+1) order known
    · have fixed := (sealedFromApproval r key check (n+1) m (by omega) sealed).2 task
      unfold NativeFinalization.State.isImplementer at known ⊢
      rw [fixed] at known
      exact known
  · exact fun known => ⟨n+1, known⟩

theorem independentPass (r : Runner Original) (input : InputTrace) : IndependentPass (project r input) := by
  intro n issue pr rev approved
  let key : DeliveryKey := ⟨issue, pr, rev⟩
  obtain ⟨check, _, move⟩ := (projectedTrainApproval r input n key).mp approved
  have approval := (move.approvalAt_iff key check).mpr rfl
  have sealed : (r.state (n+1)).native.finalization.approvals key = some check := approval.2
  have evidence := move.approvedEvidenceAt approval
  obtain ⟨⟨task, who, implements⟩, separate⟩ := evidence
  refine ⟨⟨task, who, n+1, implements⟩, ?_⟩
  rintro other ⟨author, atSomeTime⟩
  obtain ⟨verifier, passes, independent⟩ := separate other
    ⟨author, (implementerAtApproval r key check n other author sealed).mp atSomeTime⟩
  exact ⟨verifier, passes, fun wasAuthor => independent
    ((implementerAtApproval r key check n other verifier sealed).mp wasAuthor)⟩

#print axioms implementerAtApproval
#print axioms independentPass

end Engine.V7.Contracts.Ownership
