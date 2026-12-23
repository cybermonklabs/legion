import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private abbrev wakeLabel (i : IssueId) : TimedFleet.Event := .base (.engine (.engine (.wakePersonWait i)))

/-- An answered wait has a genuine wake edge on the same ask and issue at
a quiet sample with a connected replay route, without a live architect. -/
theorem wakeEnabledAtRegisteredWait (s : RuleRunner.State) (key : EscalationKey) (ask : Nat)
    (wait : RegisteredWait s key ask) (answered : (world s).dispatch.personAnswers ask = some ())
    (held : (fleet s).hasAdmittedSlot key)
    (owns : RuleRunner.nativeDeciderOwns s.native.drain s.fleet key)
    (quiet : s.native.pendingInput = none) (mode : s.keepsMode s.fleet)
    (replay : ∀ cursor, s.gap = some cursor → (cursor.withFleet s.fleet).connected = true) :
    ∃ event after, timedEvent event = some (wakeLabel key.issue) ∧
      RuleRunner.Step Original s .daemon event after ∧ RuleRunner.NativeUrgency.permits Original s event ∧
      (world after).daemon.personWaits key.issue = none ∧ (fleet after).occupied = (fleet s).occupied ∧
      (fleet after).grantReplies = (fleet s).grantReplies := by
  obtain ⟨payload, stored, belongs, _, waiting, row, current, same, openIssue⟩ := wait
  let w := world s
  let worldAfter := { w with daemon := { w.daemon with
    personWaits := put w.daemon.personWaits key.issue none } }
  let f := { fleet s with engine := { (fleet s).engine with world := worldAfter } }
  let t := s.fleet.afterBase (.engine (.engine (.wakePersonWait key.issue))) f
  have raw : TimedFleet.Step s.fleet .daemon (wakeLabel key.issue) t :=
    .base _ _ _ f (.engine _ _ _ _ (.engine _ _ _ _ (.wakePersonWait _ key.issue ask waiting answered) rfl)
      trivial trivial) trivial ⟨ask, payload, row, waiting, answered, stored, current, belongs.trans same, openIssue⟩
  have normal : Original.allowsNormal s.native := by simp [RuleRunner.Rules.allowsNormal, quiet]
  have kept : s.keepsMode t := mode
  have native : Original.permitsNativeFleet s (wakeLabel key.issue) t := by
    unfold RuleRunner.Rules.permitsNativeFleet
    split
    · trivial
    · exact ⟨normal, ask, payload, waiting, stored, answered, congrArg EscalationKey.issue belongs,
        belongs.symm ▸ held, Or.inl (belongs.symm ▸ owns)⟩
  have drain : Original.permitsDrainFleet s (wakeLabel key.issue) t := by
    unfold RuleRunner.Rules.permitsDrainFleet
    split
    · trivial
    · refine ⟨fun i x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
      · rintro i ⟨kind, id⟩ effect observed
        cases kind <;> cases observed
      · rintro i ⟨kind, id⟩ observed
        cases kind <;> cases observed
  have effects : ∀ after : RuleRunner.State, after.fleet = t →
      (world after).daemon.personWaits key.issue = none ∧ (fleet after).occupied = (fleet s).occupied ∧
      (fleet after).grantReplies = (fleet s).grantReplies := by
    intro after sameFleet
    change after.fleet.fleet.engine.world.daemon.personWaits key.issue = none ∧
      after.fleet.fleet.occupied = _ ∧ after.fleet.fleet.grantReplies = _
    rw [sameFleet, TimedFleet.afterBaseFleet]
    simp [f, worldAfter, put]
  cases gap : s.gap with
  | none =>
    exact ⟨.fleet _, _, rfl, .fleet s (.native raw) (RuleRunner.State.keepsModeAtOfKeepsMode kept)
      gap trivial (Or.inl rfl) native drain, Or.inr (Or.inl normal), effects _ rfl⟩
  | some cursor =>
    have step : GapControls.Step .original (cursor.withFleet s.fleet) .daemon (.fleet (wakeLabel key.issue))
        ((cursor.withFleet s.fleet).afterFleet .daemon t) :=
      .native _ raw (Or.inr (replay cursor gap)) (Or.inl trivial)
    have nativeGap : Original.permitsNativeGap s (.fleet (wakeLabel key.issue)) t := by
      unfold RuleRunner.Rules.permitsNativeGap
      split
      · trivial
      · exact native
    have drainGap : Original.permitsDrainGap s (.fleet (wakeLabel key.issue)) t := by
      unfold RuleRunner.Rules.permitsDrainGap
      split
      · trivial
      · exact drain
    exact ⟨.gap (.fleet _), _, rfl, .gap s gap step (RuleRunner.State.keepsModeAtOfKeepsMode kept)
      (Or.inl rfl) nativeGap drainGap, Or.inr (Or.inl normal), effects _ rfl⟩

theorem CurrentWait.registered {s : RuleRunner.State} {key : EscalationKey} {ask : Nat}
    (wait : CurrentWait s key ask) : RegisteredWait s key ask := by
  obtain ⟨payload, stored, belongs, authored, accepted, _, current⟩ := wait
  exact ⟨payload, stored, belongs, authored, accepted, current⟩

theorem wakeEnabledAtAnsweredWait (s : RuleRunner.State) (key : EscalationKey) (ask : Nat)
    (wait : CurrentWait s key ask) (answered : (world s).dispatch.personAnswers ask = some ())
    (held : (fleet s).hasAdmittedSlot key)
    (owns : RuleRunner.nativeDeciderOwns s.native.drain s.fleet key)
    (quiet : s.native.pendingInput = none) (mode : s.keepsMode s.fleet)
    (replay : ∀ cursor, s.gap = some cursor → (cursor.withFleet s.fleet).connected = true) :
    ∃ event after, timedEvent event = some (wakeLabel key.issue) ∧
      RuleRunner.Step Original s .daemon event after ∧ RuleRunner.NativeUrgency.permits Original s event ∧
      (world after).daemon.personWaits key.issue = none ∧ (fleet after).occupied = (fleet s).occupied ∧
      (fleet after).grantReplies = (fleet s).grantReplies :=
  wakeEnabledAtRegisteredWait s key ask (CurrentWait.registered wait) answered held owns quiet mode replay

#print axioms wakeEnabledAtRegisteredWait
#print axioms CurrentWait.registered
#print axioms wakeEnabledAtAnsweredWait

end Engine.V7.Contracts.Proofs.R9
