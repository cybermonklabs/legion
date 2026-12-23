import Engine.Proofs.R9BSilent.LegacyCutHistory
import Engine.Proofs.R9BSilent.DrainNudgeFrame
import Engine.Proofs.R9ARecovery.LegacyNudgeFrame
import Engine.Proofs.R9ARecovery.ConclusionBridge

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet
open NativeDutyDrain (Debt InheritedWorkerNudge)

private abbrev inheritedDebt (entry : InheritedWorkerNudge) : Debt :=
  ⟨entry.source.clock.key, entry.source.clock.since, entry.source.clock.deadline, none⟩

private theorem legacyCaptureHadExactSource (s : NativeDutyDrain.State) (f : TimedFleet.State)
    (issue epoch : Nat) (duty : NativeDuties.Duty) (entry : InheritedWorkerNudge)
    (blank : s.legacyWorkerCuts (issue, epoch, duty) = none)
    (captured : (s.fence f issue .a1 epoch).legacyWorkerCuts (issue, epoch, duty) = some entry) :
    ∃ id clock, duty = .work id ∧ s.workerNudges (issue, id) = some entry ∧
      (NativeDuties.world f).dispatch.obligations id = some clock ∧
      (NativeDuties.world f).daemon.nudged id = none ∧
      NativeDutyDrain.source f (.work id) = some (inheritedDebt entry) ∧
      clock.key = entry.source.clock.key ∧ ∃ row, (NativeDuties.world f).dispatch.issues issue = some row ∧
        row.key issue = entry.source.clock.key := by
  simp only [NativeDutyDrain.State.fence, blank, Option.orElse_none] at captured
  cases duty <;> try cases captured
  case work =>
    expose_names
    change ((s.workerNudges (issue, id)).filter fun stored =>
      decide (stored.installed = some epoch) &&
        (decide (stored.source.clock.key.issue = issue ∧ NativeDutyDrain.source f (.work id) = some (inheritedDebt stored) ∧
          (NativeDuties.world f).dispatch.decided id = none) &&
        ((NativeDuties.world f).dispatch.issues issue).any fun (row : Issue) =>
          letI : Decidable row.active := by unfold Issue.active; infer_instance
          decide (row.key issue = stored.source.clock.key ∧ row.active))) = some entry at captured
    cases stored : s.workerNudges (issue, id) with
    | none => simp [stored] at captured
    | some actual =>
      rw [stored] at captured
      simp only [Option.filter_some] at captured
      split at captured
      · rename_i guard
        have same := Option.some.inj captured
        subst actual
        obtain ⟨_, ⟨_, source, _⟩, chooses⟩ :
            (entry.installed = some epoch) ∧
            (entry.source.clock.key.issue = issue ∧ NativeDutyDrain.source f (.work id) = some (inheritedDebt entry) ∧
              (NativeDuties.world f).dispatch.decided id = none) ∧
            ((NativeDuties.world f).dispatch.issues issue).any (fun (row : Issue) =>
              letI : Decidable row.active := by unfold Issue.active; infer_instance
              decide (row.key issue = entry.source.clock.key ∧ row.active)) = true := by
          simpa only [Bool.and_eq_true, decide_eq_true_eq] using guard
        cases read : (NativeDuties.world f).dispatch.obligations id with
        | none => simp [NativeDutyDrain.source, read] at source
        | some clock =>
          have equal : (⟨clock.key, clock.since, clock.deadline, (NativeDuties.world f).daemon.nudged id⟩ : Debt) =
              inheritedDebt entry := Option.some.inj (by simpa only [NativeDutyDrain.source, read, Option.map_some] using source)
          cases found : (NativeDuties.world f).dispatch.issues issue with
          | none => simp [found] at chooses
          | some row =>
            letI : Decidable row.active := by unfold Issue.active; infer_instance
            have current : row.key issue = entry.source.clock.key ∧ row.active :=
              of_decide_eq_true (by simpa [found] using chooses)
            exact ⟨id, clock, rfl, stored, read, congrArg Debt.nudged equal, source, congrArg Debt.key equal,
              row, rfl, current.1⟩
      · cases captured

