import Engine.Proofs.R9.WorkingModeBirth
import Engine.Proofs.R9.CutoverAttachedFrame
import Engine.Proofs.R9.TerminalLifetime
import Engine.Proofs.Outbox.DrainPhase
import Engine.Proofs.Ownership.ModePhase
import Engine.Proofs.Outbox.GrantStamp
import Engine.Proofs.Outbox.GrantHeld
import Engine.Proofs.Outbox.IssueBasis
import Engine.Proofs.Ownership.ReservationOrigin

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

private theorem nativeFinishBefore {s t : NativeDrain.State} {f g : TimedFleet.State} {p i epoch target}
    (step : NativeDrain.Step s f p (.finishSwitch i epoch target) t g) :
    ∃ old, (s.ledger f i).phase = .draining old target := by
  cases step
  exact ⟨_, by assumption⟩

private theorem nativeAbortBefore {s t : NativeDrain.State} {f g : TimedFleet.State} {p i epoch}
    (step : NativeDrain.Step s f p (.abortSwitch i epoch) t g) :
    ∃ old target, (s.ledger f i).phase = .draining old target := by
  cases step
  exact ⟨_, _, by assumption⟩

private theorem attachedFinishBefore {s t : RuleRunner.State} {p epoch target}
    (step : RuleRunner.Step Original s p (.mode (.finishSwitch epoch target)) t) :
    ∃ old, s.mode.phase = .draining old target := by
  cases step
  cases ‹OpaqueModeDrain.Step _ _ _ _ _›
  exact ⟨_, by assumption⟩

private theorem attachedAbortBefore {s t : RuleRunner.State} {p epoch}
    (step : RuleRunner.Step Original s p (.mode (.abortSwitch epoch)) t) :
    ∃ old target, s.mode.phase = .draining old target := by
  cases step
  cases ‹OpaqueModeDrain.Step _ _ _ _ _›
  exact ⟨_, _, by assumption⟩

private theorem actualConclusion (r : Runner Original) (boot : Boots r) {limits : Limits}
    (config : (r.state 0).native.limits = some limits) (n issue generation : Nat)
    (chosen : Ownership.Concludes (r.state n) (r.event n) issue generation) :
    ∃ epoch old target abort, CutoverConclusion r n issue epoch old target abort ∧
      (if abort then epoch + 1 else epoch) = generation := by
  have configured := (r.configurationIsImmutable n).trans config
  obtain ⟨_, data⟩ := Ownership.certifiedConclusionAt r n issue generation configured chosen
  have pinned : r.policy n = Original := by simp [Runner.policy]
  rcases chosen with ⟨epoch, target, label, rfl⟩ | ⟨epoch, label, rfl⟩ |
    ⟨bound, ⟨epoch, target, label, rfl⟩ | ⟨epoch, label, rfl⟩⟩
  · have step := r.nativeStepAt n _ label (by intro _ bad; cases bad)
    obtain ⟨old, before⟩ := nativeFinishBefore step.drainEffect
    exact ⟨generation, old, target, false, nativeSelectedCutoverRecords r boot n issue generation old target false
      data.owner label before, rfl⟩
  · have step := r.nativeStepAt n _ label (by intro _ bad; cases bad)
    obtain ⟨old, target, before⟩ := nativeAbortBefore step.drainEffect
    exact ⟨epoch, old, target, true, nativeSelectedCutoverRecords r boot n issue epoch old target true
      data.owner label before, rfl⟩
  · have step := r.nativeStepAt n _ label (by intro _ bad; cases bad)
    rw [pinned] at step
    obtain ⟨old, before⟩ := attachedFinishBefore step
    have agrees := step.attachedControlAgreesAtPhaseEdge configured bound rfl
    exact ⟨generation, old, target, false, attachedSelectedCutoverRecords r boot n issue generation old target false
      data.owner bound limits configured label (agrees.1.trans before), rfl⟩
  · have step := r.nativeStepAt n _ label (by intro _ bad; cases bad)
    rw [pinned] at step
    obtain ⟨old, target, before⟩ := attachedAbortBefore step
    have agrees := step.attachedControlAgreesAtPhaseEdge configured bound rfl
    exact ⟨epoch, old, target, true, attachedSelectedCutoverRecords r boot n issue epoch old target true
      data.owner bound limits configured label (agrees.1.trans before), rfl⟩

