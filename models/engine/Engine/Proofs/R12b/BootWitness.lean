import Engine.Contracts

namespace Engine.V7.Proofs.R12b

open Engine.V6 Contracts

private def limits : NativeTiming.Limits := {}
private def merge : OpaqueMerge.State := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩

private def clockState (n : Nat) : RuleRunner.State :=
  { fleet := { fleet := Fleet.AdmissionFixture.empty, now := n }
    merge := merge
    mode := OpaqueModeDrain.initial .a2
    native := { limits := some limits } }

private theorem clockMove (n : Nat) :
    RuleRunner.Step Original (clockState n) .daemon (.fleet .tick) (clockState (n + 1)) := by
  have allowed : Original.permitsDrainFleet (clockState n) .tick (clockState (n + 1)).fleet := by
    change ({} : NativeDrain.State).permitsFleet (clockState n).fleet .tick (clockState (n + 1)).fleet .original
    exact NativeDrain.permitsBlank .tick (by intro i x h; cases h)
  have capture : (clockState n).native.captureFleet (clockState n).fleet .tick (clockState (n + 1)).fleet =
      (clockState (n + 1)).native := by
    simp [clockState, RuleRunner.NativeState.captureFleet, RuleRunner.NativeState.afterFleet,
      NativeDrain.captureBlank NativeDrain.NoAuthoring.tick, NativeDuties.State.captureFleet,
      NativeChoice.observesFleet] <;> rfl
  let next : RuleRunner.State := {
    (clockState n) with
    fleet := (clockState (n + 1)).fleet
    native := (clockState n).native.captureFleet (clockState n).fleet .tick (clockState (n + 1)).fleet }
  have move : RuleRunner.Step Original (clockState n) .daemon (.fleet .tick) next :=
    .fleet _ (.native (.tick _)) (by intro i h; cases h) rfl trivial
      (Or.inl rfl) ⟨trivial, trivial⟩ allowed
  have same : next = clockState (n + 1) := by
    unfold next
    rw [capture] <;> rfl
  exact same ▸ move

private def clockRun : Runner Original where
  state := clockState
  owner := fun _ => .daemon
  event := fun _ => .fleet .tick
  sender := fun _ => {}
  senderEvent := fun _ => none
  originalUntil := 0
  valid n := by
    simp only [ite_self, ComposedStep]
    exact ⟨clockMove n, trivial, Or.inr (Or.inl trivial)⟩

private def emptyInput : InputTrace := ⟨fun _ => none, fun _ => none, limits⟩

/-- Even the empty fleet can take native daemon steps from configured boot. -/
theorem configuredTickWitness : ∃ r : Runner Original, ∃ input : InputTrace,
    Boots r ∧ CausalInputs r input ∧ ClockRuns r ∧ r.owner 0 = .daemon ∧
      (∀ e, r.event 0 ≠ .merge e) := by
  refine ⟨clockRun, emptyInput, ?_, ?_, ?_, rfl, ?_⟩
  · exact ⟨⟨1, 1, (clockState 0).fleet.backoffCap, rfl⟩, ⟨.a2, rfl⟩,
      (by intro c h; cases h), (by intro c h; cases h), rfl, rfl⟩
  · simp [CausalInputs, FitsInputs, NativeInputsFit, clockRun, emptyInput, InputTrace.at,
      clockState, Seen, nativeInputAt, timedEvent, RuleRunner.Event.capturedFleet]
  · intro n deadline
    exact ⟨max n deadline, Nat.le_max_left .., Nat.le_max_right ..⟩
  · intro e h
    cases h

#print axioms configuredTickWitness

end Engine.V7.Proofs.R12b
