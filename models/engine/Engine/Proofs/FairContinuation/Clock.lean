import Engine.Contracts

namespace Engine.V7.Contracts.FairContinuation

open Engine.V6 TimedFleet

private def afterTick (s : TimedFleet.State) : TimedFleet.State := { s with now := s.now + 1 }

private theorem tickDrain (s : RuleRunner.State) (rules : Rules) :
    rules.permitsDrainFleet s .tick (afterTick s.fleet) := by
  unfold RuleRunner.Rules.permitsDrainFleet
  split
  · trivial
  · refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible
      cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible
      cases kind <;> cases impossible

private theorem tickTiming (s : RuleRunner.State) (rules : Rules) (quiet : s.native.pendingInput = none) :
    rules.permitsNativeFleet s .tick (afterTick s.fleet) := by
  unfold RuleRunner.Rules.permitsNativeFleet
  split
  · split <;> trivial
  · exact ⟨by simp [RuleRunner.Rules.allowsNormal, quiet], trivial⟩

private theorem normal (s : RuleRunner.State) (rules : Rules) (quiet : s.native.pendingInput = none) (e) :
    RuleRunner.NativeUrgency.permits rules s e :=
  Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, quiet]))

/-- These moves consume no new external input. An urgent handler only
handles the item already present in the input buffer. -/
inductive LocalClockAction (s : RuleRunner.State) : RuleRunner.Event → Prop where
  | tick : LocalClockAction s (.fleet .tick)
  | trackedTick : LocalClockAction s (.gap (.fleet .tick))
  | reconnect (mark : Nat) : LocalClockAction s (.gap (.reconnect mark))
  | finishInput (item : RuleRunner.Ingress) {event : RuleRunner.Event}
      (pending : s.native.pendingInput = some item)
      (handles : RuleRunner.NativeUrgency.handles item event) : LocalClockAction s event

/-- A coherent cut can take a local action even with an already buffered
item or a disconnected tracked cursor. From an unbuffered connected cut
the chosen action is the real clock tick, not a manufactured stutter. -/
theorem coherentLocalClockAction (rules : Rules) (s : RuleRunner.State) (sender : RuleRunner.SenderState)
    (coherent : s.keepsMode s.fleet) :
    ∃ e t, LocalClockAction s e ∧ ComposedStep rules s sender .daemon e none t sender ∧
      t.keepsMode t.fleet := by
  have finish {e t} (edge : RuleRunner.Step rules s .daemon e t)
      (tag : LocalClockAction s e) (urgent : RuleRunner.NativeUrgency.permits rules s e) :
      ∃ e t, LocalClockAction s e ∧ ComposedStep rules s sender .daemon e none t sender ∧ t.keepsMode t.fleet :=
    ⟨e, t, tag, ⟨edge, rfl, urgent⟩, edge.preservesModeAttachment.2 coherent⟩
  cases buffered : s.native.pendingInput with
  | some item =>
    obtain ⟨e, t, handles, step, _, _⟩ := RuleRunner.NativeUrgency.sameItemExit (rules := rules) s item buffered
    exact finish step (.finishInput item buffered handles) (Or.inr (Or.inr ⟨item, buffered, handles⟩))
  | none =>
    have keptTick : s.keepsMode (afterTick s.fleet) := coherent
    cases tracked : s.gap with
    | none =>
      have edge := RuleRunner.Step.fleet (rules := rules) s (.native (.tick _))
        (RuleRunner.State.keepsModeAtOfKeepsMode keptTick) tracked
        trivial (Or.inr (by simp [ParentCapacityControls.removedRule]))
        (tickTiming s rules buffered) (tickDrain s rules)
      exact finish edge .tick (normal s rules buffered _)
    | some cursor =>
      cases online : cursor.connected with
      | false =>
        let prior := cursor.withFleet s.fleet
        have reconnect : GapControls.Step rules.gap prior .daemon (.reconnect prior.published) prior.reconcile :=
          .reconnect _ (Or.inl online)
        have edge := RuleRunner.Step.gap (rules := rules) s tracked reconnect
          (RuleRunner.State.keepsModeAtOfKeepsMode coherent) trivial
          (by unfold RuleRunner.Rules.permitsNativeGap; split <;> trivial)
          (by unfold RuleRunner.Rules.permitsDrainGap; split <;> trivial)
        exact finish edge (.reconnect _) (normal s rules buffered _)
      | true =>
        let prior := cursor.withFleet s.fleet
        have tick : GapControls.Step rules.gap prior .daemon (.fleet .tick)
            (prior.afterFleet .daemon (afterTick s.fleet)) :=
          .native _ (.tick _) (Or.inr online) (Or.inl trivial)
        have schedule : rules.permitsNativeGap s (.fleet .tick) (afterTick s.fleet) := by
          cases cfg : s.native.limits with
          | none => simp [RuleRunner.Rules.permitsNativeGap, cfg]
          | some limits =>
            simpa only [RuleRunner.Rules.permitsNativeGap, cfg] using tickTiming s rules buffered
        have drain : rules.permitsDrainGap s (.fleet .tick) (afterTick s.fleet) := by
          cases cfg : s.native.limits with
          | none => simp [RuleRunner.Rules.permitsDrainGap, cfg]
          | some limits =>
            simpa only [RuleRunner.Rules.permitsDrainGap, cfg] using tickDrain s rules
        have edge := RuleRunner.Step.gap (rules := rules) s tracked tick
          (RuleRunner.State.keepsModeAtOfKeepsMode keptTick)
          (Or.inr (by simp [ParentCapacityControls.removedRule])) schedule drain
        exact finish edge .trackedTick (normal s rules buffered _)

#print axioms coherentLocalClockAction

end Engine.V7.Contracts.FairContinuation
