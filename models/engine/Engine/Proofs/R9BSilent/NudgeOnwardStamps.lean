import Engine.Proofs.R9BSilent.NudgeFirstStamps
import Engine.Proofs.R9ADelivery.FinalOrigin

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

private def inheritedDebt (entry : NativeDutyDrain.InheritedWorkerNudge) : NativeDutyDrain.Debt :=
  ⟨entry.source.clock.key, entry.source.clock.since, entry.source.clock.deadline, none⟩

private theorem fenceLabelNotExit {s : RuleRunner.State} {e : RuleRunner.Event} {i : Nat} {target : Mode}
    (fence : Outbox.FenceLabel s e i target) : ¬ Outbox.DrainExitLabel s e i := by
  intro exit
  rcases fence with label | ⟨_, label⟩ <;>
    rcases exit with ⟨_, _, finish⟩ | ⟨_, finish⟩ | ⟨_, ⟨_, _, finish⟩ | ⟨_, finish⟩⟩ <;>
    cases label.symm.trans finish

/-- At any later CAS, an exact inherited nudge that is still unspent and
open on its original run follows the actual typed carry through either decider. -/
theorem onwardInheritedNudgeInstallationIsExact (r : Runner Original) (boot : Boots r) (limits : Limits)
    (config : ∀ k, (r.state k).native.limits = some limits)
    (fence install epoch owed : Nat) (entry : NativeDutyDrain.InheritedWorkerNudge)
    (old target : Mode) (abort : Bool)
    (seeded : (r.state fence).native.dutyDrain.workerNudges (entry.source.clock.key.issue, owed) = some entry)
    (installed : entry.installed = some epoch)
    (actualFence : IssueFenceAt r entry.source.clock.key.issue epoch fence old target)
    (later : fence < install)
    (noExit : ∀ k, fence < k → k < install → ¬ Outbox.DrainExitLabel (r.state k) (r.event k) entry.source.clock.key.issue)
    (conclusion : CutoverConclusion r install entry.source.clock.key.issue (epoch+1) old target abort)
    (present : ∀ k, fence ≤ k → k ≤ install → (timed (r.state k)).current entry.source.clock.key)
    (unreplaced : ∀ k, fence ≤ k → k ≤ install → ¬ IssueReplaced r k entry.source.clock.key)
    (pending : ∀ k, fence ≤ k → k ≤ install → (world (r.state k)).dispatch.decided owed = none)
    (unwritten : ∀ k, fence ≤ k → k ≤ install → (world (r.state k)).daemon.nudged owed = none) :
    (r.state (install+1)).native.dutyDrain.workerNudges (entry.source.clock.key.issue, owed) =
      some {entry with installed := some (if abort then epoch+2 else epoch+1)} := by
  let key := entry.source.clock.key
  let issue := key.issue
  let debt := inheritedDebt entry
  let duty := DutyId.work owed
  let generation := if abort then epoch+2 else epoch+1
  let owner := if abort then old else target
  obtain ⟨phase, stamp⟩ := R9ADelivery.fenceStartsAndAdvances r (config fence) actualFence
  have window (k : Nat) (after : fence < k) (before : k ≤ install) :=
    Outbox.keepsDrainingThrough r limits (config 0) (fence+1) issue (epoch+1) old target phase stamp k (by omega)
      (fun j lo hi => noExit j (by omega) (Nat.lt_of_lt_of_le hi before))
  have wholeBefore : ∀ k, fence ≤ k → k < install → ¬ Outbox.DrainExitLabel (r.state k) (r.event k) issue := by
    intro k lower upper
    by_cases same : k = fence
    · subst k; exact fenceLabelNotExit actualFence.2.2
    · exact noExit k (by omega) upper
  have originalClock := inheritedNudgeEntryHasExactOwedClock r boot fence issue owed entry seeded
  have saved (k : Nat) (lo : fence ≤ k) := (R9.recordedWakeRowsPersist r fence k lo).2.2 owed entry.source.clock originalClock
  have exactSource (k : Nat) (lo : fence ≤ k) (hi : k ≤ install) :
      NativeDutyDrain.source (timed (r.state k)) (.work owed) = some debt := by
    change ((world (r.state k)).dispatch.obligations owed).map _ = _
    rw [saved k lo]
    simp [debt, inheritedDebt, unwritten k lo hi]
  have openWork (k : Nat) (lo : fence ≤ k) (hi : k ≤ install) : DutyOpen (r.state k) key duty :=
    ⟨entry.source.clock, saved k lo, rfl, pending k lo hi⟩
  have before := (inheritedNudgeKeepsEntryBeforeInstall r fence install issue owed entry.source.clock originalClock
    (Nat.le_of_lt later) wholeBefore).trans seeded
  obtain ⟨row, found, rowEpoch⟩ := R9ADelivery.fenceReadsAlignedRow r (config fence) actualFence
  have blank := Outbox.typedRowsBeforeOldEpoch r boot limits config fence issue epoch (by
    intro other seen
    have same := Option.some.inj (seen.symm.trans found)
    subst other
    omega)
  have legacyEmpty : (r.state fence).native.dutyDrain.legacyWorkerCuts (issue, epoch, .work owed) = none := by
    cases seen : (r.state fence).native.dutyDrain.legacyWorkerCuts (issue, epoch, .work owed) with
    | none => rfl
    | some worker =>
      obtain ⟨olderRow, now, older⟩ := legacyCutHasOlderModeEpoch r boot limits (config 0) fence issue epoch (.work owed) worker seen
      have same := Option.some.inj (now.symm.trans found)
      subst olderRow
      omega
  have startNoFinal := (typedRowsRequireSnapshot r boot fence issue epoch (.work owed) (blank (.work owed)).1 legacyEmpty).2.1
  have noSuccessor := freshFenceHasNoSuccessorBeforeConclusion r boot limits config fence install issue epoch (.work owed)
    row found rowEpoch (Nat.le_of_lt later) wholeBefore
  have write := exactFenceWritesSidecar r fence issue epoch old target limits (config fence) actualFence
  have exactRows :
      (r.state (install+1)).native.dutyDrain.dispositions (issue, epoch, .work owed) = some ⟨debt, .carry⟩ ∧
      (r.state (install+1)).native.dutyDrain.successors (issue, epoch, .work owed) = some ⟨debt, owner, generation⟩ := by
    cases old with
    | a1 =>
      have captured : (r.state (fence+1)).native.dutyDrain.legacyWorkerCuts (issue, epoch, .work owed) = some entry := by
        rw [write]
        exact legacyFenceCapturesInstalledNudge _ _ issue epoch owed entry legacyEmpty seeded installed rfl
          (exactSource fence (Nat.le_refl _) (Nat.le_of_lt later)) (pending fence (Nat.le_refl _) (Nat.le_of_lt later))
          (present fence (Nat.le_refl _) (Nat.le_of_lt later))
      have preserved := legacyCutsStayThroughLaterEpoch r limits config (fence+1) install issue epoch (.work owed) (by omega) (by
        intro j lo hi
        obtain ⟨rj, visible, aligned⟩ := Outbox.drainingUsesDispatchEpoch r boot limits (config 0) j issue (epoch+1)
          ⟨⟨.a1, target, (window j (by omega) (Nat.le_of_lt hi)).1⟩, (window j (by omega) (Nat.le_of_lt hi)).2⟩
        exact ⟨rj, visible, by omega⟩)
      have noFinal : (r.state install).native.dutyDrain.dispositions (issue, epoch, .work owed) = none := by
        cases known : (r.state install).native.dutyDrain.dispositions (issue, epoch, .work owed) with
        | none => rfl
        | some final =>
          obtain ⟨j, lower, upper, _, _, enabled, _⟩ := R9ADelivery.typedFinalFirstWriterBeforeConclusion r fence install issue epoch
            (.work owed) final (Nat.le_of_lt later) startNoFinal wholeBefore known
          obtain ⟨_, _, _, _, t, pr, _⟩ := enabled
          by_cases same : j = fence
          · subst j
            exact OpaqueModeDrain.Phase.noConfusion (actualFence.1.symm.trans pr)
          · exact OpaqueModeDrain.Phase.noConfusion (((window j (by omega) (Nat.le_of_lt upper)).1).symm.trans pr)
      have noClosed : ∀ row, (world (r.state install)).dispatch.issues issue = some row → row.closed ≠ some key := by
        intro row found closed
        exact unreplaced install (Nat.le_of_lt later) (Nat.le_refl _) ⟨row, found, Or.inl closed⟩
      have noStopped : ∀ row, (world (r.state install)).dispatch.issues issue = some row →
          ∀ receipt, row.stopped = some receipt → receipt.stopped ≠ key := by
        intro row found receipt stopped same
        exact unreplaced install (Nat.le_of_lt later) (Nat.le_refl _) ⟨row, found, Or.inr (Or.inl ⟨receipt, stopped, same⟩)⟩
      rw [cutoverWritesTypedConclusion r install issue (epoch+1) target abort limits (config install) conclusion]
      simp only [NativeDutyDrain.State.installWorkerNudges, Nat.add_sub_cancel]
      exact legacyConclusionCarriesExactNudgeDebt _ _ issue epoch owed generation owner entry
        (preserved.trans captured) before rfl (exactSource install (Nat.le_of_lt later) (Nat.le_refl _))
        (pending install (Nat.le_of_lt later) (Nat.le_refl _)) (present install (Nat.le_of_lt later) (Nat.le_refl _))
        noClosed noStopped noFinal noSuccessor
    | a2 =>
      have eligible := NativeDutyDrain.eligibleOfSource (exactSource fence (Nat.le_refl _) (Nat.le_of_lt later)) rfl
        (present fence (Nat.le_refl _) (Nat.le_of_lt later)) (openWork fence (Nat.le_refl _) (Nat.le_of_lt later))
      have captured : (r.state (fence+1)).native.dutyDrain.snapshots (issue, epoch, .work owed) = some debt := by
        rw [write]
        simp [NativeDutyDrain.State.fence, eligible]
      have snapshot (k : Nat) (after : fence < k) (through : k ≤ install) :
          (r.state k).native.dutyDrain.snapshots (issue, epoch, .work owed) = some debt :=
        (R9ADelivery.typedSnapshotStaysInBoundedDrain r (config 0) (fence+1) k issue epoch .a2 target (.work owed)
          (by omega) (fun j lo hi => (window j (by omega) (Nat.le_trans (Nat.le_of_lt hi) through)).1)).trans captured
      have noFinal := R9ADelivery.stillOpenFrozenDutyHasNoEarlyFinal r boot (config 0) (duty := duty) actualFence later
        (fun k lo hi => (window k lo hi).1) snapshot rfl
        (fun k lo hi => ⟨openWork k (Nat.le_of_lt lo) (Nat.le_of_lt hi), unreplaced k (Nat.le_of_lt lo) (Nat.le_of_lt hi)⟩)
      have fenced : DutyFenceAt r issue epoch fence := ⟨actualFence.1, actualFence.2.1, target, actualFence.2.2⟩
      obtain ⟨_, _, actualDebt, _, _, _, _, _, _, _, _, _, resolution, sameSource, _⟩ :=
        R9ADelivery.coveredOpenDutyHasExactCarry r boot (config 0) (duty := duty) fenced later
          (fun k lo hi => ⟨bootedTypedCutIsFrozen r boot k issue epoch, snapshot k lo hi⟩) rfl conclusion noFinal
          (openWork install (Nat.le_of_lt later) (Nat.le_refl _)) (unreplaced install (Nat.le_of_lt later) (Nat.le_refl _))
      have same := Option.some.inj (sameSource.symm.trans (exactSource install (Nat.le_of_lt later) (Nat.le_refl _)))
      subst actualDebt
      obtain ⟨final, successor⟩ := cutoverWritesTypedRows r install issue (epoch+1) target abort limits (config install) conclusion
      rw [final, successor, Nat.add_sub_cancel]
      exact NativeDutyDrain.State.concludesTypedDuty noFinal noSuccessor resolution
  exact actualOnwardCASRestampsNudge r install issue (epoch+1) owed old target abort limits (config install) conclusion entry
    before (by simpa only [Nat.add_sub_cancel] using installed) rfl (saved install (Nat.le_of_lt later))
    (pending install (Nat.le_of_lt later) (Nat.le_refl _)) (unwritten install (Nat.le_of_lt later) (Nat.le_refl _))
    (by simpa only [Nat.add_sub_cancel] using noSuccessor) (by simpa only [Nat.add_sub_cancel] using exactRows.2)
    (by simpa only [Nat.add_sub_cancel] using exactRows.1)

#print axioms onwardInheritedNudgeInstallationIsExact

end Engine.V7.Contracts.Proofs.R9BSilent