private theorem exitConcludes {s : RuleRunner.State} {e : RuleRunner.Event} {issue : Nat}
    (exit : Outbox.DrainExitLabel s e issue) : ∃ generation, Ownership.Concludes s e issue generation := by
  rcases exit with ⟨epoch, target, selected⟩ | ⟨epoch, selected⟩ |
    ⟨bound, ⟨epoch, target, selected⟩ | ⟨epoch, selected⟩⟩
  · exact ⟨epoch, Or.inl ⟨epoch, target, selected, rfl⟩⟩
  · exact ⟨epoch + 1, Or.inr (Or.inl ⟨epoch, selected, rfl⟩)⟩
  · exact ⟨epoch, Or.inr (Or.inr ⟨bound, Or.inl ⟨epoch, target, selected, rfl⟩⟩)⟩
  · exact ⟨epoch + 1, Or.inr (Or.inr ⟨bound, Or.inr ⟨epoch, selected, rfl⟩⟩)⟩

private theorem earlierActive {r : Runner Original} {limits : Limits} {owner : Mode}
    (config : (r.state 0).native.limits = some limits) (n issue : Nat)
    (noExit : ¬ Outbox.DrainExitLabel (r.state n) (r.event n) issue)
    (active : ((r.state (n + 1)).native.drain.ledger (timed (r.state (n + 1))) issue).phase = .active owner) :
    ∃ mode, ((r.state n).native.drain.ledger (timed (r.state n)) issue).phase = .active mode := by
  cases phase : ((r.state n).native.drain.ledger (timed (r.state n)) issue).phase with
  | active mode => exact ⟨mode, rfl⟩
  | draining old target =>
    have preserved := Outbox.keepsDrainingThrough r limits config n issue _ old target phase rfl (n + 1)
      (Nat.le_succ _) (by
        intro j lower upper
        have same : j = n := by omega
        subst j
        exact noExit)
    cases active.symm.trans preserved.1

/-- An active legacy row is never a bootstrap convention. Its current
mode generation is the product of an actual covered finish or abort. -/
theorem legacyActiveRowHasActualConclusion (r : Runner Original) (boot : Boots r) {limits : Limits}
    (config : (r.state 0).native.limits = some limits) (n issue : Nat) (row : Issue)
    (known : (world (r.state n)).dispatch.issues issue = some row) (legacy : row.stepless = false)
    (active : ((r.state n).native.drain.ledger (timed (r.state n)) issue).phase = .active .a1) :
    ∃ m < n, ∃ epoch old target abort, CutoverConclusion r m issue epoch old target abort ∧
      (if abort then old else target) = .a1 ∧ (if abort then epoch + 1 else epoch) = row.modeEpoch := by
  induction n generalizing row with
  | zero =>
    obtain ⟨⟨_, _, _, empty⟩, _⟩ := boot
    change (r.state 0).fleet.fleet.engine.world.dispatch.issues issue = some row at known
    rw [empty] at known
    cases known
  | succ n earlier =>
    have configured := (r.configurationIsImmutable n).trans config
    by_cases conclusion : ∃ generation, Ownership.Concludes (r.state n) (r.event n) issue generation
    · obtain ⟨generation, selected⟩ := conclusion
      obtain ⟨epoch, old, target, abort, actual, generationEq⟩ := actualConclusion r boot config n issue generation selected
      obtain ⟨_, witness⟩ := Ownership.certifiedConclusionAt r n issue generation configured selected
      obtain ⟨installedRow, stored, stamped, _⟩ := witness.reflection
      have rowEq := Option.some.inj (known.symm.trans stored)
      subst installedRow
      have latest := actual.2.2.2.2.2.1
      exact ⟨n, Nat.lt_succ_self _, epoch, old, target, abort, actual,
        OpaqueModeDrain.Phase.active.inj (latest.symm.trans active), generationEq.trans stamped.symm⟩
    · cases before : (world (r.state n)).dispatch.issues issue with
      | none => cases legacy.symm.trans (firstIssueRowHasNativeStamp r n issue row before known).1
      | some previous =>
        have stable := Ownership.activeStampStepWithoutConclusion r n issue previous row configured before known active
          (fun generation selected => conclusion ⟨generation, selected⟩)
        obtain ⟨mode, earlierPhase⟩ := earlierActive config n issue (fun label => conclusion (exitConcludes label)) active
        obtain ⟨sameLedger, _⟩ := composedWindow config (.start, 0) mode (by intro _ impossible; cases impossible)
          earlierPhase before known stable.1.symm
        obtain ⟨m, found, epoch, old, target, abort, edge, decider, stamp⟩ :=
          earlier previous before (stable.2.trans legacy) (sameLedger.1.symm.trans active)
        exact ⟨m, Nat.lt_trans found (Nat.lt_succ_self _), epoch, old, target, abort, edge, decider, stamp.trans stable.1⟩

