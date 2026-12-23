import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R12a

open Engine.V6
open TimedFleet

private def parentKey : EscalationKey := ⟨0, 0⟩
private def childKey : EscalationKey := ⟨1, 0⟩
private def childDuty : ParentDutyKey := ⟨parentKey, childKey, .childOverdue, 0⟩
private def parent : Issue := { row := ⟨.in_progress, true, ⟨0, 0⟩⟩ }
private def child : Issue := { row := ⟨.todo, true, ⟨0, 0⟩⟩ }
private def idle (merge : OpaqueMerge.State) : RuleRunner.State :=
  { fleet := { fleet := { engine := { world := {} } } }
    merge
    mode := OpaqueModeDrain.initial .a2
    native := { limits := some {} } }
private def offerWorld : World :=
  { dispatch := {
      issues := put (put (fun _ => none) 0 (some parent)) 1 (some child)
      parents := put (fun _ => none) 1 (some 0) }
    daemon := {
      architectAuthority := put (fun _ => none) parentKey (some 5)
      attempts := put (fun _ => none) 5 (some ⟨parentKey, .architect, .running⟩) } }

private def offeredFleet : TimedFleet.State :=
  { fleet := { engine := { world := offerWorld, owed := put (fun _ => none) childDuty (some ⟨0, 1⟩) } } }

private def owed (merge : OpaqueMerge.State) : RuleRunner.State :=
  { idle merge with fleet := offeredFleet }

private def readDuty : NativeDuties.State := { reads := put (fun _ => none) (.parent childDuty, 5) (some parentKey) }
private def handled (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := owed merge
  { s with fleet := NativeDuties.deliver s.fleet (.parent childDuty) 5, native := { s.native with duties := readDuty } }

/-- A lawful parent-duty opportunity admits either the original receipt or
its selected drop. Service can require a lawful attempt without requiring
its successful receipt. -/
theorem parentServiceAcceptsEligibleDrop (merge : OpaqueMerge.State) :
    ∃ (key : ParentDutyKey) (before after : RuleRunner.State) (attempt : SessionId),
      NativeDuties.Step before.native.duties before.fleet before.native.finalization .daemon
        (.delivery (.parent key) attempt) after.native.duties after.fleet after.native.finalization ∧
      before.keepsMode after.fleet ∧
      RuleRunner.NativeUrgency.permits Original before (.dutyInput (.parent key) attempt) ∧
      RuleRunner.NativeUrgency.permits { fleet := .dropsDutyReceipt } before (.dutyInput (.parent key) attempt) ∧
      RuleRunner.Step Original before .daemon (.dutyInput (.parent key) attempt) after ∧
      RuleRunner.Step { fleet := .dropsDutyReceipt } before .daemon (.dutyInput (.parent key) attempt) before ∧
      NativeDuties.deliveryReceipt before.native.duties after.native.duties (.parent key) attempt ∧
      ¬ NativeDuties.deliveryReceipt before.native.duties before.native.duties (.parent key) attempt := by
  have current : childDuty.current (world (owed merge)) :=
    ⟨rfl, parent, child, rfl, rfl, rfl, rfl, Or.inl rfl, fun _ h => List.not_mem_nil h⟩
  have offered : NativeDuties.Step (owed merge).native.duties (owed merge).fleet
      (owed merge).native.finalization .daemon (.delivery (.parent childDuty) 5)
      readDuty (handled merge).fleet (owed merge).native.finalization :=
    .delivery _ _ _ _ _ parentKey ⟨rfl, current, ⟨_, rfl⟩, rfl, rfl⟩
      ⟨parent, rfl, rfl, Or.inl rfl⟩ ⟨rfl, rfl⟩ ⟨rfl, rfl⟩
  have clearMode : ∀ fleet, (owed merge).keepsMode fleet := by
    intro _ _ missing
    cases missing
  refine ⟨childDuty, owed merge, handled merge, 5, offered, clearMode _,
    Or.inr (Or.inl trivial), Or.inr (Or.inl trivial), ?_, ?_, ⟨rfl, rfl⟩,
    NativeDuties.noDuplicateReceipt _ _ _⟩
  · exact .dutyInput _ (.deliver offered) (clearMode _)
  · exact .dutyInput _ (.drop _ _ _ _ _ rfl ⟨_, _, _, offered⟩) (clearMode _)

/-- A raw parent arrival into an empty fleet is accepted for acknowledgement,
but has no lawful uptake step and cannot discharge parent delivery fairness. -/
theorem parentServiceRejectsUnsolicitedArrival (merge : OpaqueMerge.State) :
    ∃ before : RuleRunner.State, RuleRunner.Step Original before .daemon (.dutyInput (.parent childDuty) 5) before ∧
      ¬ ∃ next fleet finalization, NativeDuties.Step before.native.duties before.fleet
        before.native.finalization .daemon (.delivery (.parent childDuty) 5) next fleet finalization := by
  have impossible : ¬ ∃ next fleet finalization, NativeDuties.Step (idle merge).native.duties
      (idle merge).fleet (idle merge).native.finalization .daemon (.delivery (.parent childDuty) 5)
      next fleet finalization := by
    rintro ⟨_, _, _, move⟩
    obtain ⟨_, _, _, _, current, _, _, _, rfl, _⟩ := move.deliveryExactly
    obtain ⟨_, found, _, _⟩ := current
    cases found
  exact ⟨idle merge, .dutyInput _ (.ignore _ _ _ _ _ impossible)
    (by intro _ missing; cases missing), impossible⟩

#print axioms parentServiceAcceptsEligibleDrop
#print axioms parentServiceRejectsUnsolicitedArrival

end Engine.V7.Contracts.Proofs.R12a
