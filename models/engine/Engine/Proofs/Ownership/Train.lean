import Engine.Contracts
import Engine.Proofs.Ownership.FiniteRows

namespace Engine.V7.Contracts.Ownership

open Engine.V6 TimedFleet NativeFinalization

private def trainLabel : RuleRunner.Event → Option NativeFinalization.Event
  | .trainInput e | .finalization e => some e
  | .duties e => e.finalizationEvent
  | _ => none

/-- Lift the only three runner routes that can update the train records. The
fleet state in a duties commit also includes its separately owned obligation. -/
private theorem nativeFinalizationFrame {s t : RuleRunner.State} {p e}
    (edge : RuleRunner.Step Original s p e t) :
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
  case creditWrongDelivery => expose_names; simp [RuleRunner.Rules.creditsWrongDelivery] at fault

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
    exact nativeFinalizationFrame (by simpa only [Runner.policy, ite_self] using move.1)

private theorem policyOriginal (r : Runner Original) (n : Nat) : r.policy n = Original := by
  simp [Runner.policy]

private theorem originalNoSelfPass (r : Runner Original) (n : Nat) :
    decide ((r.policy n).fleet = .acceptsSelfPass) = false := by
  rw [policyOriginal]
  decide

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
  obtain ⟨check, _, observed⟩ := (projectedTrainApproval r input n key).mp approved
  have move : NativeFinalization.Step (r.state n).native.finalization (r.state n).fleet (r.owner n)
      (.approve key check) (r.state (n+1)).native.finalization (r.state (n+1)).fleet := by
    simpa only [originalNoSelfPass] using observed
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
  all_goals simp [NativeDuties.Event.finalizationEvent] at label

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
  all_goals
    simp [NativeDuties.Event.finalizationEvent] at label
    obtain ⟨rfl, rfl⟩ := label
    exact ⟨_, rfl⟩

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

private theorem publishHasLabel {s t : RuleRunner.State} {rules : Rules} {p e}
    (step : RuleRunner.Step rules s p e t) {key result}
    (label : trainLabel e = some (.publish key result)) : e = .finalization (.publish key result) := by
  cases step <;> simp [trainLabel] at label
  case trainInput =>
    subst_vars
    cases ‹NativeFinalization.Intake _ _ _ _ _ _› <;> contradiction
  case duties =>
    cases ‹NativeDuties.Event› <;> simp [NativeDuties.Event.finalizationEvent] at label
  case finalization => rw [label]
  all_goals simp [NativeDuties.Event.finalizationEvent] at label

private theorem publishedPreserved {s t : NativeFinalization.State} {f next p e}
    (step : NativeFinalization.Step s f p e t next) (key : DeliveryKey) (result : NativeFinalization.Result)
    (known : s.published key = some result) : t.published key = some result := by
  cases step <;> try exact known
  case publish other _ _ fresh =>
    have unequal : key ≠ other := by
      intro eq
      subst other
      rw [fresh] at known
      cases known
    simpa only [put, ite_eq_right unequal] using known

