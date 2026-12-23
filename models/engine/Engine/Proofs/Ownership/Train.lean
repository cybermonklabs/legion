import Engine.Contracts

namespace Engine.V7.Contracts.Ownership

open Engine.V6 TimedFleet NativeFinalization

private def trainLabel : RuleRunner.Event → Option NativeFinalization.Event
  | .trainInput e | .finalization e => some e
  | .duties e => e.finalizationEvent
  | _ => none

/-- Lift the only three runner routes that can update the train records. The
fleet state in a duties commit also includes its separately owned obligation. -/
private theorem nativeFinalizationFrame {rules : Rules} {s t : RuleRunner.State} {p e}
    (edge : RuleRunner.Step rules s p e t) :
    t.native.finalization = s.native.finalization ∨
    ∃ event f, trainLabel e = some event ∧
      NativeFinalization.Step s.native.finalization s.fleet p event t.native.finalization f := by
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
    · exact Or.inr ⟨_, _, rfl, actual⟩
    · exact Or.inl same
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact Or.inl rfl
    exact Or.inr ⟨_, _, rfl, by assumption⟩
  case finalization => exact Or.inr ⟨_, _, rfl, by assumption⟩
  case releaseEndInput =>
    unfold RuleRunner.NativeState.recordReleaseEnd
    split <;> exact Or.inl rfl

private theorem finalizationFrame (r : Runner Original) (n : Nat) :
    (r.state (n+1)).native.finalization = (r.state n).native.finalization ∨
    ∃ e f, trainLabel (r.event n) = some e ∧
      NativeFinalization.Step (r.state n).native.finalization (r.state n).fleet (r.owner n) e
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
    · rcases finalizationFrame r k with same | ⟨_, _, _, move⟩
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
      rcases finalizationFrame r k with same | ⟨_, _, _, move⟩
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

private theorem outcomeHasInput {s t : RuleRunner.State} {rules : Rules} {p e}
    (step : RuleRunner.Step rules s p e t) {key result}
    (label : trainLabel e = some (.outcome key result)) : e = .trainInput (.outcome key result) := by
  cases step <;> simp [trainLabel] at label
  case trainInput => rw [label]
  case duties =>
    cases ‹NativeDuties.Event› <;> simp [NativeDuties.Event.finalizationEvent] at label
  case finalization =>
    subst_vars
    contradiction

private theorem recordHasInput {s t : RuleRunner.State} {rules : Rules} {p e}
    (step : RuleRunner.Step rules s p e t) {key result}
    (label : trainLabel e = some (.record key result)) : ∃ owed, e = .duties (.finalized key result owed) := by
  cases step <;> simp [trainLabel] at label
  case trainInput =>
    subst_vars
    cases ‹NativeFinalization.Intake _ _ _ _ _ _› <;> contradiction
  case duties =>
    cases ‹NativeDuties.Event› <;> simp [NativeDuties.Event.finalizationEvent] at label
    obtain ⟨rfl, rfl⟩ := label
    exact ⟨_, rfl⟩
  case finalization =>
    subst_vars
    contradiction

private theorem firstStored {α : Type} (row : Nat → Option α)
    (initial : row 0 = none) (retained : ∀ k value, row k = some value → row (k+1) = some value)
    (n : Nat) (value : α) (found : row n = some value) :
    ∃ k < n, row k = none ∧ row (k+1) = some value := by
  induction n with
  | zero => rw [initial] at found; cases found
  | succ n ih =>
    cases before : row n with
    | none => exact ⟨n, Nat.lt_succ_self _, before, found⟩
    | some prior =>
      obtain rfl := Option.some.inj ((retained n prior before).symm.trans found)
      obtain ⟨k, earlier, missing, entered⟩ := ih before
      exact ⟨k, Nat.lt_succ_of_lt earlier, missing, entered⟩

