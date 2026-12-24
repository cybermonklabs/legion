import Engine.Proofs.R9BSilent.NudgeOnwardStamps
import Engine.Proofs.Ownership.ModePhase

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

private theorem lastBoundedEdge (p : Nat → Prop) (start bound : Nat)
    (existsEdge : ∃ k, start ≤ k ∧ k ≤ bound ∧ p k) :
    ∃ k, start ≤ k ∧ k ≤ bound ∧ p k ∧ ∀ j, k < j → j ≤ bound → ¬ p j := by
  classical
  induction bound with
  | zero =>
    obtain ⟨k, lower, upper, found⟩ := existsEdge
    exact ⟨k, lower, upper, found, by intro j later before; omega⟩
  | succ bound prior =>
    by_cases endEdge : p (bound+1)
    · obtain ⟨_, lower, upper, _⟩ := existsEdge
      exact ⟨bound+1, Nat.le_trans lower upper, Nat.le_refl _, endEdge, by intro j later before; omega⟩
    · obtain ⟨j, lower, upper, found⟩ := existsEdge
      have earlier : j ≤ bound := by
        by_cases same : j = bound+1
        · subst j; exact (endEdge found).elim
        · omega
      obtain ⟨k, after, before, selected, latest⟩ := prior ⟨j, lower, earlier, found⟩
      refine ⟨k, after, Nat.le_trans before (Nat.le_succ _), selected, ?_⟩
      intro l later endAt
      by_cases same : l = bound+1
      · subst l; exact endEdge
      · exact latest l later (by omega)

private theorem exitOfConclusionLabel {s : RuleRunner.State} {event issue generation}
    (picked : Ownership.Concludes s event issue generation) : Outbox.DrainExitLabel s event issue := by
  rcases picked with ⟨ep, target, label, _⟩ | ⟨ep, label, _⟩ | ⟨tracked, ⟨ep, target, label, _⟩ | ⟨ep, label, _⟩⟩
  · exact Or.inl ⟨ep, target, label⟩
  · exact Or.inr (Or.inl ⟨ep, label⟩)
  · exact Or.inr (Or.inr ⟨tracked, Or.inl ⟨ep, target, label⟩⟩)
  · exact Or.inr (Or.inr ⟨tracked, Or.inr ⟨ep, label⟩⟩)