private theorem publicationHistory (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (n : Nat) (key : DeliveryKey) (result : NativeFinalization.Result)
    (known : (r.state n).native.finalization.published key = some result) :
    ∃ p < n, (project r input).finalizedPublished p key.issue key.pr key.revision (TrainResult.ofNative result) ∧
      ∃ m < p, (project r input).finalizedRecorded m key.issue key.pr key.revision (TrainResult.ofNative result) := by
  have writes : ∀ k value, (r.state k).native.finalization.published key = some value →
      (r.state (k+1)).native.finalization.published key = some value := by
    intro k value had
    rcases finalizationFrame r k with same | ⟨_, _, _, edge⟩
    · rw [same]; exact had
    · exact publishedPreserved edge key value had
  have initial : (r.state 0).native.finalization.published key = none := by rw [boot.2.2.2.2.2]
  obtain ⟨p, earlier, absent, present⟩ :=
    firstStored (fun i => (r.state i).native.finalization.published key) initial writes n result known
  change (r.state p).native.finalization.published key = none at absent
  change (r.state (p+1)).native.finalization.published key = some result at present
  rcases finalizationFrame r p with same | ⟨e, _, label, edge⟩
  · rw [same, absent] at present
    cases present
  · have entered : PublishedAt (r.state p).native.finalization (r.state (p+1)).native.finalization key result :=
      ⟨absent, present⟩
    have correct := (edge.publishedAt_iff key result).mp entered
    subst e
    have step := r.nativeStepAt p _ rfl (by intro action eq; rw [eq] at label; cases label)
    have event := publishHasLabel step label
    have actual : NativeFinalization.Step (r.state p).native.finalization (r.state p).fleet (r.owner p)
        (.publish key result) (r.state (p+1)).native.finalization (r.state (p+1)).fleet := by
      simpa only [originalNoSelfPass] using (r.nativeStepAt p _ event (by intro action eq; cases eq)).finalizationEffect
    have round : (TrainResult.ofNative result).native = result := by cases result <;> rfl
    obtain ⟨m, before, recorded, _⟩ := finalizationHistory r input boot p key result actual.publishEffects.2.1
    refine ⟨p, earlier, (projectedFinalizationPublication r input p key _).mpr ?_, m, before, recorded⟩
    rw [round]
    exact ⟨event, by rw [originalNoSelfPass]; exact actual⟩

private theorem observedOutcome (r : Runner Original) (input : InputTrace) (n : Nat) (key : DeliveryKey)
    (result : TrainResult)
    (observed : (project r input).trainOutcome n key.issue key.pr key.revision = some result) :
    OutcomeAt (r.state n).native.finalization (r.state (n+1)).native.finalization key result.native := by
  cases key with
  | mk issue pr rev =>
    cases label : r.event n <;> simp [project, label] at observed
    case trainInput event =>
      cases event <;> simp at observed
      obtain ⟨⟨same, absent⟩, value, found, rfl⟩ := observed
      cases same
      cases value <;> exact ⟨absent, found⟩

private theorem forwardRow {α : Type} (read : Nat → Option α)
    (stable : ∀ n v, read n = some v → read (n+1) = some v)
    (lo hi : Nat) (order : lo ≤ hi) (v : α) (found : read lo = some v) : read hi = some v := by
  induction hi with
  | zero =>
    have eq : lo = 0 := by omega
    simpa [eq] using found
  | succ k ih =>
    by_cases earlier : lo ≤ k
    · exact stable k v (ih earlier)
    · have eq : lo = k+1 := by omega
      simpa [eq] using found

private theorem outcomeStable (r : Runner Original) (key : DeliveryKey) (n : Nat)
    (result : NativeFinalization.Result) (known : (r.state n).native.finalization.outcomes key = some result) :
    (r.state (n+1)).native.finalization.outcomes key = some result := by
  rcases finalizationFrame r n with same | ⟨_, _, _, edge⟩
  · rw [same]; exact known
  · exact edge.outcomePreserved known

private theorem recordStable (r : Runner Original) (key : DeliveryKey) (n : Nat)
    (result : NativeFinalization.Result) (known : (r.state n).native.finalization.recorded key = some result) :
    (r.state (n+1)).native.finalization.recorded key = some result := by
  rcases finalizationFrame r n with same | ⟨_, _, _, edge⟩
  · rw [same]; exact known
  · exact edge.recordedPreserved known

private theorem uniqueWrite {α : Type} (read : Nat → Option α)
    (stable : ∀ n v, read n = some v → read (n+1) = some v) {i j x y}
    (left : read i = none ∧ read (i+1) = some x) (right : read j = none ∧ read (j+1) = some y) :
    i = j ∧ x = y := by
  have equal : i = j := by
    apply Classical.byContradiction
    intro different
    rcases Nat.lt_or_gt_of_ne different with first | second
    · have remains := forwardRow read stable (i+1) j (by omega) x left.2
      rw [right.1] at remains
      cases remains
    · have remains := forwardRow read stable (j+1) i (by omega) y right.2
      rw [left.1] at remains
      cases remains
  subst j
  exact ⟨rfl, Option.some.inj (left.2.symm.trans right.2)⟩

private theorem recordObserved (r : Runner Original) (input : InputTrace) (n : Nat)
    (key : DeliveryKey) (result : TrainResult)
    (seen : (project r input).finalizedRecorded n key.issue key.pr key.revision result) :
    RecordedAt (r.state n).native.finalization (r.state (n+1)).native.finalization key result.native := by
  obtain ⟨_, _, _, effect⟩ := (projectedFinalizationRecord r input n key result).mp seen
  exact (effect.recordedAt_iff _ _).mpr rfl

private theorem recordAtMode (s : RuleRunner.State) (key : DeliveryKey) (x : Issue)
    (result : NativeFinalization.Result) (found : NativeFinalization.issueAt s.fleet key.issue = some x)
    (tracks : s.keepsMode s.fleet) :
    s.keepsMode (NativeFinalization.recordFleet s.native.finalization s.fleet key x result) := by
  unfold NativeFinalization.recordFleet
  split <;> try exact tracks
  intro i attached
  obtain ⟨row, known, epoch, mode⟩ := tracks i attached
  let replacement : Issue := { x with closeBasis := { x.closeBasis with
    deliveryResults := put x.closeBasis.deliveryResults key.pr result.delivery } }
  by_cases same : i = key.issue
  · subst i
    have equal := Option.some.inj (known.symm.trans found)
    subst row
    refine ⟨replacement, ?_, epoch, mode⟩
    change put (world s).dispatch.issues key.issue (some replacement) key.issue = some replacement
    simp [put]
  · refine ⟨row, ?_, epoch, mode⟩
    change put (world s).dispatch.issues key.issue (some replacement) i = some row
    simpa only [put, ite_eq_right same] using known

private theorem recordEnabled (s : RuleRunner.State) (key : DeliveryKey) (result : NativeFinalization.Result)
    (fresh : ∃ id, NativeDuties.FreshOwed s.native.duties s.fleet id)
    (row : ∃ x, NativeFinalization.issueAt s.fleet key.issue = some x)
    (outcome : s.native.finalization.outcomes key = some result)
    (unrecorded : s.native.finalization.recorded key = none) (tracks : s.keepsMode s.fleet) :
    ∃ id next, RuleRunner.Step Original s .dispatch (.duties (.finalized key result id)) next := by
  obtain ⟨id, unused⟩ := fresh
  obtain ⟨x, found⟩ := row
  exact ⟨id, _, .duties s trivial
    (.finalized _ _ _ key result id x _ _ found (.record _ _ key result x found outcome unrecorded) unused)
    (recordAtMode s key x result found tracks)⟩

private theorem logicalModeSince (r : Runner Original) (lo hi : Nat) (order : lo ≤ hi)
    (known : (r.state lo).keepsMode (timed (r.state lo))) :
    (r.state hi).keepsMode (timed (r.state hi)) := by
  induction hi with
  | zero =>
    have eq : lo = 0 := by omega
    simpa [eq] using known
  | succ k ih =>
    by_cases earlier : lo ≤ k
    · cases tag : r.senderEvent k with
      | some action => rw [((r.senderMoveAt k action).mp tag).2.1]; exact ih earlier
      | none =>
        have edge := r.valid k
        rw [tag] at edge
        have move : RuleRunner.Step (r.policy k) (r.state k) (r.owner k) (r.event k) (r.state (k+1)) := edge.1
        exact move.preservesModeAttachment.2 (ih earlier)
    · have eq : lo = k+1 := by omega
      simpa [eq] using known

private def QuietAfter (r : Runner Original) (n : Nat) : Prop :=
  ∀ k ≥ n, ∃ m ≥ k, (r.state m).native.pendingInput = none

private theorem quietUrgent (r : Runner Original) (m : Nat) (e : RuleRunner.Event)
    (free : (r.state m).native.pendingInput = none) :
    RuleRunner.NativeUrgency.permits (r.policy m) (r.state m) e := by
  rw [Runner.policy, ite_self]
  exact Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, free]))

