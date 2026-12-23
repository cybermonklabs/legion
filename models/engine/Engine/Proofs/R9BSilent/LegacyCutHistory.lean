import Engine.Proofs.R9BSilent.TypedConclusion
import Engine.Proofs.R9.ModeEpoch

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

private def LegacyCutFrame (s t : RuleRunner.State) : Prop :=
  ∀ i epoch duty, t.native.dutyDrain.legacyWorkerCuts (i, epoch, duty) ≠
    s.native.dutyDrain.legacyWorkerCuts (i, epoch, duty) →
    ∃ row, (world t).dispatch.issues i = some row ∧ row.modeEpoch = epoch + 1

private theorem unchangedLegacyCuts {s t : RuleRunner.State}
    (same : t.native.dutyDrain.legacyWorkerCuts = s.native.dutyDrain.legacyWorkerCuts) : LegacyCutFrame s t :=
  fun _ _ _ h => (h (congrFun same _)).elim

private theorem legacyFenceChangesOnlyScope (s : NativeDutyDrain.State) (f : TimedFleet.State)
    (i epoch query era : Nat) (old : Mode) (duty : NativeDuties.Duty)
    (changed : (s.fence f i old epoch).legacyWorkerCuts (query, era, duty) ≠ s.legacyWorkerCuts (query, era, duty)) :
    query = i ∧ era = epoch := by
  cases old with
  | a2 => exact (changed rfl).elim
  | a1 =>
    by_cases same : query = i ∧ era = epoch
    · exact same
    · exact (changed (by simp [NativeDutyDrain.State.fence, same])).elim

private theorem attachedLegacyCutFrame {s t : RuleRunner.State} {p e limits}
    (step : RuleRunner.Step Original s p (.mode e) t) (configured : s.native.limits = some limits) :
    LegacyCutFrame s t := by
  cases step
  expose_names
  cases move <;> try exact unchangedLegacyCuts rfl
  case fence =>
    expose_names
    intro query era duty changed
    have cut : (s.native.dutyDrain.fence s.fleet issue old s.mode.epoch).legacyWorkerCuts (query, era, duty) ≠
        s.native.dutyDrain.legacyWorkerCuts (query, era, duty) := by
      simpa [Original, RuleRunner.Rules.afterAttachedDutyDrain, RuleRunner.Rules.afterDutyDrain,
        active, configured] using changed
    obtain ⟨rfl, rfl⟩ := legacyFenceChangesOnlyScope _ _ _ _ _ _ _ cut
    obtain ⟨row, found, _, _⟩ := observes
    refine ⟨{ row with modeEpoch := s.mode.epoch+1, stepless := false }, ?_, rfl⟩
    change put (world s).dispatch.issues issue (((world s).dispatch.issues issue).map _) issue = _
    simp [found, put, RuleRunner.modeIsA2, OpaqueModeDrain.State.fence]
  case finishSwitch =>
    expose_names
    exact unchangedLegacyCuts (by simp [Original, RuleRunner.Rules.afterAttachedDutyDrain, RuleRunner.Rules.afterDutyDrain,
      NativeDutyDrain.State.installWorkerNudges, NativeDutyDrain.State.conclude, configured, draining])
  case abortSwitch =>
    expose_names
    exact unchangedLegacyCuts (by simp [Original, RuleRunner.Rules.afterAttachedDutyDrain, RuleRunner.Rules.afterDutyDrain,
      NativeDutyDrain.State.installWorkerNudges, NativeDutyDrain.State.conclude, configured, draining])

private theorem nativeLegacyCutFrame {s t : RuleRunner.State} {p e limits}
    (step : RuleRunner.Step Original s p (.drain e) t) (configured : s.native.limits = some limits) :
    LegacyCutFrame s t := by
  cases step
  expose_names
  cases move <;> try exact unchangedLegacyCuts rfl
  case fence =>
    expose_names
    cases identified
    intro query era duty changed
    have cut : (s.native.dutyDrain.fence s.fleet issue old x.modeEpoch).legacyWorkerCuts (query, era, duty) ≠
        s.native.dutyDrain.legacyWorkerCuts (query, era, duty) := by
      simpa [Original, RuleRunner.Rules.afterNativeDutyDrain, RuleRunner.Rules.afterDutyDrain,
        active, epoch, configured] using changed
    obtain ⟨rfl, rfl⟩ := legacyFenceChangesOnlyScope _ _ _ _ _ _ _ cut
    exact ⟨{ x with modeEpoch := x.modeEpoch+1, stepless := decide (old = .a2) },
      by simp [NativeDrain.reflect, NativeDrain.world, put], rfl⟩
  case finishSwitch | abortSwitch =>
    expose_names
    cases identified
    exact unchangedLegacyCuts (by simp [Original, RuleRunner.Rules.afterNativeDutyDrain, RuleRunner.Rules.afterDutyDrain,
      NativeDutyDrain.State.installWorkerNudges, NativeDutyDrain.State.conclude, configured, draining])
  case transfer =>
    expose_names
    cases identified
    exact unchangedLegacyCuts (by simp [Original, RuleRunner.Rules.afterNativeDutyDrain,
      NativeDutyDrain.State.inherit, configured])
  case cancelWorkerReservation =>
    expose_names
    cases identified
    cases successor <;> cases saved : source.nudge <;> exact unchangedLegacyCuts (by
      simp [Original, RuleRunner.Rules.afterNativeDutyDrain, NativeDutyDrain.State.inherit,
        NativeDutyDrain.State.seedWorkerNudge, configured, saved])