#print axioms legacyActiveRowHasActualConclusion

/-- The working issue is excluded from native start responsibility only
by its own installed legacy generation, not by a bare mode flag. -/
theorem installedLegacyClassifiesWorking (r : Runner Original) (boot : Boots r) {limits : Limits}
    (config : (r.state 0).native.limits = some limits) (n : Nat) (key : EscalationKey)
    (row : Issue) (res : Admission.Reservation) (slot : CutoverRunAt (r.state n) key row.modeEpoch res)
    (known : (world (r.state n)).dispatch.issues key.issue = some row) (legacy : row.stepless = false)
    (active : ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).phase = .active .a1)
    (epoch : ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).epoch = row.modeEpoch) :
    LegacyDeciderOwns r n key := by
  obtain ⟨⟨other, stored, belongs, _⟩, held, resKey⟩ := slot
  cases Option.some.inj (known.symm.trans stored)
  exact ⟨row, res, known, belongs, legacy, held, resKey, active, epoch,
    legacyActiveRowHasActualConclusion r boot config n key.issue row known legacy active⟩

#print axioms installedLegacyClassifiesWorking

/-- The held reservation's actual configured allocation supplies the
initial matching issue and ledger stamps. Ordinary active edges preserve
the match, and a real conclusion installs both halves together. -/
theorem heldReservationActiveModeAligned (r : Runner Original) (boot : Boots r) {limits : Limits}
    (config : (r.state 0).native.limits = some limits) (n : Nat) (res : Admission.Reservation)
    (held : res ∈ (fleet (r.state n)).occupied) (row : Issue) (mode : Mode)
    (known : (world (r.state n)).dispatch.issues res.key.issue = some row)
    (active : ((r.state n).native.drain.ledger (timed (r.state n)) res.key.issue).phase = .active mode) :
    NativeDrain.issueMode row = mode ∧
      ((r.state n).native.drain.ledger (timed (r.state n)) res.key.issue).epoch = row.modeEpoch := by
  have recorded := Outbox.heldReservationHasCanonicalGrant r boot n res held
  obtain ⟨birth, earlier, previous, label, fresh, allocated, found⟩ :=
    Ownership.reservationOrigin r boot n res.id res recorded
  obtain ⟨first, inserted, window⟩ :=
    Outbox.reserveOpensGrantWindow r boot limits config birth res.key.issue res.id previous res label found fresh allocated rfl
  let start := birth + 1
  have steps (d : Nat) : ∀ x owner,
      (world (r.state (start + d))).dispatch.issues res.key.issue = some x →
      ((r.state (start + d)).native.drain.ledger (timed (r.state (start + d))) res.key.issue).phase = .active owner →
      NativeDrain.issueMode x = owner ∧
        ((r.state (start + d)).native.drain.ledger (timed (r.state (start + d))) res.key.issue).epoch = x.modeEpoch := by
    induction d with
    | zero =>
      intro x owner saved phase
      have same := Option.some.inj (inserted.symm.trans saved)
      subst x
      exact ⟨window.mode.trans (OpaqueModeDrain.Phase.active.inj (window.active.symm.trans phase)),
        window.epoch.trans window.rowEpoch.symm⟩
    | succ d past =>
      intro x owner saved phase
      let edge := start + d
      have configured := (r.configurationIsImmutable edge).trans config
      by_cases chosen : ∃ gen, Ownership.Concludes (r.state edge) (r.event edge) res.key.issue gen
      · obtain ⟨gen, selected⟩ := chosen
        obtain ⟨selectedMode, installed⟩ := Ownership.certifiedConclusionAt r edge res.key.issue gen configured selected
        obtain ⟨installedRow, found, stamped, exactMode⟩ := installed.reflection
        have same := Option.some.inj (saved.symm.trans found)
        subst installedRow
        exact ⟨exactMode.trans (OpaqueModeDrain.Phase.active.inj (installed.installed.1.symm.trans phase)),
          installed.installed.2.1.trans stamped.symm⟩
      · obtain ⟨before, oldRow, _⟩ :=
          Outbox.issueRunEpochAdvances r start res.key.issue first inserted edge (by dsimp [edge]; omega)
        obtain ⟨beforeMode, oldPhase⟩ := earlierActive config edge res.key.issue
          (fun exit => chosen (exitConcludes exit)) phase
        obtain ⟨rowMode, rowEpoch⟩ := past before beforeMode oldRow oldPhase
        have stamps := Ownership.activeStampStepWithoutConclusion r edge res.key.issue before x
          configured oldRow saved phase (fun gen selected => chosen ⟨gen, selected⟩)
        obtain ⟨same, sameMode⟩ := composedWindow config (.start, 0) beforeMode (by intro _ impossible; cases impossible)
          oldPhase oldRow saved stamps.1.symm
        have agrees := OpaqueModeDrain.Phase.active.inj ((same.1.trans oldPhase).symm.trans phase)
        exact ⟨sameMode.trans (rowMode.trans agrees), same.2.1.trans (rowEpoch.trans stamps.1)⟩
  obtain ⟨d, atEnd⟩ := Nat.exists_eq_add_of_le (show start ≤ n from earlier)
  subst n
  exact steps d row mode known active

