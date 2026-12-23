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
    cases e <;> try rfl
    case fence | finishSwitch | abortSwitch => exact rulesKeepFrozenMarker _ _ _ _ _
    case transfer =>
      cases move
      cases identified
      simp [RuleRunner.Rules.afterNativeDutyDrain, NativeDutyDrain.State.inherit] <;> split <;> rfl
    case cancelWorkerReservation owner attempt source successor =>
      cases move
      cases identified
      cases successor <;> cases stamp : source.nudge <;>
        simp [RuleRunner.Rules.afterNativeDutyDrain, NativeDutyDrain.State.inherit,
          NativeDutyDrain.State.seedWorkerNudge, stamp]
  case dutyDrain =>
    expose_names
    cases conclusion : disposition.conclusion <;> simp [NativeDutyDrain.State.record, conclusion]
  case gap =>
    unfold RuleRunner.NativeState.captureGap
    split
    · rfl
    · cases ‹GapControls.Event› <;> rfl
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
  | succ k prior =>
    cases transport : r.senderEvent k with
    | some a => rwa [((r.senderMoveAt k a).mp transport).2.1]
    | none => exact (congrFun (nativeMarkerFrame (composedNativeAt r k transport)) (issue, epoch)).trans prior

private theorem snapshotAtFence (s : NativeDutyDrain.State) (f : TimedFleet.State) (issue epoch : Nat)
    (empty : Outbox.TypedEmpty s issue epoch) (duty : NativeDuties.Duty) :
    (s.fence f issue .a2 epoch).snapshots (issue, epoch, duty) = NativeDutyDrain.eligible f issue duty := by
  simp [NativeDutyDrain.State.fence, (empty duty).1]

/-- At the actual native or attached fence of a previously active A2 issue,
this old era's first snapshot is exactly the eligible source table. -/
theorem typedSnapshotAtWorkFence (r : Runner Original) (boot : Boots r) (limits : Limits)
    (config : ∀ k, (r.state k).native.limits = some limits) (fence issue epoch : Nat)
    (row : Issue) (seen : (world (r.state fence)).dispatch.issues issue = some row) (rowEpoch : row.modeEpoch = epoch)
    (active : ((r.state fence).native.drain.ledger (timed (r.state fence)) issue).phase = .active .a2)
    (stamped : ((r.state fence).native.drain.ledger (timed (r.state fence)) issue).epoch = epoch)
    (fenced : Outbox.FenceLabel (r.state fence) (r.event fence) issue .a1) (duty : NativeDuties.Duty) :
    (r.state (fence + 1)).native.dutyDrain.snapshots (issue, epoch, duty) =
      NativeDutyDrain.eligible (timed (r.state fence)) issue duty := by
  have blank := Outbox.typedRowsBeforeOldEpoch r boot limits config fence issue epoch (fun other known => by
    have same := Option.some.inj (known.symm.trans seen)
    subst other
    rw [rowEpoch]
    exact Nat.le_refl _)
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

/-- Every sample of one draining window reads the same frozen typed source
table; unrelated fences and actual disposition writes do not add sources. -/
theorem typedSnapshotStaysInDrain (r : Runner Original) (limits : Limits)
    (configured : ∀ k, (r.state k).native.limits = some limits)
    (start issue epoch : Nat) (old target : Mode)
    (draining : ∀ k ≥ start, ((r.state k).native.drain.ledger (timed (r.state k)) issue).phase = .draining old target) :
    ∀ m ≥ start, ∀ duty, (r.state m).native.dutyDrain.snapshots (issue, epoch, duty) =
      (r.state start).native.dutyDrain.snapshots (issue, epoch, duty) := by
  intro m lower duty
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le lower
  clear lower
  induction k with
  | zero => rfl
  | succ k prior =>
    let j := start + k
    change (r.state (j + 1)).native.dutyDrain.snapshots (issue, epoch, duty) = _
    cases sender : r.senderEvent j with
    | some a => rwa [((r.senderMoveAt j a).mp sender).2.1]
    | none =>
      have actual := composedNativeAt r j sender
      cases Outbox.typedChange actual (configured j) with
      | stable snapshots _ => exact (congrFun snapshots _).trans prior
      | record owner generation selected record _ wrote =>
        rw [wrote]
        cases conclusion : record.conclusion <;> simpa [NativeDutyDrain.State.record, conclusion] using prior
      | fence owner previous into row after label visible next stamped wrote =>
        by_cases same : issue = owner
        · subst owner
          obtain ⟨_, active⟩ := Outbox.fenceRequiresActive r j issue into (configured j) label
          have phase := draining j (Nat.le_add_right ..)
          cases phase.symm.trans active
        · rw [wrote]
          cases previous <;> simpa [NativeDutyDrain.State.fence, same] using prior

