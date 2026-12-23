import Engine.Proofs.R9BSilent.DrainProgress
import Engine.Proofs.R9BSilent.WorkDrainResolution

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

private theorem nativeDutyWrite {s t : RuleRunner.State} {p event issue}
    (scope : event.cutoverIssue = some issue)
    (actual : RuleRunner.Step Original s p (.drain event) t) :
    t.native.dutyDrain = Original.afterNativeDutyDrain s issue t.fleet event := by
  cases actual
  expose_names
  have same := Option.some.inj (scope.symm.trans identified)
  subst issue
  rfl

private theorem attachedDutyWrite {s t : RuleRunner.State} {p event issue}
    (scope : s.modeIssue = some issue)
    (actual : RuleRunner.Step Original s p (.mode event) t) :
    t.native.dutyDrain = Original.afterAttachedDutyDrain s issue event := by
  cases actual
  expose_names
  have same := Option.some.inj (scope.symm.trans bound)
  subst issue
  rfl

/-- Both phase writers close the same frozen A2 duty cut. This reads the
actual sidecar write, using the configured mode mirror only on its own route. -/
theorem cutoverWritesTypedConclusion (r : Runner Original) (m issue generation : Nat)
    (target : Mode) (abort : Bool) (limits : Limits)
    (configured : (r.state m).native.limits = some limits)
    (conclusion : CutoverConclusion r m issue generation .a2 target abort) :
    (r.state (m + 1)).native.dutyDrain = (r.state m).native.dutyDrain.conclude (timed (r.state m))
      issue .a2 (generation - 1) (if abort then .a2 else target) (if abort then generation + 1 else generation) := by
  obtain ⟨_, route, phase, epoch, _⟩ := conclusion
  have pinned : r.policy m = Original := by simp [Runner.policy]
  rcases route with native | ⟨bound, mirrored⟩
  · have actual := r.nativeStepAt m _ native (by intro _ impossible; cases impossible)
    rw [pinned] at actual
    have scope : (if abort then NativeDrain.Event.abortSwitch issue generation
        else .finishSwitch issue generation target).cutoverIssue = some issue := by cases abort <;> rfl
    rw [nativeDutyWrite scope actual]
    cases abort <;> simp [Original, RuleRunner.Rules.afterNativeDutyDrain,
      RuleRunner.Rules.afterDutyDrain, phase, epoch, configured]
  · have actual := r.nativeStepAt m _ mirrored (by intro _ impossible; cases impossible)
    rw [pinned] at actual
    have mirrors : NativeDrain.mirrorsControl (if abort then .abortSwitch generation
        else .finishSwitch generation target) = true := by cases abort <;> rfl
    have aligned := actual.attachedControlAgreesAtPhaseEdge configured bound mirrors
    have opaquePhase := aligned.1.symm.trans phase
    have opaqueEpoch := aligned.2.1.symm.trans epoch
    rw [attachedDutyWrite bound actual]
    cases abort <;> simp [Original, RuleRunner.Rules.afterAttachedDutyDrain,
      RuleRunner.Rules.afterDutyDrain, opaquePhase, opaqueEpoch, configured]

/-- At a selected CAS, an exact carried work proposal installs the same
clock and nudge on the same address. This applies to both finish and abort. -/
theorem selectedCutoverInstallsWorkSuccessor (r : Runner Original) (m issue epoch id : Nat)
    (target : Mode) (abort : Bool) (limits : Limits) (debt : NativeDutyDrain.Debt)
    (configured : (r.state m).native.limits = some limits)
    (conclusion : CutoverConclusion r m issue (epoch + 1) .a2 target abort)
    (noFinal : (r.state m).native.dutyDrain.dispositions (issue, epoch, .work id) = none)
    (noSuccessor : (r.state m).native.dutyDrain.successors (issue, epoch, .work id) = none)
    (proposal : (r.state m).native.dutyDrain.proposals (issue, epoch, .work id) = some ⟨debt, .carry⟩)
    (pending : (world (r.state m)).dispatch.decided id = none)
    (live : ∀ row, (world (r.state m)).dispatch.issues debt.key.issue = some row →
      row.key debt.key.issue = debt.key ∧ row.closed ≠ some debt.key ∧
        ∀ stop, row.stopped = some stop → stop.stopped ≠ debt.key)
    (current : NativeDutyDrain.eligible (timed (r.state m)) issue (.work id) = some debt) :
    (r.state (m + 1)).native.dutyDrain.successors (issue, epoch, .work id) =
      some ⟨debt, if abort then .a2 else target, if abort then epoch + 2 else epoch + 1⟩ := by
  rw [cutoverWritesTypedConclusion r m issue (epoch + 1) target abort limits configured conclusion]
  rw [Nat.add_sub_cancel]
  exact exactWorkSuccessor _ _ _ _ _ _ _ _ noFinal noSuccessor proposal pending live current

#print axioms cutoverWritesTypedConclusion
#print axioms selectedCutoverInstallsWorkSuccessor

end Engine.V7.Contracts.Proofs.R9BSilent
