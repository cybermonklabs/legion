import Engine.Proofs.R9BSilent.RestoredDrainOutcome
import Engine.Proofs.R9BSilent.AdmittedConclusion
import Engine.Proofs.R9ADelivery.FirstFence

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

private theorem lastWitness (p : Nat → Prop) (start bound : Nat)
    (someWitness : ∃ k, start ≤ k ∧ k ≤ bound ∧ p k) :
    ∃ k, start ≤ k ∧ k ≤ bound ∧ p k ∧ ∀ j, k < j → j ≤ bound → ¬ p j := by
  classical
  induction bound with
  | zero =>
    obtain ⟨k, lower, upper, found⟩ := someWitness
    exact ⟨k, lower, upper, found, by intro j later earlier; omega⟩
  | succ bound prior =>
    by_cases last : p (bound+1)
    · obtain ⟨_, lower, upper, _⟩ := someWitness
      exact ⟨bound+1, Nat.le_trans lower upper, Nat.le_refl _, last, by intro j later earlier; omega⟩
    · obtain ⟨j, lower, upper, found⟩ := someWitness
      have earlier : j ≤ bound := by
        by_cases same : j = bound+1
        · subst j; exact (last found).elim
        · omega
      obtain ⟨k, after, before, selected, mostRecent⟩ := prior ⟨j, lower, earlier, found⟩
      refine ⟨k, after, Nat.le_trans before (Nat.le_succ _), selected, ?_⟩
      intro l past earlier
      by_cases same : l = bound+1
      · subst l; exact last
      · exact mostRecent l past (by omega)

private theorem actualSameRunRetirementUsesNative (r : Runner Original) (m reader : Nat) (key : EscalationKey)
    (current : (timed (r.state m)).current key) (reading : (world (r.state m)).currentArchitect key reader)
    (selected : r.event m = .retireOlder reader) :
    RuleRunner.nativeDeciderOwns (r.state m).native.drain (timed (r.state m)) key := by
  have move := r.nativeStepAt m _ selected (by intro _ impossible; cases impossible)
  obtain ⟨_, attempt, row, stored, found, older, _, _⟩ := move.retireOlderEffect
  have exactAttempt := Option.some.inj (stored.symm.trans reading.2)
  subst attempt
  rcases older with oldRun | oldGeneration
  · obtain ⟨known, visible, keyEq, _⟩ := current
    have same := Option.some.inj (visible.symm.trans found)
    subst row
    exact ((Nat.ne_of_lt oldRun) (congrArg EscalationKey.epoch keyEq)).elim
  · exact oldGeneration.2.2.1

