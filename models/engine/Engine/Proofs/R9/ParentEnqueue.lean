import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private abbrev enqueueLabel (key : ParentDutyKey) : TimedFleet.Event := .base (.engine (.enqueue key))

private def enqueuePayload (s : RuleRunner.State) (limits : Limits) (key : ParentDutyKey) : ParentDuty :=
  ⟨s.fleet.now, s.fleet.now + limits.replace key.parent.issue⟩

private def enqueuedFleet (s : RuleRunner.State) (limits : Limits) (key : ParentDutyKey) : Fleet.State :=
  { (fleet s) with engine := { (fleet s).engine with
      pending := put (fleet s).engine.pending key (some (enqueuePayload s limits key)) } }

private theorem coreEnqueue (s : RuleRunner.State) (limits : Limits) (key : ParentDutyKey)
    (due : NativeTiming.parentDue limits s.fleet key) (unwritten : (fleet s).engine.pending key = none) :
    V7.Step (fleet s).engine .daemon (.enqueue key) (enqueuedFleet s limits key).engine := by
  obtain ⟨current, _, episode, source⟩ := due
  cases cause : key.cause with
  | childOverdue =>
    rw [cause] at source
    obtain ⟨entered, waiting, expired⟩ := source
    have absent : key.child.issue ∉ (world s).daemon.slots := by
      obtain ⟨_, _, _, _, _, _, _, _, unadmitted, _⟩ := current
      exact unadmitted cause
    exact .overdueChild _ key entered _ (limits.admission key.child.issue) _
      cause current waiting absent expired episode unwritten
  | childArchitectFailed =>
    rw [cause] at source
    obtain ⟨retry, found, _, exhausted⟩ := source
    exact .reportRepeatedFailure _ key _ (limits.failure key.child.issue) _ retry cause current found exhausted unwritten

/-- At a quiet sample with an attached mode agreement and an available
replay route, the actual daemon enqueue writes the sampled onset and the
configured deadline on the exact due parent/child episode. -/
theorem dueParentEnqueueEnabled (s : RuleRunner.State) (limits : Limits) (key : ParentDutyKey)
    (configured : s.native.limits = some limits) (due : NativeTiming.parentDue limits s.fleet key)
    (unwritten : (fleet s).engine.pending key = none) (quiet : s.native.pendingInput = none)
    (mode : s.keepsMode s.fleet)
    (replay : ∀ cursor, s.gap = some cursor → (cursor.withFleet s.fleet).connected = true) :
    ∃ e t, timedEvent e = some (enqueueLabel key) ∧ RuleRunner.Step Original s .daemon e t ∧
      RuleRunner.NativeUrgency.permits Original s e ∧
      (fleet t).engine.pending key = some ⟨s.fleet.now, s.fleet.now + limits.replace key.parent.issue⟩ := by
  let f := enqueuedFleet s limits key
  let t := s.fleet.afterBase (.engine (.enqueue key)) f
  have payload : t.fleet.engine.pending key = some (enqueuePayload s limits key) := by
    rw [TimedFleet.afterBaseFleet]
    simp [f, enqueuedFleet, put]
  have normal : Original.allowsNormal s.native := by simp [RuleRunner.Rules.allowsNormal, quiet]
  have native : Original.permitsNativeFleet s (enqueueLabel key) t := by
    unfold RuleRunner.Rules.permitsNativeFleet
    rw [configured]
    refine ⟨normal, fun entry _ found => ?_⟩
    have same := Option.some.inj (payload.symm.trans found)
    subst entry
    exact ⟨due, rfl, rfl⟩
  have drain : Original.permitsDrainFleet s (enqueueLabel key) t := by
    unfold RuleRunner.Rules.permitsDrainFleet
    rw [configured]
    refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ queued
      cases kind <;> cases queued
    · rintro _ ⟨kind, _⟩ committed
      cases kind <;> cases committed
  have raw : TimedFleet.Step s.fleet .daemon (enqueueLabel key) t :=
    .base _ _ _ f (.engine _ _ _ _ (coreEnqueue s limits key due unwritten) trivial trivial) trivial trivial
  have modeAt : s.keepsMode t := mode
  cases gap : s.gap with
  | none =>
    exact ⟨.fleet _, _, rfl, .fleet s (.native raw) (RuleRunner.State.keepsModeAtOfKeepsMode modeAt) gap
      trivial (Or.inl rfl) native drain, Or.inr (Or.inl normal), payload⟩
  | some cursor =>
    have routed : GapControls.Step .original (cursor.withFleet s.fleet) .daemon (.fleet (enqueueLabel key))
        ((cursor.withFleet s.fleet).afterFleet .daemon t) :=
      .native _ raw (Or.inr (replay cursor gap)) (Or.inl trivial)
    have nativeGap : Original.permitsNativeGap s (.fleet (enqueueLabel key)) t := by
      unfold RuleRunner.Rules.permitsNativeGap
      rw [configured]
      exact native
    have drainGap : Original.permitsDrainGap s (.fleet (enqueueLabel key)) t := by
      unfold RuleRunner.Rules.permitsDrainGap
      rw [configured]
      exact drain
    exact ⟨.gap (.fleet _), _, rfl, .gap s gap routed (RuleRunner.State.keepsModeAtOfKeepsMode modeAt)
      (Or.inl rfl) nativeGap drainGap, Or.inr (Or.inl normal), payload⟩

#print axioms dueParentEnqueueEnabled

end Engine.V7.Contracts.Proofs.R9