private theorem legacyCutsResolveWhenDebtRetained (s : NativeDutyDrain.State) (f : TimedFleet.State)
    (issue epoch : Nat)
    (facts : ∀ duty entry, s.legacyWorkerCuts (issue, epoch, duty) = some entry →
      ∃ id, duty = .work id ∧ s.workerNudges (issue, id) = some entry ∧
        NativeDutyDrain.source f (.work id) = some (inheritedDebt entry) ∧
        entry.source.clock.key.issue = issue ∧ f.current entry.source.clock.key) :
    s.covered f issue .a1 epoch := by
  intro duty entry captured
  obtain ⟨id, rfl, stored, source, scope, current⟩ := facts duty entry captured
  obtain ⟨row, found, key, active⟩ := current
  have visible : (NativeDuties.world f).dispatch.issues issue = some row := scope ▸ found
  have named : row.key issue = entry.source.clock.key := by simpa only [scope] using key.symm
  change ((s.legacyWorkerCuts (issue, epoch, .work id)).bind fun record =>
    if s.workerNudges (issue, id) = some record then
      if ((NativeDuties.world f).dispatch.decided id).isSome then
        some (⟨inheritedDebt record, .handled⟩ : NativeDutyDrain.Disposition)
      else if ((NativeDuties.world f).dispatch.issues issue).any (fun (x : Issue) =>
        decide (x.key issue ≠ record.source.clock.key ∨ x.closed = some record.source.clock.key) ||
        x.stopped.any (fun stop => decide (stop.stopped = record.source.clock.key))) then
          some (⟨inheritedDebt record, .cancelled⟩ : NativeDutyDrain.Disposition)
      else if decide (record.source.clock.key.issue = issue ∧ NativeDutyDrain.source f (.work id) = some (inheritedDebt record) ∧
        (NativeDuties.world f).dispatch.decided id = none) &&
        ((NativeDuties.world f).dispatch.issues issue).any (fun (x : Issue) =>
          letI : Decidable x.active := by unfold Issue.active; infer_instance
          decide (x.key issue = record.source.clock.key ∧ x.active)) then
            some (⟨inheritedDebt record, .carry⟩ : NativeDutyDrain.Disposition)
      else none
    else none).isSome = true
  cases (NativeDuties.world f).dispatch.decided id <;>
    simp [captured, stored, source, scope, visible, named, active] <;> split <;> rfl

private theorem nativeFenceKeepsWorkSource {s t : NativeDrain.State} {f g : TimedFleet.State} {p issue target}
    (step : NativeDrain.Step s f p (.fence issue target) t g) (id : Nat) :
    (NativeDrain.world g).dispatch.obligations id = (NativeDrain.world f).dispatch.obligations id ∧
    (NativeDrain.world g).daemon.nudged id = (NativeDrain.world f).daemon.nudged id := by
  cases step
  exact ⟨rfl, rfl⟩

private theorem attachedFenceKeepsWorkSource {rules : Rules} {s t : RuleRunner.State} {p target}
    (step : RuleRunner.Step rules s p (.mode (.fence target)) t) (id : Nat) :
    (world t).dispatch.obligations id = (world s).dispatch.obligations id ∧
    (world t).daemon.nudged id = (world s).daemon.nudged id := by
  cases step
  exact ⟨rfl, rfl⟩

private theorem actualFenceKeepsWorkSource (r : Runner Original) (fence issue : Nat) (target : OpaqueModeDrain.Mode)
    (route : r.event fence = .drain (.fence issue target) ∨
      ((r.state fence).modeIssue = some issue ∧ r.event fence = .mode (.fence target))) (id : Nat) :
    ((world (r.state (fence+1))).dispatch.obligations id = (world (r.state fence)).dispatch.obligations id) ∧
    ((world (r.state (fence+1))).daemon.nudged id = (world (r.state fence)).daemon.nudged id) := by
  rcases route with native | ⟨_, attached⟩
  · have actual := r.nativeStepAt fence _ native (by intro _ impossible; cases impossible)
    exact nativeFenceKeepsWorkSource actual.drainEffect id
  · have actual := r.nativeStepAt fence _ attached (by intro _ impossible; cases impossible)
    exact attachedFenceKeepsWorkSource actual id