private theorem nativeExitStartsDraining {d d' : NativeDrain.State} {f g : TimedFleet.State} {p event issue}
    (move : NativeDrain.Step d f p event d' g)
    (exit : (∃ e target, event = .finishSwitch issue e target) ∨ (∃ e, event = .abortSwitch issue e)) :
    ∃ old target, (d.ledger f issue).phase = .draining old target := by
  rcases exit with ⟨_, _, rfl⟩ | ⟨_, rfl⟩ <;> cases move <;> exact ⟨_, _, by assumption⟩

private theorem attachedExitStartsDraining {s t : RuleRunner.State} {p event issue limits}
    (move : RuleRunner.Step Original s p (.mode event) t) (config : s.native.limits = some limits)
    (tracked : s.modeIssue = some issue)
    (exit : (∃ e target, event = .finishSwitch e target) ∨ (∃ e, event = .abortSwitch e)) :
    ∃ old target, IssueDrainPhase s issue old target := by
  have mirrors : NativeDrain.mirrorsControl event = true := by
    rcases exit with ⟨_, _, rfl⟩ | ⟨_, rfl⟩ <;> rfl
  have aligned := (move.attachedControlAgreesAtPhaseEdge config tracked mirrors).1
  rcases exit with ⟨_, _, rfl⟩ | ⟨_, rfl⟩ <;> cases move <;> cases ‹OpaqueModeDrain.Step _ _ _ _ _› <;>
    exact ⟨_, _, aligned.trans (by assumption)⟩

private theorem exitStartsDraining (r : Runner Original) (n issue : Nat) (limits : Limits)
    (config : (r.state n).native.limits = some limits) (exit : Outbox.DrainExitLabel (r.state n) (r.event n) issue) :
    ∃ old target, IssueDrainPhase (r.state n) issue old target := by
  have pinned : r.policy n = Original := by simp [Runner.policy]
  rcases exit with ⟨ep, target, label⟩ | ⟨ep, label⟩ | ⟨tracked, ⟨ep, target, label⟩ | ⟨ep, label⟩⟩
  · exact nativeExitStartsDraining (r.nativeStepAt n _ label (by intro _ impossible; cases impossible)).drainEffect
      (Or.inl ⟨ep, target, rfl⟩)
  · exact nativeExitStartsDraining (r.nativeStepAt n _ label (by intro _ impossible; cases impossible)).drainEffect
      (Or.inr ⟨ep, rfl⟩)
  · have move := r.nativeStepAt n _ label (by intro _ impossible; cases impossible)
    rw [pinned] at move
    exact attachedExitStartsDraining move config tracked (Or.inl ⟨ep, target, rfl⟩)
  · have move := r.nativeStepAt n _ label (by intro _ impossible; cases impossible)
    rw [pinned] at move
    exact attachedExitStartsDraining move config tracked (Or.inr ⟨ep, rfl⟩)

private theorem noExitBeforeActiveKeepsRowMode (r : Runner Original) (limits : Limits)
    (config : ∀ k, (r.state k).native.limits = some limits) (start finish issue : Nat) (past : start ≤ finish)
    (noExit : ∀ k, start ≤ k → k < finish → ¬ Outbox.DrainExitLabel (r.state k) (r.event k) issue)
    (active : ∃ mode, ((r.state finish).native.drain.ledger (timed (r.state finish)) issue).phase = .active mode)
    (row : Issue) (seen : (world (r.state start)).dispatch.issues issue = some row)
    (last : Issue) (found : (world (r.state finish)).dispatch.issues issue = some last) : last.modeEpoch = row.modeEpoch := by
  obtain ⟨mode, active⟩ := active
  have each (offset : Nat) (upper : start+offset ≤ finish) : ∃ current,
      (world (r.state (start+offset))).dispatch.issues issue = some current ∧ current.modeEpoch = row.modeEpoch := by
    induction offset with
    | zero => exact ⟨row, seen, rfl⟩
    | succ off previous =>
      let j := start+off
      have lower : start ≤ j := Nat.le_add_right ..
      have earlier : j < finish := by dsimp [j]; omega
      obtain ⟨before, visible, stamp⟩ := previous (by omega)
      rcases Ownership.runPhaseMove r j issue (config j) with fixed | ⟨old, target, _, phase, after, known, eq⟩ | ⟨_, selected⟩
      · obtain ⟨next, actual, _⟩ := R9.issueModeEpochNeverBackwards r limits (config 0) j issue before visible (j+1) (Nat.le_succ _)
        exact ⟨next, actual, (fixed.1 before next visible actual).1.symm.trans stamp⟩
      · have frame := Outbox.keepsDrainingThrough r limits (config 0) (j+1) issue after.modeEpoch old target phase eq.symm
          finish upper (fun k lo hi => noExit k (by dsimp [j] at lo; omega) hi)
        exact False.elim (OpaqueModeDrain.Phase.noConfusion (frame.1.symm.trans active))
      · exact (noExit j lower earlier (exitOfConclusionLabel selected)).elim
  obtain ⟨offset, rfl⟩ := Nat.exists_eq_add_of_le past
  obtain ⟨actual, known, stamp⟩ := each offset (Nat.le_refl _)
  exact (congrArg Issue.modeEpoch (Option.some.inj (found.symm.trans known))).trans stamp

/-- Once the first CAS installed an unspent worker nudge, every later active
sample on the same still-open run has that exact entry at its installed
epoch, even after arbitrarily many native and legacy compare-and-sets. -/
theorem inheritedNudgeInstalledThroughRun (r : Runner Original) (boot : Boots r) (limits : Limits)
    (config : ∀ k, (r.state k).native.limits = some limits)
    (start finish owed baseEpoch : Nat) (entry : NativeDutyDrain.InheritedWorkerNudge)
    (past : start ≤ finish)
    (first : (r.state start).native.dutyDrain.workerNudges (entry.source.clock.key.issue, owed) =
      some {entry with installed := some baseEpoch})
    (startRow : ∃ row, (world (r.state start)).dispatch.issues entry.source.clock.key.issue = some row ∧ row.modeEpoch = baseEpoch)
    (startActive : ∃ mode, ((r.state start).native.drain.ledger (timed (r.state start)) entry.source.clock.key.issue).phase = .active mode)
    (active : ∃ mode row, (world (r.state finish)).dispatch.issues entry.source.clock.key.issue = some row ∧
      ((r.state finish).native.drain.ledger (timed (r.state finish)) entry.source.clock.key.issue).phase = .active mode ∧
      ((r.state finish).native.drain.ledger (timed (r.state finish)) entry.source.clock.key.issue).epoch = row.modeEpoch)
    (current : ∀ k, start ≤ k → k ≤ finish → (timed (r.state k)).current entry.source.clock.key)
    (unreplaced : ∀ k, start ≤ k → k ≤ finish → ¬ IssueReplaced r k entry.source.clock.key)
    (pending : ∀ k, start ≤ k → k ≤ finish → (world (r.state k)).dispatch.decided owed = none)
    (unwritten : ∀ k, start ≤ k → k ≤ finish → (world (r.state k)).daemon.nudged owed = none) :
    let issue := entry.source.clock.key.issue
    (r.state finish).native.dutyDrain.workerNudges (issue, owed) =
      some { entry with installed := some (((r.state finish).native.drain.ledger (timed (r.state finish)) issue).epoch) } := by
  classical
  let issue := entry.source.clock.key.issue
  change (r.state finish).native.dutyDrain.workerNudges (entry.source.clock.key.issue, owed) =
    some { entry with installed := some (((r.state finish).native.drain.ledger (timed (r.state finish))
      entry.source.clock.key.issue).epoch) }
  let Exit (m : Nat) := Outbox.DrainExitLabel (r.state m) (r.event m) issue
  have firstClock := inheritedNudgeEntryHasExactOwedClock r boot start issue owed _ first
  have clock (m : Nat) (later : start ≤ m) :=
    (R9.recordedWakeRowsPersist r start m later).2.2 owed entry.source.clock firstClock
  induction finish using Nat.strongRecOn with
  | ind finish prior =>
    obtain ⟨mode, row, found, active, aligned⟩ := active
    by_cases any : ∃ k, start ≤ k ∧ k < finish ∧ Exit k
    · obtain ⟨k, lower, upper, chosen⟩ := any
      obtain ⟨m, later, before, exit, last⟩ := lastBoundedEdge Exit start (finish-1) ⟨k, lower, by omega, chosen⟩
      have beforeFinal : m < finish := by omega
      obtain ⟨oldMode, targetMode, draining⟩ := exitStartsDraining r m issue limits (config m) exit
      obtain ⟨fence, earlier, epoch, fenced, window, noEarlyExit⟩ :=
        bootedDrainHasExactFenceOrigin r boot limits config m issue oldMode targetMode draining
      have afterStart : start ≤ fence := by
        apply Classical.byContradiction
        intro beforeStart
        have phaseAtStart := (window start (by omega) later).1
        obtain ⟨initialMode, initialPhase⟩ := startActive
        exact OpaqueModeDrain.Phase.noConfusion (phaseAtStart.symm.trans initialPhase)
      obtain ⟨oldRow, seen, rowEpoch⟩ := R9ADelivery.fenceReadsAlignedRow r (config fence) fenced
      have oldEntry := prior fence (by omega) afterStart
        ⟨oldMode, oldRow, seen, fenced.1, fenced.2.1.trans rowEpoch.symm⟩
        (fun j lo hi => current j lo (by omega)) (fun j lo hi => unreplaced j lo (by omega))
        (fun j lo hi => pending j lo (by omega)) (fun j lo hi => unwritten j lo (by omega))
      change (r.state fence).native.dutyDrain.workerNudges (entry.source.clock.key.issue, owed) =
        some { entry with installed := some (((r.state fence).native.drain.ledger (timed (r.state fence))
          entry.source.clock.key.issue).epoch) } at oldEntry
      have fenceEpoch : ((r.state fence).native.drain.ledger (timed (r.state fence)) entry.source.clock.key.issue).epoch = epoch :=
        fenced.2.1
      rw [fenceEpoch] at oldEntry
      have epochAtExit := (window m earlier (Nat.le_refl _)).2
      obtain ⟨abort, conclusion⟩ := actualDrainExitConcludes r boot m issue (epoch+1) oldMode targetMode limits (config m)
        (drainExitFromDispatch r m issue exit) exit draining epochAtExit
      let installed := if abort then epoch+2 else epoch+1
      have atInstall := onwardInheritedNudgeInstallationIsExact r boot limits config fence m epoch owed
        {entry with installed := some epoch} oldMode targetMode abort
        oldEntry rfl fenced earlier noEarlyExit conclusion
        (fun j lo hi => current j (by omega) (by omega)) (fun j lo hi => unreplaced j (by omega) (by omega))
        (fun j lo hi => pending j (by omega) (by omega)) (fun j lo hi => unwritten j (by omega) (by omega))
      have tagged := R9ADelivery.cutoverHasConclusionLabel r conclusion
      obtain ⟨_, cert⟩ := Ownership.certifiedConclusionAt r m issue installed (config m) tagged
      obtain ⟨after, read, modeEpoch, _⟩ := cert.reflection
      have noLater : ∀ j, m+1 ≤ j → j < finish → ¬ Exit j := fun j lo hi => last j (by omega) (by omega)
      have same := noExitBeforeActiveKeepsRowMode r limits config (m+1) finish issue (by omega) noLater
        ⟨mode, active⟩ after read row found
      have entryKeeps := inheritedNudgeKeepsEntryBeforeInstall r (m+1) finish issue owed entry.source.clock
        (clock (m+1) (by omega)) (by omega) noLater
      rw [aligned.trans (same.trans modeEpoch)]
      exact entryKeeps.trans atInstall
    · have noExit : ∀ k, start ≤ k → k < finish → ¬ Exit k := fun k lo hi exit => any ⟨k, lo, hi, exit⟩
      obtain ⟨baseRow, visible, exactEpoch⟩ := startRow
      have same := noExitBeforeActiveKeepsRowMode r limits config start finish issue past noExit
        ⟨mode, active⟩ baseRow visible row found
      rw [aligned.trans (same.trans exactEpoch)]
      exact (inheritedNudgeKeepsEntryBeforeInstall r start finish issue owed entry.source.clock firstClock past noExit).trans first

#print axioms inheritedNudgeInstalledThroughRun

end Engine.V7.Contracts.Proofs.R9BSilent
