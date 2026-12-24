import Engine.Proofs.R9BSilent.DrainProgress

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

private theorem nativeReflectsStableRun (f : TimedFleet.State) (key : EscalationKey) (row : Issue)
    (current : row.key key.issue = key) (mode : Mode) (epoch : Nat) :
    ∃ after, (NativeDrain.world (NativeDrain.reflect f key.issue row mode epoch)).dispatch.issues key.issue = some after ∧
      after.key key.issue = key ∧ after.modeEpoch = epoch := by
  refine ⟨{ row with modeEpoch := epoch, stepless := decide (mode = .a2) }, ?_, current, rfl⟩
  simp [NativeDrain.reflect, NativeDrain.world, put]

private theorem nativeFinishKeepsRun {d d' : NativeDrain.State} {f f' : TimedFleet.State} {p epoch target}
    (key : EscalationKey) (row : Issue) (seen : (NativeDrain.world f).dispatch.issues key.issue = some row)
    (current : row.key key.issue = key)
    (move : NativeDrain.Step d f p (.finishSwitch key.issue epoch target) d' f') :
    ∃ after, (NativeDrain.world f').dispatch.issues key.issue = some after ∧
      after.key key.issue = key ∧ after.modeEpoch = epoch := by
  cases move
  expose_names
  have same := Option.some.inj (found.symm.trans seen)
  subst row
  exact nativeReflectsStableRun _ _ _ current _ _

private theorem nativeAbortKeepsRun {d d' : NativeDrain.State} {f f' : TimedFleet.State} {p epoch}
    (key : EscalationKey) (row : Issue) (seen : (NativeDrain.world f).dispatch.issues key.issue = some row)
    (current : row.key key.issue = key)
    (move : NativeDrain.Step d f p (.abortSwitch key.issue epoch) d' f') :
    ∃ after, (NativeDrain.world f').dispatch.issues key.issue = some after ∧
      after.key key.issue = key ∧ after.modeEpoch = epoch + 1 := by
  cases move
  expose_names
  have same := Option.some.inj (found.symm.trans seen)
  subst row
  exact nativeReflectsStableRun _ _ _ current _ _

private theorem attachedReflectsStableRun (f : TimedFleet.State) (key : EscalationKey) (row : Issue)
    (seen : (NativeDrain.world f).dispatch.issues key.issue = some row)
    (current : row.key key.issue = key) (mode : OpaqueModeDrain.State) :
    ∃ after, (NativeDrain.world (RuleRunner.reflectMode f key.issue mode)).dispatch.issues key.issue = some after ∧
      after.key key.issue = key ∧ after.modeEpoch = mode.epoch := by
  refine ⟨{ row with modeEpoch := mode.epoch, stepless := RuleRunner.modeIsA2 mode }, ?_, current, rfl⟩
  change put (NativeDrain.world f).dispatch.issues key.issue (((NativeDrain.world f).dispatch.issues key.issue).map _) _ = _
  simp [seen, put]

private theorem modeFinishInstallsEpoch {s t : OpaqueModeDrain.State} {p epoch target}
    (move : OpaqueModeDrain.Step Original.mode s p (.finishSwitch epoch target) t) : t.epoch = epoch := by
  cases move
  exact (by assumption : epoch = s.epoch).symm

private theorem modeAbortInstallsEpoch {s t : OpaqueModeDrain.State} {p epoch}
    (move : OpaqueModeDrain.Step Original.mode s p (.abortSwitch epoch) t) : t.epoch = epoch + 1 := by
  cases move
  exact congrArg (· + 1) (by assumption : epoch = s.epoch).symm

private theorem attachedFinishKeepsRun {s t : RuleRunner.State} {p epoch target}
    (key : EscalationKey) (row : Issue) (seen : (world s).dispatch.issues key.issue = some row)
    (current : row.key key.issue = key) (scope : s.modeIssue = some key.issue)
    (move : RuleRunner.Step Original s p (.mode (.finishSwitch epoch target)) t) :
    ∃ after, (world t).dispatch.issues key.issue = some after ∧ after.key key.issue = key ∧ after.modeEpoch = epoch := by
  cases move
  expose_names
  have same := Option.some.inj (scope.symm.trans bound)
  rw [← same]
  obtain ⟨after, visible, unchanged, generation⟩ := attachedReflectsStableRun s.fleet key row seen current _
  exact ⟨after, visible, unchanged, generation.trans (modeFinishInstallsEpoch (by assumption))⟩

private theorem attachedAbortKeepsRun {s t : RuleRunner.State} {p epoch}
    (key : EscalationKey) (row : Issue) (seen : (world s).dispatch.issues key.issue = some row)
    (current : row.key key.issue = key) (scope : s.modeIssue = some key.issue)
    (move : RuleRunner.Step Original s p (.mode (.abortSwitch epoch)) t) :
    ∃ after, (world t).dispatch.issues key.issue = some after ∧ after.key key.issue = key ∧ after.modeEpoch = epoch + 1 := by
  cases move
  expose_names
  have same := Option.some.inj (scope.symm.trans bound)
  rw [← same]
  obtain ⟨after, visible, unchanged, generation⟩ := attachedReflectsStableRun s.fleet key row seen current _
  exact ⟨after, visible, unchanged, generation.trans (modeAbortInstallsEpoch (by assumption))⟩

/-- A conclusion changes only mode ownership; it cannot replace the issue
run or remove its exact held reservation. -/
theorem cutoverKeepsRunAndReservation (r : Runner Original) (m epoch : Nat) (key : EscalationKey)
    (res : Admission.Reservation) (old target : Mode) (abort : Bool)
    (before : CutoverRunAt (r.state m) key epoch res)
    (cutover : CutoverConclusion r m key.issue epoch old target abort) :
    CutoverRunAt (r.state (m+1)) key (if abort then epoch + 1 else epoch) res := by
  obtain ⟨⟨row, seen, current, _⟩, held, belongs⟩ := before
  obtain ⟨owner, route, _, _, _, _, _, heldEq, _⟩ := cutover
  refine ⟨?_, heldEq.symm ▸ held, belongs⟩
  have pinned : r.policy m = Original := by simp [Runner.policy]
  cases abort
  · rcases route with native | ⟨bound, attached⟩
    · have edge := r.nativeStepAt m _ native (by intro _ impossible; cases impossible)
      rw [pinned] at edge
      exact nativeFinishKeepsRun key row seen current edge.drainEffect
    · have edge := r.nativeStepAt m _ attached (by intro _ impossible; cases impossible)
      rw [pinned] at edge
      exact attachedFinishKeepsRun key row seen current bound edge
  · rcases route with native | ⟨bound, attached⟩
    · have edge := r.nativeStepAt m _ native (by intro _ impossible; cases impossible)
      rw [pinned] at edge
      exact nativeAbortKeepsRun key row seen current edge.drainEffect
    · have edge := r.nativeStepAt m _ attached (by intro _ impossible; cases impossible)
      rw [pinned] at edge
      exact attachedAbortKeepsRun key row seen current bound edge

#print axioms cutoverKeepsRunAndReservation

end Engine.V7.Contracts.Proofs.R9BSilent