#print axioms heldReservationActiveModeAligned

/-- An active admitted run is either under the native decider or has an
actual installed legacy mode. A draining issue uses a different arm. -/
theorem admittedActiveDeciderClassifies (r : Runner Original) (boot : Boots r) {limits : Limits}
    (config : (r.state 0).native.limits = some limits) (n : Nat) (key : EscalationKey) (row : Issue) (mode : Mode)
    (res : Admission.Reservation) (slot : CutoverRunAt (r.state n) key row.modeEpoch res)
    (known : (world (r.state n)).dispatch.issues key.issue = some row)
    (active : ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).phase = .active mode) :
    RuleRunner.nativeDeciderOwns (r.state n).native.drain (timed (r.state n)) key ∨ LegacyDeciderOwns r n key := by
  obtain ⟨⟨actual, found, identifies, _⟩, held, belongs⟩ := slot
  have same := Option.some.inj (known.symm.trans found)
  subst actual
  have sameIssue := congrArg EscalationKey.issue belongs
  have aligned := heldReservationActiveModeAligned r boot config n res held row mode
    (by rwa [sameIssue]) (by rwa [sameIssue])
  have epoch : ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).epoch = row.modeEpoch := by
    rw [sameIssue] at aligned
    exact aligned.2
  cases mode with
  | a1 =>
    have legacy : row.stepless = false := by
      cases stamp : row.stepless <;> simp [NativeDrain.issueMode, stamp] at aligned ⊢
    exact Or.inr (installedLegacyClassifiesWorking r boot config n key row res
      ⟨⟨row, known, identifies, rfl⟩, held, belongs⟩ known legacy active epoch)
  | a2 =>
    have native : row.stepless = true := by
      cases stamp : row.stepless <;> simp [NativeDrain.issueMode, stamp] at aligned ⊢
    exact Or.inl ⟨row, known, identifies.symm, native, active, epoch⟩

#print axioms admittedActiveDeciderClassifies

end Engine.V7.Contracts.Proofs.R9
