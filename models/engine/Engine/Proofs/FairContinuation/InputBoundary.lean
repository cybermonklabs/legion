import Engine.Contracts

namespace Engine.V7.Contracts.FairContinuation

open Engine.V6 TimedFleet

/-- Release-operator service is an input obligation, not a daemon scheduling
choice: the actual end edge must appear in the input trace. -/
theorem activeReleaseNeedsScriptedEnd {rules : Rules} {r : Runner rules} {inputs : InputTrace}
    (fitted : FitsInputs r inputs) (service : ReleaseOperatorService r) {n episode : Nat}
    (active : (fleet (r.state n)).release = .active episode)
    (unended : (r.state n).native.releaseEnds episode = none) :
    ∃ m ≥ n, (fleet (r.state m)).release = .active episode ∧ inputs.at m = some (.releaseEnd episode) := by
  obtain ⟨m, later, stillActive, raw⟩ := service n episode active unended
  obtain ⟨_, _, _, _, _, _, ends, _⟩ := fitted
  exact ⟨m, later, stillActive, (ends m episode).mpr raw⟩

theorem exhaustedReleaseScriptCannotBeFair {rules : Rules} {r : Runner rules} {inputs : InputTrace}
    (fitted : FitsInputs r inputs) {n episode : Nat}
    (active : (fleet (r.state n)).release = .active episode)
    (unended : (r.state n).native.releaseEnds episode = none)
    (noEnd : ∀ m ≥ n, inputs.at m ≠ some (.releaseEnd episode)) : ¬ Temporal r := by
  intro temporal
  obtain ⟨m, later, _, raw⟩ := activeReleaseNeedsScriptedEnd fitted temporal.2.2.2.2 active unended
  exact noEnd m later raw

private def releaseBoot : RuleRunner.State where
  fleet := { fleet := { engine := { world := {} } } }
  merge := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
  mode := OpaqueModeDrain.initial .a2
  native := { limits := some {} }

private def releaseStarted : RuleRunner.State :=
  let s := releaseBoot
  let t : TimedFleet.State := { s.fleet with
    fleet := { s.fleet.fleet with release := .active 1 }, releaseActor := some (.operator 7) }
  { s with fleet := t, native := s.native.captureFleet s.fleet (.beginRelease 1) t }

private def releaseOnlyScript : InputTrace :=
  { script := fun n => if n = 0 then some (.releaseBegin 1) else none
    arrival := fun n => if n = 0 then some 0 else none
    limits := {} }

/-- A configured, empty boot can accept a real begin input. The one-entry
script accounts for that edge but cannot supply the mandatory end. -/
theorem reachableReleaseNeedsScriptExtension :
    ∃ s t : RuleRunner.State, ∃ inputs : InputTrace,
      ComposedStep Original s {} .daemon (.fleet (.beginRelease 1)) none t {} ∧
      inputs.at 0 = some (.releaseBegin 1) ∧
      ∀ r : Runner Original, r.state 0 = s → r.state 1 = t → FitsInputs r inputs → ¬ Temporal r := by
  refine ⟨releaseBoot, releaseStarted, releaseOnlyScript, ?_, rfl, ?_⟩
  · refine ⟨?_, rfl, Or.inr (Or.inl trivial)⟩
    refine .fleet _ (.native (.beginRelease _ 1 (.operator 7) _ (.inr (.inl rfl))
      (.releaseBegan _ 0 1 rfl (by decide)))) (by intro _ missing; cases missing) rfl trivial (.inl rfl)
      ⟨trivial, .inl ⟨rfl, .inl (by decide)⟩⟩ ?_
    apply NativeDrain.State.permitsUntracked (fun _ => rfl) (fun _ _ => rfl)
    · rintro _ ⟨kind, _⟩
      cases kind <;> rfl
    · intro _ _ missing
      cases missing
  · intro r _ first fitted
    have active : (fleet (r.state 1)).release = .active 1 := by rw [first]; rfl
    have unended : (r.state 1).native.releaseEnds 1 = none := by rw [first]; rfl
    refine exhaustedReleaseScriptCannotBeFair fitted active unended ?_
    intro m after
    have nonzero : m ≠ 0 := by omega
    simp [InputTrace.at, releaseOnlyScript, nonzero]

#print axioms activeReleaseNeedsScriptedEnd
#print axioms exhaustedReleaseScriptCannotBeFair
#print axioms reachableReleaseNeedsScriptExtension

end Engine.V7.Contracts.FairContinuation
