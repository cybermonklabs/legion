import Engine.Contracts

namespace Engine.V7.Proofs.R12_20

open Engine.V6 Contracts TimedFleet

/-- The two selected stop writes are distinct. The first records exactly the
ordinary decision and cannot change either the issue row or effect; the
second takes the genuine stop with the same ownership and stop guards. -/
theorem splitStopWritesDecisionThenEffect (s t : TimedFleet.State) (key : ParentDutyKey)
    (actual : TimedFleet.Step s .dispatch (.base (.engine (.stopForChild key))) t) :
    ∃ middle,
      Audit.MoveWith .splitsParentStop s .dispatch (.base (.engine (.stopForChild key))) middle ∧
      Audit.MoveWith .splitsParentStop middle .dispatch (.base (.engine (.stopForChild key))) t ∧
      middle.fleet.engine.decisions key = some .stopParent ∧
      middle.fleet.engine.parentEffects key = s.fleet.engine.parentEffects key ∧
      middle.fleet.engine.world.dispatch.issues = s.fleet.engine.world.dispatch.issues ∧
      t.fleet.engine.parentEffects key = some .stopParent := by
  cases actual
  cases ‹Fleet.Step _ _ _ _›
  cases ‹V7.Step _ _ _ _›
  expose_names
  let middle := { s with fleet := { s.fleet with engine := { s.fleet.engine with
    decisions := put s.fleet.engine.decisions key (some .stopParent) } } }
  have selected : Audit.MoveWith .splitsParentStop s .dispatch (.base (.engine (.stopForChild key))) middle :=
    .commitSplitParentStop _ _ _ rfl (.base _ _ _ _ (.engine _ _ _ _
      (.stopForChild _ _ _ _ sent intended current found epoch custody mode session active fresh unapplied notCancelled)
      trivial trivial) trivial trivial) (by simp [State.afterBase, V7.State.recordParentStop, put])
  have final := Audit.MoveWith.finishSplitParentStop middle key choice parent rfl (by simp [middle, put])
    sent intended current found epoch custody mode session active unapplied notCancelled
  have same : { middle with fleet := { middle.fleet with engine := middle.fleet.engine.recordParentStop key choice parent } } =
      s.afterBase (.engine (.stopForChild key)) { s.fleet with engine := s.fleet.engine.recordParentStop key choice parent } := by
    simp only [middle, State.afterBase, V7.State.recordParentStop]
    congr 3
    funext k
    by_cases here : k = key <;> simp [put, here]
  exact ⟨middle, selected, same ▸ final, by simp [middle, put], rfl, rfl, by simp [State.afterBase, V7.State.recordParentStop, put]⟩

/-- One scoped reconciliation defect accepts both real opportunities while
leaving their common prestate unchanged. -/
theorem movedReconciliationTakesBothWithoutWriting (s cancelled enqueued : TimedFleet.State)
    (old new : ParentDutyKey) (stale : Audit.MovedParentReconciliation s old new)
    (cancel : TimedFleet.Step s .dispatch (.base (.engine (.cancelParentChoice old))) cancelled)
    (enqueue : TimedFleet.Step s .daemon (.base (.engine (.enqueue new))) enqueued) :
    Audit.MoveWith (.skipsMovedParentReconciliation old new) s .dispatch (.base (.engine (.cancelParentChoice old))) s ∧
    Audit.MoveWith (.skipsMovedParentReconciliation old new) s .daemon (.base (.engine (.enqueue new))) s :=
  ⟨.skipMovedParentReconciliation _ _ _ _ _ _ rfl stale .cancel cancel,
    .skipMovedParentReconciliation _ _ _ _ _ _ rfl stale .enqueue enqueue⟩

#print axioms splitStopWritesDecisionThenEffect
#print axioms movedReconciliationTakesBothWithoutWriting

end Engine.V7.Proofs.R12_20