/-- Recurring aborts eventually retire the old reader during one particular
A2 generation, not after that generation has already been fenced again. -/
theorem repeatedAbortRetiresWithinLastRestoredGeneration (r : Runner Original) (_boot : Boots r)
    (first reader oldStamp : Nat) (key : EscalationKey) (limits : Limits) (daemon : DaemonService r)
    (config : ∀ k, (r.state k).native.limits = some limits)
    (firstCurrent : (timed (r.state first)).current key)
    (firstAbort : ∃ epoch target, CutoverConclusion r first key.issue epoch .a2 target true)
    (onlyAborts : ∀ m ≥ first, Outbox.DrainExitLabel (r.state m) (r.event m) key.issue →
      ∃ epoch target, CutoverConclusion r m key.issue epoch .a2 target true)
    (persists : ∀ k ≥ first+1,
      (∀ j, first+1 ≤ j → j < k → r.event j ≠ .retireOlder reader) →
      (timed (r.state k)).current key ∧ (world (r.state k)).currentArchitect key reader)
    (aborts : ∀ j ≥ first+1, ∃ m ≥ j, ∃ epoch target ticket,
      CutoverConclusion r m key.issue epoch .a2 target true ∧
      (timed (r.state m)).current key ∧ (world (r.state m)).currentArchitect key reader ∧
      (timed (r.state m)).starts reader = some ticket ∧ ticket.key = key ∧ ticket.role = .architect ∧
      ((r.state m).native.drain.rows key.issue).effects (.start, reader) = some ⟨reader, .start, .a2, oldStamp⟩ ∧
      oldStamp < epoch+1) :
    ∃ abort ≥ first, ∃ k > abort, ∃ epoch target,
      CutoverConclusion r abort key.issue epoch .a2 target true ∧ r.event k = .retireOlder reader ∧
      (world (r.state k)).currentArchitect key reader ∧
      RuleRunner.nativeDeciderOwns (r.state k).native.drain (timed (r.state k)) key ∧
      ∀ j, abort < j → j ≤ k →
        (timed (r.state j)).current key ∧
        RuleRunner.nativeDeciderOwns (r.state j).native.drain (timed (r.state j)) key ∧
        ((r.state j).native.drain.ledger (timed (r.state j)) key.issue).epoch = epoch+1 := by
  classical
  let Exit (m : Nat) := Outbox.DrainExitLabel (r.state m) (r.event m) key.issue
  obtain ⟨witness, since, chosen, _⟩ := repeatedAbortsRetireExactReader r (first+1) reader oldStamp key limits daemon config aborts
  obtain ⟨k, later, _, retired, noEarlier⟩ := firstWitness (fun m => r.event m = .retireOlder reader) (first+1) witness
    ⟨witness, since, Nat.le_refl _, chosen⟩
  have priorExit : Exit first := by
    obtain ⟨epoch, target, done⟩ := firstAbort
    rcases done.2.1 with native | ⟨tracked, attached⟩
    · exact Or.inr (Or.inl ⟨epoch, native⟩)
    · exact Or.inr (Or.inr ⟨tracked, Or.inr ⟨epoch, attached⟩⟩)
  obtain ⟨abort, after, prev, label, last⟩ := lastWitness Exit first (k-1) ⟨first, Nat.le_refl _, by omega, priorExit⟩
  have abBefore : abort < k := by omega
  obtain ⟨epoch, target, conclusion⟩ := onlyAborts abort after label
  have sample (j : Nat) (afterAbort : abort < j) (through : j ≤ k) := persists j (by omega)
    (fun h lo hi => noEarlier h lo (Nat.lt_of_lt_of_le hi through))
  obtain ⟨current, reading⟩ := sample k abBefore (Nat.le_refl _)
  have owns := actualSameRunRetirementUsesNative r k reader key current reading retired
  have atAbort : (timed (r.state abort)).current key := by
    by_cases same : first = abort
    · exact same ▸ firstCurrent
    · exact (persists abort (by omega) (fun h lo hi => noEarlier h lo (by omega))).1
  have firstSample := actualAbortRestoresNativeOwnership r abort epoch key target limits (config abort) atAbort conclusion
  have firstEpoch := conclusion.2.2.2.2.2.2.1
  refine ⟨abort, after, k, abBefore, epoch, target, conclusion, retired, reading, owns, ?_⟩
  intro j afterAbort through
  have noFence : ∀ m, abort+1 ≤ m → m < j → ∀ next,
      ¬ IssueFenceAt r key.issue ((r.state (abort+1)).native.drain.ledger (timed (r.state (abort+1))) key.issue).epoch m .a2 next := by
    intro m afterFirst beforeJ next fenced
    obtain ⟨phase, generation⟩ := R9ADelivery.fenceStartsAndAdvances r (config m) fenced
    have kept := Outbox.keepsDrainingThrough r limits (config 0) (m+1) key.issue _ .a2 next phase generation k (by omega)
      (fun h lo hi => last h (by omega) (by omega))
    obtain ⟨_, _, _, _, active, _⟩ := owns
    exact OpaqueModeDrain.Phase.noConfusion (kept.1.symm.trans active)
  have sameEra := (R9ADelivery.nativeOwnerThroughFenceFreeInterval r (config 0) (abort+1) j key (by omega) firstSample
    (fun m lo hi => (sample m (by omega) (Nat.le_trans hi through)).1) noFence)
  exact ⟨(sample j afterAbort through).1, sameEra.1, sameEra.2.trans firstEpoch⟩

#print axioms repeatedAbortRetiresWithinLastRestoredGeneration

end Engine.V7.Contracts.Proofs.R9BSilent