private theorem trainResultRoundTrip (result : NativeFinalization.Result) :
    (TrainResult.ofNative result).native = result := by cases result <;> rfl

private theorem eventuallyRecord (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (service : DispatchService r) (n : Nat) (key : DeliveryKey) (result : TrainResult)
    (outcome : OutcomeAt (r.state n).native.finalization (r.state (n+1)).native.finalization key result.native)
    (quiet : QuietAfter r (n+1))
    (issue : ∀ m ≥ n+1, ∃ x, NativeFinalization.issueAt (timed (r.state m)) key.issue = some x)
    (tracks : ∀ m ≥ n+1, (r.state m).keepsMode (timed (r.state m))) :
    ∃ m > n, (project r input).finalizedRecorded m key.issue key.pr key.revision result := by
  classical
  let cells := fun m => (r.state m).native.finalization.outcomes key
  have stable := outcomeStable r key
  have once : ∀ k other,
      (project r input).trainOutcome k key.issue key.pr key.revision = some (TrainResult.ofNative other) →
        n = k ∧ result.native = other := by
    intro k other seen
    have entry := observedOutcome r input k key (TrainResult.ofNative other) seen
    rw [trainResultRoundTrip other] at entry
    exact uniqueWrite cells stable outcome entry
  have eventually : ∃ m ≥ n+1, (r.state m).native.finalization.recorded key = some result.native := by
    apply Classical.byContradiction
    intro never
    have absent (m : Nat) (atLeast : n+1 ≤ m) : (r.state m).native.finalization.recorded key = none := by
      cases wrote : (r.state m).native.finalization.recorded key with
      | none => rfl
      | some different =>
        obtain ⟨_, _, _, k, _, seen⟩ := finalizationHistory r input boot m key different wrote
        have equal := (once k different seen).2
        exact (never ⟨m, atLeast, wrote.trans (congrArg some equal.symm)⟩).elim
    obtain ⟨_, _, _, _, recordHandler, _, _⟩ := service
    obtain ⟨m, bound, _, owed, taken⟩ := recordHandler key result.native (n+1) (by
      intro k lower
      obtain ⟨m, after, free⟩ := quiet k lower
      have atLeast := Nat.le_trans lower after
      have durable := forwardRow cells stable (n+1) m atLeast result.native outcome.2
      obtain ⟨id, t, enabled⟩ := recordEnabled (r.state m) key result.native (freshOwedAt r boot m)
        (issue m atLeast) durable (absent m atLeast) (tracks m atLeast)
      have policy : r.policy m = Original := by simp [Runner.policy]
      refine ⟨m, after, _, t, ⟨id, rfl⟩, ?_, quietUrgent r m _ free⟩
      rw [policy]
      exact enabled)
    have step := r.nativeStepAt m _ taken (by intro a bad; cases bad)
    rw [policyOriginal] at step
    have actual := step.dutyEffect
    obtain ⟨_, _, _, _, move, _⟩ := actual.finalizationExactly
    have written := (move.recordedAt_iff _ _).mpr rfl
    exact never ⟨m+1, by omega, written.2⟩
  obtain ⟨m, _, found⟩ := eventually
  obtain ⟨committed, _, observed, k, first, seen⟩ := finalizationHistory r input boot m key result.native found
  have kt := (once k result.native seen).1
  have eq : TrainResult.ofNative result.native = result := by cases result <;> rfl
  rw [eq] at observed
  exact ⟨committed, by omega, observed⟩

private theorem eventuallyPublish (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (service : DispatchService r) (n : Nat) (key : DeliveryKey) (result : TrainResult)
    (recorded : (project r input).finalizedRecorded n key.issue key.pr key.revision result)
    (quiet : QuietAfter r (n+1))
    (tracks : ∀ m ≥ n+1, (r.state m).keepsMode (timed (r.state m))) :
    ∃ m > n, (project r input).finalizedPublished m key.issue key.pr key.revision result := by
  classical
  let cells := fun m => (r.state m).native.finalization.recorded key
  have stable := recordStable r key
  have entry := recordObserved r input n key result recorded
  have once : ∀ k other,
      (project r input).finalizedRecorded k key.issue key.pr key.revision (TrainResult.ofNative other) →
        n = k ∧ result.native = other := by
    intro k other seen
    have later := recordObserved r input k key (TrainResult.ofNative other) seen
    rw [trainResultRoundTrip other] at later
    exact uniqueWrite cells stable entry later
  have eventually : ∃ m ≥ n+1, (r.state m).native.finalization.published key = some result.native := by
    apply Classical.byContradiction
    intro never
    have absent (m : Nat) (atLeast : n+1 ≤ m) : (r.state m).native.finalization.published key = none := by
      cases wrote : (r.state m).native.finalization.published key with
      | none => rfl
      | some different =>
        obtain ⟨_, _, _, k, _, seen⟩ := publicationHistory r input boot m key different wrote
        have equal := (once k different seen).2
        exact (never ⟨m, atLeast, wrote.trans (congrArg some equal.symm)⟩).elim
    obtain ⟨_, _, _, _, _, publishHandler, _⟩ := service
    obtain ⟨m, bound, _, taken⟩ := publishHandler key result.native (n+1) (by
      intro k lower
      obtain ⟨m, after, free⟩ := quiet k lower
      have atLeast := Nat.le_trans lower after
      have durable := forwardRow cells stable (n+1) m atLeast result.native entry.2
      obtain ⟨next, publish⟩ := NativeFinalization.Step.publishEnabled (r.state m).native.finalization
        (r.state m).fleet key result.native durable (absent m atLeast)
      let updated : RuleRunner.State := { r.state m with
        native := { (r.state m).native with finalization := next } }
      have act : RuleRunner.Step Original (r.state m) .dispatch (.finalization (.publish key result.native)) updated :=
        .finalization _ trivial (by
          rw [show decide (Original.fleet = Audit.Variant.acceptsSelfPass) = false by decide]
          exact publish) (tracks m atLeast)
      refine ⟨m, after, .finalization (.publish key result.native), updated, rfl, ?_, quietUrgent r m _ free⟩
      rw [policyOriginal]
      exact act)
    have actual := (r.nativeStepAt m _ taken (by intro a bad; cases bad)).finalizationEffect
    have wrote := (actual.publishedAt_iff _ _).mpr rfl
    exact never ⟨m+1, by omega, wrote.2⟩
  obtain ⟨m, _, found⟩ := eventually
  obtain ⟨published, _, observed, k, first, seen⟩ :=
    publicationHistory r input boot m key result.native found
  have kt := (once k result.native seen).1
  have eq : TrainResult.ofNative result.native = result := by cases result <;> rfl
  rw [eq] at observed
  exact ⟨published, by omega, observed⟩

theorem trainProgress (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (service : DispatchService r) (quiet : ∀ k, ∃ m ≥ k, (r.state m).native.pendingInput = none)
    (issuePersists : ∀ k i x, (world (r.state k)).dispatch.issues i = some x →
      ∀ later ≥ k, ∃ row, (world (r.state later)).dispatch.issues i = some row)
    (available : TrainAvailable (project r input)) (n issue pr rev : Nat)
    (approved : (project r input).trainApproved n issue pr rev) :
    ∃ m ≥ n, ∃ result, (project r input).finalizedRecorded m issue pr rev result ∧
      (∃ k, n ≤ k ∧ k ≤ m ∧ (project r input).trainOutcome k issue pr rev = some result) ∧
      ∃ published ≥ m, (project r input).finalizedPublished published issue pr rev result := by
  let key : DeliveryKey := ⟨issue, pr, rev⟩
  obtain ⟨check, approvedLabel, observed⟩ := (projectedTrainApproval r input n key).mp approved
  have approval : NativeFinalization.Step (r.state n).native.finalization (r.state n).fleet (r.owner n)
      (.approve key check) (r.state (n+1)).native.finalization (r.state (n+1)).fleet := by
    simpa only [originalNoSelfPass] using observed
  obtain ⟨_, _, _, _, row, _, arrives, _, _⟩ := approval.approveEffects
  have attached : (r.state (n+1)).keepsMode (timed (r.state (n+1))) := by
    have after {s t : RuleRunner.State} {rules : Rules} {p event}
        (edge : RuleRunner.Step rules s p (.finalization event) t) : t.keepsMode t.fleet := by
      cases edge
      assumption
    exact after (r.nativeStepAt n _ approvedLabel (by intro a bad; cases bad))
  obtain ⟨k, later, result, outcome⟩ := available n issue pr rev approved
  obtain ⟨m, recordLater, recorded⟩ := eventuallyRecord r input boot service k key result
    (observedOutcome r input k key result outcome) (fun l _ => quiet l)
    (fun l bound => issuePersists (n+1) issue row arrives l (by omega))
    (fun l bound => logicalModeSince r (n+1) l (by omega) attached)
  obtain ⟨p, publishLater, published⟩ := eventuallyPublish r input boot service m key result recorded
    (fun l _ => quiet l) (fun l bound => logicalModeSince r (n+1) l (by omega) attached)
  exact ⟨m, by omega, result, recorded, ⟨k, later, by omega, outcome⟩, p, by omega, published⟩

#print axioms outcomeHistory
#print axioms finalizationHistory
#print axioms implementerAtApproval
#print axioms independentPass
#print axioms trainProgress

end Engine.V7.Contracts.Ownership
