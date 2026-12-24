import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet

noncomputable section

private def parentKey : EscalationKey := ⟨0, 0⟩
private def childKey : EscalationKey := ⟨1, 0⟩
private def overdue : ParentDutyKey := ⟨parentKey, childKey, .childOverdue, 0⟩
private def parentRow : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def childRow : Issue := { row := ⟨.todo, true, ⟨1, 0⟩⟩ }
private def otherRow : Issue := { row := ⟨.todo, true, ⟨1, 0⟩⟩ }

private def parentCurrencySeed (merge : OpaqueMerge.State) : RuleRunner.State := {
  fleet := { fleet := { engine := {
    owed := put (fun _ => none) overdue (some ⟨0, 1⟩)
    world := { dispatch := {
      issues := put (put (put (fun _ => none) 0 (some parentRow)) 1 (some childRow)) 2 (some otherRow)
      parents := put (fun _ => none) 1 (some 0) } } } } }
  merge
  mode := OpaqueModeDrain.initial .a2
  native := { limits := some {} } }

private abbrev reparentLabel : TimedFleet.Event := .base (.engine (.engine (.reparented 1)))

private def reparentChild (s : RuleRunner.State) (destination : Nat) (child : Issue) : RuleRunner.State :=
  let w := world s
  let newWorld := { w with dispatch := { w.dispatch with
    parents := put w.dispatch.parents 1 (some destination)
    issues := put w.dispatch.issues 1 (some { child with row := child.row.edit child.row.status false }) } }
  let f := s.fleet.afterBase (.engine (.engine (.reparented 1))) {s.fleet.fleet with
    engine := {s.fleet.fleet.engine with world := newWorld} }
  {s with fleet := f, native := s.native.captureFleet s.fleet reparentLabel f}

private theorem reparentChildEdge (s : RuleRunner.State) (destination : Nat) (child nextParent : Issue)
    (found : (world s).dispatch.issues 1 = some child)
    (parent : (world s).dispatch.issues destination = some nextParent) (distinct : 1 ≠ destination)
    (configured : s.native.limits = some {}) (quiet : s.native.pendingInput = none)
    (gap : s.gap = none) (unattached : s.modeIssue = none) :
    RuleRunner.Step Original s .dispatch (.fleet reparentLabel) (reparentChild s destination child) := by
  refine .fleet s (.native (.base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
    (.reparent _ 1 destination child nextParent child.custody.person found parent distinct rfl) rfl) trivial trivial)
    trivial trivial)) (RuleRunner.State.keepsModeAtOfKeepsMode ?_) gap trivial (Or.inl rfl) ?_ ?_
  · intro i bound
    rw [unattached] at bound
    cases bound
  · simp [RuleRunner.Rules.permitsNativeFleet, configured, RuleRunner.Rules.allowsNormal, quiet]
  · rw [RuleRunner.Rules.permitsDrainFleet, configured]
    refine ⟨?_, ?_, ?_⟩
    · intro i x present
      by_cases same : i = 1
      · subst i
        have equal := Option.some.inj (present.symm.trans found)
        subst x
        exact ⟨_, rfl, rfl, rfl⟩
      · exact ⟨x, by
          change put (world s).dispatch.issues 1 _ i = some x
          simp only [put, same, ite_false]
          exact present, rfl, rfl⟩
    · rintro _ ⟨kind, id⟩ effect capture
      cases kind <;> cases capture
    · rintro _ ⟨kind, id⟩ capture
      cases kind <;> cases capture

private def awayParent (merge : OpaqueMerge.State) := reparentChild (parentCurrencySeed merge) 2 childRow

