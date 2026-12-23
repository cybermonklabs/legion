import Engine.Proofs.Outbox.TodoDrainCoverage
import Engine.Proofs.R9.TypedDrainSupport
import Engine.Proofs.R9BSilent.TypedConclusion

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

private theorem rulesKeepFrozenMarker (s : RuleRunner.State) (issue epoch : Nat)
    (phase : OpaqueModeDrain.Phase) (action : Option (Option Mode)) :
    (Original.afterDutyDrain s issue phase epoch action).growingCuts = s.native.dutyDrain.growingCuts := by
  unfold RuleRunner.Rules.afterDutyDrain
  split
  · rfl
  · cases phase with
    | active old => cases old <;> cases action with
      | none => rfl
      | some action => cases action <;> rfl
    | draining old target => cases old <;> cases action with
      | none => rfl
      | some action => cases action <;> rfl

private theorem nativeMarkerFrame {s t : RuleRunner.State} {p event}
    (move : RuleRunner.Step Original s p event t) :
    t.native.dutyDrain.growingCuts = s.native.dutyDrain.growingCuts := by
  cases move <;> try rfl
  case mode =>
    expose_names
    cases e <;> first | rfl | exact rulesKeepFrozenMarker _ _ _ _ _
  case drain =>
    expose_names
    cases e <;> first | rfl | exact rulesKeepFrozenMarker _ _ _ _ _
    case transfer => unfold RuleRunner.Rules.afterNativeDutyDrain; split <;> rfl
  case dutyDrain => expose_names; cases disposition.conclusion <;> rfl
  case ingress => cases ‹RuleRunner.Ingress› <;> rfl
  case releaseEndInput => unfold RuleRunner.NativeState.recordReleaseEnd; split <;> rfl

private theorem composedNativeAt (r : Runner Original) (k : Nat) (localEdge : r.senderEvent k = none) :
    RuleRunner.Step Original (r.state k) (r.owner k) (r.event k) (r.state (k+1)) := by
  have valid := r.valid k
  rw [localEdge] at valid
  simpa only [Runner.policy, ite_self] using valid.1

/-- No Original edge can select the growing-cut policy. -/
theorem bootedTypedCutIsFrozen (r : Runner Original) (boot : Boots r) (n issue epoch : Nat) :
    (r.state n).native.dutyDrain.growingCuts (issue, epoch) = none := by
  induction n with
  | zero =>
    obtain ⟨_, _, _, _, _, blank⟩ := boot
    rw [blank]
    rfl
  | succ k prior =>
    cases transport : r.senderEvent k with
    | some a => rwa [((r.senderMoveAt k a).mp transport).2.1]
    | none => exact (congrFun (nativeMarkerFrame (composedNativeAt r k transport)) (issue, epoch)).trans prior

private theorem snapshotAtFence (s : NativeDutyDrain.State) (f : TimedFleet.State) (issue epoch : Nat)
    (empty : Outbox.TypedEmpty s issue epoch) (duty : DutyId) :
    (s.fence f issue .a2 epoch).snapshots (issue, epoch, duty.native) = NativeDutyDrain.eligible f issue duty.native := by
  simp [NativeDutyDrain.State.fence, (empty duty.native).1]

/-- At the actual native or attached fence of a previously active A2 issue,
this old era's first snapshot is exactly the eligible source table. -/
theorem typedSnapshotAtWorkFence (r : Runner Original) (boot : Boots r) (limits : Limits)
    (config : ∀ k, (r.state k).native.limits = some limits) (fence issue epoch : Nat)
    (row : Issue) (seen : (world (r.state fence)).dispatch.issues issue = some row) (rowEpoch : row.modeEpoch = epoch)
    (active : ((r.state fence).native.drain.ledger (timed (r.state fence)) issue).phase = .active .a2)
    (stamped : ((r.state fence).native.drain.ledger (timed (r.state fence)) issue).epoch = epoch)
    (fenced : Outbox.FenceLabel (r.state fence) (r.event fence) issue .a1) (duty : DutyId) :
    (r.state (fence + 1)).native.dutyDrain.snapshots (issue, epoch, duty.native) =
      NativeDutyDrain.eligible (timed (r.state fence)) issue duty.native := by
  have blank := Outbox.typedRowsBeforeOldEpoch r boot limits config fence issue epoch (fun other known => by
    have same := Option.some.inj (known.symm.trans seen)
    subst other
    rw [rowEpoch])
  rw [← snapshotAtFence (r.state fence).native.dutyDrain (timed (r.state fence)) issue epoch blank duty]
  have original : r.policy fence = Original := by simp [Runner.policy]
  have writes : (r.state (fence + 1)).native.dutyDrain = (r.state fence).native.dutyDrain.fence
      (timed (r.state fence)) issue .a2 epoch := by
    rcases fenced with native | ⟨bound, attached⟩
    · have move := r.nativeStepAt fence _ native (by intro _ impossible; cases impossible)
      rw [original] at move
      have frame := nativeDutyWrite (issue := issue) rfl move
      rw [frame]
      simp [Original, RuleRunner.Rules.afterNativeDutyDrain, RuleRunner.Rules.afterDutyDrain, active, stamped, config]
    · have move := r.nativeStepAt fence _ attached (by intro _ impossible; cases impossible)
      rw [original] at move
      have aligned := move.attachedControlAgreesAtPhaseEdge (config fence) bound rfl
      have opaquePhase := aligned.1.symm.trans active
      have opaqueEpoch := aligned.2.1.symm.trans stamped
      have frame := attachedDutyWrite bound move
      rw [frame]
      simp [Original, RuleRunner.Rules.afterAttachedDutyDrain, RuleRunner.Rules.afterDutyDrain,
        opaquePhase, opaqueEpoch, config]
  rw [writes]

#print axioms bootedTypedCutIsFrozen
#print axioms typedSnapshotAtWorkFence

end Engine.V7.Contracts.Proofs.R9BSilent