theorem outcomeHistory (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (n : Nat) (key : DeliveryKey) (result : NativeFinalization.Result)
    (known : (r.state n).native.finalization.outcomes key = some result) :
    ∃ k < n, (project r input).trainOutcome k key.issue key.pr key.revision =
      some (TrainResult.ofNative result) := by
  have writes : ∀ k value, (r.state k).native.finalization.outcomes key = some value →
      (r.state (k+1)).native.finalization.outcomes key = some value := by
    intro k value had
    rcases finalizationFrame r k with same | ⟨_, _, _, edge⟩
    · rw [same]; exact had
    · exact edge.outcomePreserved had
  have initial : (r.state 0).native.finalization.outcomes key = none := by rw [boot.2.2.2.2.2]
  obtain ⟨k, earlier, absent, present⟩ :=
    firstStored (fun i => (r.state i).native.finalization.outcomes key) initial writes n result known
  change (r.state k).native.finalization.outcomes key = none at absent
  change (r.state (k+1)).native.finalization.outcomes key = some result at present
  rcases finalizationFrame r k with same | ⟨e, _, label, edge⟩
  · rw [same, absent] at present
    cases present
  · have effect : OutcomeAt (r.state k).native.finalization (r.state (k+1)).native.finalization key result :=
      ⟨absent, present⟩
    have correct := (edge.outcomeAt_iff key result).mp effect
    subst e
    have step := r.nativeStepAt k _ rfl (by intro action eq; rw [eq] at label; cases label)
    have taken := outcomeHasInput step label
    exact ⟨k, earlier, (projectedTrainOutcome r input k key result taken).mpr effect⟩

theorem finalizationHistory (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (n : Nat) (key : DeliveryKey) (result : NativeFinalization.Result)
    (known : (r.state n).native.finalization.recorded key = some result) :
    ∃ m < n, (project r input).finalizedRecorded m key.issue key.pr key.revision (TrainResult.ofNative result) ∧
      ∃ k < m, (project r input).trainOutcome k key.issue key.pr key.revision = some (TrainResult.ofNative result) := by
  have writes : ∀ k value, (r.state k).native.finalization.recorded key = some value →
      (r.state (k+1)).native.finalization.recorded key = some value := by
    intro k value had
    rcases finalizationFrame r k with same | ⟨_, _, _, edge⟩
    · rw [same]; exact had
    · exact edge.recordedPreserved had
  have initial : (r.state 0).native.finalization.recorded key = none := by rw [boot.2.2.2.2.2]
  obtain ⟨m, earlier, absent, present⟩ :=
    firstStored (fun i => (r.state i).native.finalization.recorded key) initial writes n result known
  change (r.state m).native.finalization.recorded key = none at absent
  change (r.state (m+1)).native.finalization.recorded key = some result at present
  rcases finalizationFrame r m with same | ⟨e, _, label, edge⟩
  · rw [same, absent] at present
    cases present
  · have effect : RecordedAt (r.state m).native.finalization (r.state (m+1)).native.finalization key result :=
      ⟨absent, present⟩
    have correct := (edge.recordedAt_iff key result).mp effect
    subst e
    have step := r.nativeStepAt m _ rfl (by intro action eq; rw [eq] at label; cases label)
    obtain ⟨owed, taken⟩ := recordHasInput step label
    have resultRoundTrip : (TrainResult.ofNative result).native = result := by cases result <;> rfl
    refine ⟨m, earlier, (projectedFinalizationRecord r input m key _).mpr ⟨owed, ?_, ?_⟩,
      outcomeHistory r input boot m key result edge.recordEffects.2.1⟩
    · rw [resultRoundTrip]; exact taken
    · rw [resultRoundTrip]
      exact ⟨_, edge.recordEffects.1 ▸ edge⟩

#print axioms outcomeHistory
#print axioms finalizationHistory
#print axioms implementerAtApproval
#print axioms independentPass

end Engine.V7.Contracts.Ownership
