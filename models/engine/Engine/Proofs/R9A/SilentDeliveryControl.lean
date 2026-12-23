import Engine.RuleRunner

namespace Engine.V7.RuleRunner.SilentDeliveryControl

open Engine.V6

private def key : EscalationKey := ⟨0, 0⟩
private def row : Issue := { row := ⟨.in_progress, true, ⟨0, 0⟩⟩ }
private def owed : OwedRecord := ⟨key, 1, 4⟩
private def limits : NativeTiming.Limits := { replace := fun _ => 3 }
private def before (merge : OpaqueMerge.State) : State := {
  merge
  mode := OpaqueModeDrain.initial .a2
  native := { limits := some limits }
  fleet := { now := 9, fleet := { engine := { world := {
    dispatch := {
      issues := put (fun _ => none) 0 (some row)
      obligations := put (fun _ => none) 4 (some owed) }
    daemon := {
      slots := [0]
      architectAuthority := put (fun _ => none) key (some 8)
      attempts := put (fun _ => none) 8 (some ⟨key, .architect, .running⟩)
      nudged := put (fun _ => none) 4 (some 5) } } } } } }

private theorem current (merge : OpaqueMerge.State) : (before merge).fleet.current key :=
  ⟨row, rfl, rfl, Or.inl rfl⟩

private theorem waitingOnNoPerson (merge : OpaqueMerge.State) :
    ¬ (NativeDuties.world (before merge).fleet).openPersonWait key := by
  rintro ⟨id, ask, noWait, _⟩
  cases noWait

/-- The prior nudge is old enough, but this attempt never received duty 4. -/
theorem noReplacementBeforeDelivery (merge : OpaqueMerge.State) (out : State) :
    ¬ Step {} (before merge) .daemon (.replaceSilent 4 8) out := by
  intro moved
  cases moved
  simp_all [before]

/-- The old rule can replace the exact pending reader without delivering. -/
theorem oldRuleReplacesBeforeDelivery (merge : OpaqueMerge.State) :
    ∃ out, Step {} (before merge) .daemon (.replaceSilent 4 8) out ∧
      (before merge).native.duties.reads (.work 4, 8) = none ∧
      (NativeDuties.world out.fleet).daemon.attempts 8 = some ⟨key, .architect, .ended⟩ := by
  exact ⟨_, .replaceSilent _ 4 8 owed limits 5 rfl rfl rfl (current merge) ⟨rfl, rfl⟩ rfl
    (waitingOnNoPerson merge) (by decide) rfl, rfl, rfl⟩

#print axioms noReplacementBeforeDelivery
#print axioms oldRuleReplacesBeforeDelivery

end Engine.V7.RuleRunner.SilentDeliveryControl