/-- During an admitted legacy drain, every captured native-origin nudge
already has an exact typed resolution. A legacy debt not captured at this
fence is not added to the cut. -/
theorem survivingLegacyFenceHasTypedCoverage (r : Runner Original) (boot : Boots r) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits) (fence m epoch : Nat) (key : EscalationKey)
    (target : OpaqueModeDrain.Mode) (later : fence+1 ≤ m)
    (before : ActiveStampWindow (r.state fence) key.issue epoch .a1)
    (fenced : StartsExactFence r fence key.issue epoch .a1 target)
    (current : ∀ n ≥ fence, (timed (r.state n)).current key)
    (noExit : ∀ n, fence+1 ≤ n → n < m → ¬ Outbox.DrainExitLabel (r.state n) (r.event n) key.issue) :
    (r.state m).native.dutyDrain.covered (timed (r.state m)) key.issue .a1 epoch := by
  have cfg (n : Nat) : (r.state n).native.limits = some limits := (r.configurationIsImmutable n).trans configured
  obtain ⟨route, phase, stamp, next⟩ := fenced
  obtain ⟨active, era, row, known, rowEpoch, _⟩ := before
  have written : (r.state (fence+1)).native.dutyDrain = (r.state fence).native.dutyDrain.fence
      (timed (r.state fence)) key.issue .a1 epoch := by
    have policy : r.policy fence = Original := by simp [Runner.policy]
    rcases route with native | ⟨bound, attached⟩
    · have edge := r.nativeStepAt fence _ native (by intro _ impossible; cases impossible)
      rw [policy] at edge
      rw [R9BSilent.nativeDutyWrite (issue := key.issue) rfl edge]
      simp [Original, RuleRunner.Rules.afterNativeDutyDrain, RuleRunner.Rules.afterDutyDrain, cfg, active, era]
    · have edge := r.nativeStepAt fence _ attached (by intro _ impossible; cases impossible)
      rw [policy] at edge
      have agrees := edge.attachedControlAgreesAtPhaseEdge (cfg fence) bound rfl
      rw [R9BSilent.attachedDutyWrite bound edge]
      simp [Original, RuleRunner.Rules.afterAttachedDutyDrain, RuleRunner.Rules.afterDutyDrain, cfg,
        agrees.1.symm.trans active, agrees.2.1.symm.trans era]
  apply legacyCutsResolveWhenDebtRetained
  intro duty entry found
  have stays := R9BSilent.legacyCutsStayThroughLaterEpoch r limits cfg (fence+1) m key.issue epoch duty later (by
    intro j after earlier
    obtain ⟨x, find, same⟩ := drainingRowKeepsFenceBeforeExit r limits configured (fence+1) j key.issue
      (epoch+1) .a1 target after next phase stamp (fun cut lo hi => noExit cut lo (by omega))
    exact ⟨x, find, by omega⟩)
  have initial := stays.symm.trans found
  rw [written] at initial
  have blank : (r.state fence).native.dutyDrain.legacyWorkerCuts (key.issue, epoch, duty) = none := by
    cases old : (r.state fence).native.dutyDrain.legacyWorkerCuts (key.issue, epoch, duty) with
    | none => rfl
    | some record =>
      obtain ⟨other, saved, older⟩ := R9BSilent.legacyCutHasOlderModeEpoch r boot limits configured fence key.issue epoch duty record old
      have same := Option.some.inj (saved.symm.trans known)
      subst other
      omega
  obtain ⟨id, clock, rfl, stored, obligation, unwritten, source, clockKey, prior, visible, exactKey⟩ :=
    legacyCaptureHadExactSource (r.state fence).native.dutyDrain (timed (r.state fence)) key.issue epoch duty entry blank initial
  obtain ⟨knownIssue, currentRow, currentScope, _⟩ := current fence (Nat.le_refl _)
  have same := Option.some.inj (currentRow.symm.trans visible)
  subst knownIssue
  have sameKey : entry.source.clock.key = key := exactKey.symm.trans currentScope.symm
  obtain ⟨obligationFrame, nudgeFrame⟩ := actualFenceKeepsWorkSource r fence key.issue target route id
  have begin : (world (r.state (fence+1))).dispatch.obligations id = some clock := obligationFrame.trans obligation
  have storedAfter : (r.state (fence+1)).native.dutyDrain.workerNudges (key.issue, id) = some entry := by
    rw [written]
    exact stored
  obtain ⟨clockSaved, lineage⟩ := installedNudgeStaysBeforeExactExit r (fence+1) m key.issue id later clock begin noExit
  have nudgeStill (k : Nat) (past : fence+1+k ≤ m) : (world (r.state (fence+1+k))).daemon.nudged id = none := by
    induction k with
    | zero => exact nudgeFrame.trans unwritten
    | succ k previous =>
      let n := fence+1+k
      have atCut : fence+1 ≤ n := by dsimp [n]; omega
      have bounded : n ≤ m := by dsimp [n]; omega
      have stored := (installedNudgeStaysBeforeExactExit r (fence+1) n key.issue id atCut clock begin
        (fun j after earlier => noExit j after (by omega))).1
      have draining := (Outbox.keepsDrainingThrough r limits configured (fence+1) key.issue (epoch+1) .a1 target
        phase stamp n atCut (fun j after earlier => noExit j after (by omega))).1
      have exactDrain : IssueDrainPhase (r.state n) clock.key.issue .a1 target := by
        rw [clockKey, sameKey]
        exact draining
      exact (R9BSilent.frozenWorkNudgeStays r n id clock .a1 target limits (cfg n) stored exactDrain).trans
        (previous bounded)
  obtain ⟨k, exactCut⟩ := Nat.exists_eq_add_of_le later
  have notNudged : (world (r.state m)).daemon.nudged id = none := exactCut.symm ▸ nudgeStill k (by omega)
  have exactSource : NativeDutyDrain.source (timed (r.state m)) (.work id) = some (inheritedDebt entry) := by
    change ((world (r.state m)).dispatch.obligations id).map _ = _
    rw [clockSaved]
    change some (⟨clock.key, clock.since, clock.deadline, (world (r.state m)).daemon.nudged id⟩ : Debt) = _
    rw [notNudged]
    change ((world (r.state fence)).dispatch.obligations id).map _ = _ at source
    rw [obligation, Option.map_some, unwritten] at source
    exact source
  exact ⟨id, rfl, lineage.trans storedAfter, exactSource, congrArg EscalationKey.issue sameKey,
    sameKey.symm ▸ current m (by omega)⟩

#print axioms survivingLegacyFenceHasTypedCoverage

end Engine.V7.Contracts.Proofs.R9ARecovery
