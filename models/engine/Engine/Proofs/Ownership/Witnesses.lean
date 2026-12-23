import Engine.Proofs.Ownership.Frames
import Engine.Proofs.Ownership.Train

namespace Engine.V7.Contracts.Ownership

open Engine.V6 TimedFleet RuleRunner (SenderState)

private def consRun (s : RuleRunner.State) (p : Part) (e : RuleRunner.Event) (tail : Runner Original)
    (move : RuleRunner.Step Original s p e (tail.state 0))
    (urgent : RuleRunner.NativeUrgency.permits Original s e)
    (senderAtBoot : tail.sender 0 = {}) : Runner Original where
  state
    | 0 => s
    | n + 1 => tail.state n
  owner
    | 0 => p
    | n + 1 => tail.owner n
  event
    | 0 => e
    | n + 1 => tail.event n
  sender
    | 0 => {}
    | n + 1 => tail.sender n
  senderEvent
    | 0 => none
    | n + 1 => tail.senderEvent n
  valid n := by
    cases n with
    | zero => exact ⟨move, senderAtBoot, urgent⟩
    | succ n => simpa using tail.valid n

private def tick (s : RuleRunner.State) : RuleRunner.State :=
  let t := { s.fleet with now := s.fleet.now + 1 }
  { s with fleet := t, native := s.native.captureFleet s.fleet .tick t }

private theorem tickMove (s : RuleRunner.State) (ungapped : s.gap = none)
    (unbuffered : s.native.pendingInput = none) (mode : s.keepsMode s.fleet) :
    RuleRunner.Step Original s .daemon (.fleet .tick) (tick s) := by
  refine .fleet _ (.native (.tick _)) mode ungapped trivial (.inl rfl) ?_ ?_
  · cases s.native.limits <;> simp_all [RuleRunner.Rules.permitsNativeFleet, RuleRunner.Rules.allowsNormal]
  · unfold RuleRunner.Rules.permitsDrainFleet
    split
    · trivial
    · refine ⟨fun i x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
      · rintro i ⟨kind, addr⟩ effect found
        cases kind <;> cases found
      · rintro i ⟨kind, addr⟩ found
        cases kind <;> cases found

private def ticks (s : RuleRunner.State) : Nat → RuleRunner.State
  | 0 => s
  | n + 1 => tick (ticks s n)

private theorem ticksKeep (s : RuleRunner.State) (n : Nat) (empty : s.native.pendingInput = none)
    (ungapped : s.gap = none) (mode : s.keepsMode s.fleet) :
    (ticks s n).native.pendingInput = none ∧ (ticks s n).gap = none ∧
    (ticks s n).keepsMode (ticks s n).fleet := by
  induction n with
  | zero => exact ⟨empty, ungapped, mode⟩
  | succ n ih => exact ⟨ih.1, ih.2.1, ih.2.2⟩

private def tickRun (s : RuleRunner.State) (empty : s.native.pendingInput = none)
    (ungapped : s.gap = none) (mode : s.keepsMode s.fleet) : Runner Original where
  state := ticks s
  sender _ := {}
  owner _ := .daemon
  event _ := .fleet .tick
  senderEvent _ := none
  valid n := by
    obtain ⟨available, untracked, stable⟩ := ticksKeep s n empty ungapped mode
    exact ⟨tickMove _ untracked available stable, rfl,
      .inr (.inl (by simp [RuleRunner.Rules.allowsNormal, available]))⟩

private def merge : OpaqueMerge.State := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
private def otherMerge : OpaqueMerge.State := { merge with base := ⟨⟨1⟩, ⟨1⟩⟩ }
private def boot : RuleRunner.State :=
  { fleet := { fleet := { engine := { world := {} } } }, merge,
    mode := OpaqueModeDrain.initial .a2, native := { limits := some {} } }

private theorem bootKeeps (f : TimedFleet.State) : boot.keepsMode f := by
  intro i absent
  cases absent

/-- The premises of the certified ownership statement hold on the same
configured run, and the Git-frame statement is exercised by its daemon tick. -/
theorem configuredBootWitness :
    ∃ (r : Runner Original) (input : InputTrace), Boots r ∧ CausalInputs r input ∧
      r.owner 0 = .daemon ∧ (∀ e, r.event 0 ≠ .merge e) ∧
      (r.state 0).merge.base.revision ≠ otherMerge.base.revision ∧ r.stepWithMerge 0 otherMerge := by
  let r := tickRun boot rfl rfl (bootKeeps _)
  let input : InputTrace := ⟨fun _ => none, fun _ => none, {}⟩
  refine ⟨r, input, ?_, ?_, rfl, ?_, by decide, noGitRead r 0 rfl ?_ _⟩
  · exact ⟨⟨_, _, _, rfl⟩, ⟨.a2, rfl⟩, fun _ found => by cases found,
      fun _ found => by cases found, rfl, rfl⟩
  · simp [CausalInputs, FitsInputs, NativeInputsFit, nativeInputAt, r, tickRun, input, InputTrace.at,
      Seen, timedEvent, RuleRunner.Event.capturedFleet, boot]
  all_goals intro e bad; cases bad

#print axioms configuredBootWitness

end Engine.V7.Contracts.Ownership