/-- An exact proposal cannot create a new obligation in the old fence
scope. Only a captured snapshot can receive a proposal in Original. -/
theorem typedProposalHasSnapshot (r : Runner Original) (boot : Boots r) (limits : Limits)
    (configured : ∀ k, (r.state k).native.limits = some limits) (n issue epoch : Nat)
    (duty : NativeDuties.Duty) (record : NativeDutyDrain.Disposition)
    (proposal : (r.state n).native.dutyDrain.proposals (issue, epoch, duty) = some record) :
    ∃ debt, (r.state n).native.dutyDrain.snapshots (issue, epoch, duty) = some debt := by
  induction n with
  | zero =>
    obtain ⟨_, _, _, _, _, blank⟩ := boot
    rw [blank] at proposal
    cases proposal
  | succ n prior =>
    cases sender : r.senderEvent n with
    | some a =>
      rw [((r.senderMoveAt n a).mp sender).2.1] at proposal ⊢
      exact prior proposal
    | none =>
      cases Outbox.typedChange (composedNativeAt r n sender) (configured n) with
      | stable snapshots proposals =>
        rw [snapshots]
        exact prior ((congrFun proposals _).symm.trans proposal)
      | fence owner old target row after _ _ _ _ written =>
        rw [written] at proposal ⊢
        obtain ⟨debt, found⟩ := prior (by cases old <;> exact proposal)
        cases old with
        | a1 => exact ⟨debt, found⟩
        | a2 =>
          by_cases same : issue = owner ∧ epoch = row.modeEpoch
          · obtain ⟨eqIssue, eqEpoch⟩ := same
            subst issue epoch
            cases eligible : NativeDutyDrain.eligible (r.state n).fleet owner duty with
            | none => exact ⟨debt, by simp [NativeDutyDrain.State.fence, eligible, found]⟩
            | some newDebt => exact ⟨newDebt, by simp [NativeDutyDrain.State.fence, eligible]⟩
          · exact ⟨debt, by simp [NativeDutyDrain.State.fence, same, found]⟩
      | record owner generation selected next allowed wrote =>
        rw [wrote] at proposal ⊢
        cases kind : next.conclusion with
        | handled | cancelled =>
          obtain ⟨d, found⟩ := prior (by simpa [NativeDutyDrain.State.record, kind] using proposal)
          exact ⟨d, by simpa [NativeDutyDrain.State.record, kind] using found⟩
        | carry =>
          by_cases exactAddress : (issue, epoch, duty) = (owner, generation, selected)
          · obtain ⟨a, rest⟩ := Prod.mk.inj exactAddress
            obtain ⟨b, c⟩ := Prod.mk.inj rest
            subst owner generation selected
            obtain ⟨_, _, _, _, _, _, fresh | ⟨_, _, _, notCarry, _⟩⟩ := allowed
            · obtain ⟨_, law⟩ := fresh
              obtain ⟨d, found, _, _⟩ := NativeDutyDrain.State.carriedClock law kind
              rw [NativeDutyDrain.State.frozenCut (bootedTypedCutIsFrozen r boot n issue epoch)] at found
              exact ⟨d, by simpa [NativeDutyDrain.State.record, kind] using found⟩
            · exact (notCarry kind).elim
          · obtain ⟨d, found⟩ := prior (by
              simpa [NativeDutyDrain.State.record, kind, put, exactAddress] using proposal)
            exact ⟨d, by simpa [NativeDutyDrain.State.record, kind] using found⟩

#print axioms typedSnapshotStaysInDrain
#print axioms typedProposalHasSnapshot
#print axioms bootedTypedCutIsFrozen
#print axioms typedSnapshotAtWorkFence

end Engine.V7.Contracts.Proofs.R9BSilent
