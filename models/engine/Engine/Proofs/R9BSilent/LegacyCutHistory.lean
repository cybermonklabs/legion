import Engine.Proofs.R9BSilent.TypedConclusion
import Engine.Proofs.R9.ModeEpoch

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

private def LegacyCutFrame (s t : RuleRunner.State) : Prop :=
  ∀ i epoch duty, t.native.dutyDrain.legacyWorkerCuts (i, epoch, duty) ≠
    s.native.dutyDrain.legacyWorkerCuts (i, epoch, duty) →
    (∃ row, (world s).dispatch.issues i = some row ∧ row.modeEpoch = epoch) ∧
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
    obtain ⟨sameIssue, sameEra⟩ := legacyFenceChangesOnlyScope _ _ _ _ _ _ _ _ cut
    subst query era
    obtain ⟨row, found, stamp, _⟩ := observes
    refine ⟨⟨row, found, stamp⟩, { row with modeEpoch := s.mode.epoch+1, stepless := false }, ?_, rfl⟩
    change put (world s).dispatch.issues issue (((world s).dispatch.issues issue).map _) issue = _
    simp [found, put, RuleRunner.modeIsA2, OpaqueModeDrain.State.fence]
  case finishSwitch =>
    expose_names
    exact unchangedLegacyCuts (by simp [RuleRunner.Rules.afterAttachedDutyDrain, RuleRunner.Rules.afterDutyDrain,
      NativeDutyDrain.State.installWorkerNudges, NativeDutyDrain.State.conclude, configured, draining])
  case abortSwitch =>
    expose_names
    exact unchangedLegacyCuts (by simp [RuleRunner.Rules.afterAttachedDutyDrain, RuleRunner.Rules.afterDutyDrain,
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
    obtain ⟨sameIssue, sameEra⟩ := legacyFenceChangesOnlyScope _ _ _ _ _ _ _ _ cut
    subst query era
    exact ⟨⟨x, found, rfl⟩, { x with modeEpoch := x.modeEpoch+1, stepless := decide (old = .a2) },
      by simp [NativeDrain.reflect, NativeDrain.world, put], rfl⟩
  case finishSwitch | abortSwitch =>
    expose_names
    cases identified
    exact unchangedLegacyCuts (by simp [RuleRunner.Rules.afterNativeDutyDrain, RuleRunner.Rules.afterDutyDrain,
      NativeDutyDrain.State.installWorkerNudges, NativeDutyDrain.State.conclude, configured, draining])
  case transfer =>
    expose_names
    cases identified
    exact unchangedLegacyCuts (by simp [RuleRunner.Rules.afterNativeDutyDrain,
      NativeDutyDrain.State.inherit, configured])
  case cancelWorkerReservation =>
    expose_names
    cases identified
    cases successor <;> cases saved : source.nudge <;> exact unchangedLegacyCuts (by
      simp [RuleRunner.Rules.afterNativeDutyDrain, NativeDutyDrain.State.inherit,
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
        obtain ⟨_, row, found, bumped⟩ := composedLegacyCutFrame actual
          ((r.configurationIsImmutable n).trans initial) i epoch duty changed
        exact ⟨row, found, by omega⟩

#print axioms legacyCutHasOlderModeEpoch

/-- Once the issue has entered a later epoch, its earlier legacy cut
cannot be rewritten by another fence or by another issue's transition. -/
theorem legacyCutsStayThroughLaterEpoch (r : Runner Original) (limits : Limits)
    (configured : ∀ n, (r.state n).native.limits = some limits)
    (start finish issue epoch : Nat) (duty : NativeDuties.Duty) (later : start ≤ finish)
    (present : ∀ n, start ≤ n → n < finish →
      ∃ row, (world (r.state n)).dispatch.issues issue = some row ∧ epoch < row.modeEpoch) :
    (r.state finish).native.dutyDrain.legacyWorkerCuts (issue, epoch, duty) =
      (r.state start).native.dutyDrain.legacyWorkerCuts (issue, epoch, duty) := by
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction k with
  | zero => rfl
  | succ k ih =>
    have earlier := ih (fun m lower upper => present m lower (by omega))
    have same : (r.state (start+k+1)).native.dutyDrain.legacyWorkerCuts (issue, epoch, duty) =
        (r.state (start+k)).native.dutyDrain.legacyWorkerCuts (issue, epoch, duty) := by
      cases sender : r.senderEvent (start+k) with
      | some a => rw [((r.senderMoveAt (start+k) a).mp sender).2.1]
      | none =>
        have valid := r.valid (start+k)
        rw [sender] at valid
        have actual : RuleRunner.Step Original (r.state (start+k)) (r.owner (start+k))
            (r.event (start+k)) (r.state (start+k+1)) := by simpa only [Runner.policy, ite_self] using valid.1
        apply Classical.byContradiction
        intro different
        obtain ⟨⟨before, seen, stamp⟩, _⟩ := composedLegacyCutFrame actual (configured _) issue epoch duty different
        obtain ⟨row, found, older⟩ := present (start+k) (by omega) (by omega)
        have equal := Option.some.inj (seen.symm.trans found)
        subst before
        omega
    exact same.trans earlier

/-- The exact todo row cannot have a live inherited debt. A legacy fence
therefore creates no entry at any fresh address of this cut. -/
theorem todoLegacyFenceCutEmpty (s : NativeDutyDrain.State) (f : TimedFleet.State)
    (issue epoch : Nat) (duty : NativeDuties.Duty) (row : Issue)
    (found : (NativeDuties.world f).dispatch.issues issue = some row) (todo : row.row.status = .todo)
    (empty : s.legacyWorkerCuts (issue, epoch, duty) = none) :
    (s.fence f issue .a1 epoch).legacyWorkerCuts (issue, epoch, duty) = none := by
  cases duty with
  | work id =>
    let keep := fun entry : NativeDutyDrain.InheritedWorkerNudge =>
      let source := entry.source.clock
      let w := NativeDuties.world f
      decide (entry.installed = some epoch) &&
        (decide (source.key.issue = issue ∧ NativeDutyDrain.source f (.work id) =
          some ⟨source.key, source.since, source.deadline, none⟩ ∧ w.dispatch.decided id = none) &&
          (w.dispatch.issues issue).any (fun (row : Issue) =>
            letI : Decidable row.active := by unfold Issue.active; infer_instance
            decide (row.key issue = source.key ∧ row.active)))
    have changeAt : (s.fence f issue .a1 epoch).legacyWorkerCuts (issue, epoch, .work id) =
        (s.legacyWorkerCuts (issue, epoch, .work id)).orElse (fun _ => (s.workerNudges (issue, id)).filter keep) := by
      simp only [NativeDutyDrain.State.fence, if_pos (And.intro rfl rfl)] <;> rfl
    rw [changeAt, empty]
    cases s.workerNudges (issue, id) <;> simp [keep, found, todo, Issue.active]
  | refusal _ | parent _ => simp [NativeDutyDrain.State.fence, empty]

#print axioms legacyCutsStayThroughLaterEpoch
#print axioms todoLegacyFenceCutEmpty

/-- A real A1 fence of a todo row creates no legacy worker debt, and the
old cut stays empty throughout the addressed subsequent drain. -/
theorem todoLegacyDrainIsCovered (r : Runner Original) (boot : Boots r) (limits : Limits)
    (config : ∀ n, (r.state n).native.limits = some limits) (fence issue : Nat) (target : Mode)
    (row : Issue) (found : (world (r.state fence)).dispatch.issues issue = some row)
    (todo : row.row.status = .todo) (selected : IssueFenceAt r issue row.modeEpoch fence .a1 target)
    (rows : ∀ m ≥ fence+1, ∃ next, (world (r.state m)).dispatch.issues issue = some next ∧ next.modeEpoch = row.modeEpoch+1) :
    ∀ m ≥ fence+1, (r.state m).native.dutyDrain.covered (timed (r.state m)) issue .a1 row.modeEpoch := by
  obtain ⟨active, epoch, route⟩ := selected
  have original : r.policy fence = Original := by simp [Runner.policy]
  have wrote : (r.state (fence+1)).native.dutyDrain = (r.state fence).native.dutyDrain.fence
      (timed (r.state fence)) issue .a1 row.modeEpoch := by
    rcases route with native | ⟨bound, attached⟩
    · have actual := r.nativeStepAt fence _ native (by intro _ impossible; cases impossible)
      rw [original] at actual
      rw [nativeDutyWrite (issue := issue) rfl actual]
      simp [Original, RuleRunner.Rules.afterNativeDutyDrain, RuleRunner.Rules.afterDutyDrain, config, active, epoch]
    · have actual := r.nativeStepAt fence _ attached (by intro _ impossible; cases impossible)
      rw [original] at actual
      have aligned := actual.attachedControlAgreesAtPhaseEdge (config fence) bound rfl
      rw [attachedDutyWrite bound actual]
      simp [Original, RuleRunner.Rules.afterAttachedDutyDrain, RuleRunner.Rules.afterDutyDrain, config,
        aligned.1.symm.trans active, aligned.2.1.symm.trans epoch]
  intro m after duty entry present
  have blank : (r.state fence).native.dutyDrain.legacyWorkerCuts (issue, row.modeEpoch, duty) = none := by
    cases saved : (r.state fence).native.dutyDrain.legacyWorkerCuts (issue, row.modeEpoch, duty) with
    | none => rfl
    | some record =>
      obtain ⟨other, visible, older⟩ := legacyCutHasOlderModeEpoch r boot limits (config 0) fence issue row.modeEpoch duty record saved
      have same := Option.some.inj (visible.symm.trans found)
      subst other
      exact (Nat.lt_irrefl _ older).elim
  have empty := todoLegacyFenceCutEmpty (r.state fence).native.dutyDrain (timed (r.state fence))
    issue row.modeEpoch duty row found todo blank
  have stays := legacyCutsStayThroughLaterEpoch r limits config (fence+1) m issue row.modeEpoch duty after (by
    intro k later _
    obtain ⟨other, visible, stamp⟩ := rows k later
    exact ⟨other, visible, by omega⟩)
  rw [stays, wrote, empty] at present
  cases present

#print axioms todoLegacyDrainIsCovered

end Engine.V7.Contracts.Proofs.R9BSilent