private def staleAtFence (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := awayParent merge
  let fleet := NativeDrain.reflect s.fleet 0 parentRow .a2 1
  {s with fleet, native := {s.native with
    drain := (s.native.drain.freezeWorkers s.fleet 0 1).setControl 0 {phase := .draining .a2 .a1, epoch := 1}
    dutyDrain := Original.afterNativeDutyDrain s 0 fleet (.fence 0 .a1)}}

private def restoredParent (merge : OpaqueMerge.State) :=
  reparentChild (staleAtFence merge) 0 { childRow with row := childRow.row.edit .todo false }

private theorem fenceStaleParentEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (awayParent merge) .dispatch (.drain (.fence 0 .a1)) (staleAtFence merge) :=
  .drain _ rfl (.fence _ _ 0 parentRow .a2 .a1 rfl (by intro h; cases h) rfl rfl rfl (by decide))
    (by intro i h; cases h) (Or.inr (Or.inr (by intro h; cases h))) trivial

private theorem parentNotCurrentAway (merge : OpaqueMerge.State) :
    ¬ overdue.current (world (awayParent merge)) := by
  intro current
  have link := current.1
  change (some 2 : Option Nat) = some 0 at link
  cases link

private theorem parentNotCaptured (merge : OpaqueMerge.State) :
    (staleAtFence merge).native.dutyDrain.snapshots (0, 0, .parent overdue) = none := by
  change (NativeDutyDrain.eligible (awayParent merge).fleet 0 (.parent overdue)).orElse (fun _ => none) = none
  cases h : NativeDutyDrain.eligible (awayParent merge).fleet 0 (.parent overdue) with
  | none => rfl
  | some debt => exact (parentNotCurrentAway merge (NativeDutyDrain.eligibleSource h).2.2.2.2.1).elim

/-- The real configured reparent, fence, and return edges can reopen a
persisted parent source that was ineligible at the fence. This is a
finite control of the backward-openness premise, not a fair-run claim. -/
theorem nativeFenceCanMissReactivatedParentDuty (merge : OpaqueMerge.State) :
    ∃ before away fenced restored,
      DutyOpen before parentKey (.parent overdue) ∧
      RuleRunner.Step Original before .dispatch (.fleet reparentLabel) away ∧
      ¬ DutyOpen away parentKey (.parent overdue) ∧
      NativeDutyDrain.source (timed away) (.parent overdue) = some ⟨parentKey, 0, 1, none⟩ ∧
      RuleRunner.Step Original away .dispatch (.drain (.fence 0 .a1)) fenced ∧
      fenced.native.dutyDrain.snapshots (0, 0, .parent overdue) = none ∧
      RuleRunner.Step Original fenced .dispatch (.fleet reparentLabel) restored ∧
      IssueDrainPhase restored 0 .a2 .a1 ∧ DutyOpen restored parentKey (.parent overdue) ∧
      NativeDutyDrain.source (timed restored) (.parent overdue) = some ⟨parentKey, 0, 1, none⟩ ∧
      restored.native.dutyDrain.snapshots (0, 0, .parent overdue) = none := by
  refine ⟨parentCurrencySeed merge, awayParent merge, staleAtFence merge, restoredParent merge,
    ?_, reparentChildEdge _ 2 childRow otherRow rfl rfl (by decide) rfl rfl rfl rfl,
    fun opened => parentNotCurrentAway merge opened.2.1, rfl, fenceStaleParentEdge merge, parentNotCaptured merge,
    reparentChildEdge _ 0 _ {parentRow with modeEpoch := 1} rfl rfl (by decide) rfl rfl rfl rfl, rfl,
    ?_, rfl, parentNotCaptured merge⟩
  · exact ⟨rfl, ⟨rfl, _, _, rfl, rfl, rfl, rfl, Or.inl rfl, (by intro _ h; cases h)⟩, ⟨_, rfl⟩, rfl, rfl⟩
  · exact ⟨rfl, ⟨rfl, _, _, rfl, rfl, rfl, rfl, Or.inl rfl, (by intro _ h; cases h)⟩, ⟨_, rfl⟩, rfl, rfl⟩

#print axioms nativeFenceCanMissReactivatedParentDuty

end
end Engine.V7.Contracts.Proofs.R9ADelivery