private theorem composedLegacyCutFrame {s t : RuleRunner.State} {p e limits}
    (step : RuleRunner.Step Original s p e t) (configured : s.native.limits = some limits) : LegacyCutFrame s t := by
  by_cases native : ∃ event, e = .drain event
  · obtain ⟨event, rfl⟩ := native
    exact nativeLegacyCutFrame step configured
  by_cases attached : ∃ event, e = .mode event
  · obtain ⟨event, rfl⟩ := attached
    exact attachedLegacyCutFrame step configured
  cases step <;> try exact unchangedLegacyCuts rfl
  case mode => exact (attached ⟨_, rfl⟩).elim
  case drain => exact (native ⟨_, rfl⟩).elim
  case dutyDrain => expose_names; cases kind : disposition.conclusion <;>
    exact unchangedLegacyCuts (by simp [NativeDutyDrain.State.record, kind])
  case gap => unfold RuleRunner.NativeState.captureGap; split <;>
    first | exact unchangedLegacyCuts rfl | (cases ‹GapControls.Event› <;> exact unchangedLegacyCuts rfl)
  case ingress => cases ‹RuleRunner.Ingress› <;> exact unchangedLegacyCuts rfl
  case releaseEndInput => unfold RuleRunner.NativeState.recordReleaseEnd; split <;> exact unchangedLegacyCuts rfl

/-- A legacy carry snapshot can be present only after its actual issue's
fence advanced the mode generation. It cannot seed a brand-new A2 cut. -/
theorem legacyCutHasOlderModeEpoch (r : Runner Original) (boot : Boots r) (limits : Limits)
    (initial : (r.state 0).native.limits = some limits) (n i epoch : Nat) (duty : NativeDuties.Duty)
    (record : NativeDutyDrain.InheritedWorkerNudge)
    (present : (r.state n).native.dutyDrain.legacyWorkerCuts (i, epoch, duty) = some record) :
    ∃ row, (world (r.state n)).dispatch.issues i = some row ∧ epoch < row.modeEpoch := by
  induction n with
  | zero =>
    obtain ⟨_,_,_,_,_, blank⟩ := boot
    rw [blank] at present
    cases present
  | succ n prior =>
    by_cases same : (r.state n).native.dutyDrain.legacyWorkerCuts (i, epoch, duty) = some record
    · obtain ⟨before, found, older⟩ := prior same
      obtain ⟨row, visible, later⟩ := R9.issueModeEpochNeverBackwards r limits initial n i before found (n+1) (Nat.le_succ _)
      exact ⟨row, visible, Nat.lt_of_lt_of_le older later⟩
    · have changed : (r.state (n+1)).native.dutyDrain.legacyWorkerCuts (i, epoch, duty) ≠
          (r.state n).native.dutyDrain.legacyWorkerCuts (i, epoch, duty) := fun eq => same (eq.symm.trans present)
      cases sender : r.senderEvent n with
      | some a => exact (changed (congrArg (fun s => s.native.dutyDrain.legacyWorkerCuts (i, epoch, duty))
          ((r.senderMoveAt n a).mp sender).2.1)).elim
      | none =>
        have valid := r.valid n
        rw [sender] at valid
        have actual : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n+1)) :=
          by simpa only [Runner.policy, ite_self] using valid.1
        obtain ⟨row, found, bumped⟩ := composedLegacyCutFrame actual
          ((r.configurationIsImmutable n).trans initial) i epoch duty changed
        exact ⟨row, found, by omega⟩

#print axioms legacyCutHasOlderModeEpoch

end Engine.V7.Contracts.Proofs.R9BSilent
