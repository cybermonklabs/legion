import Engine.Proofs.R9BSilent.InstalledInheritedLineage
import Engine.Proofs.R9BSilent.ReaderEndEvent
import Engine.Proofs.R9BSilent.ActualOrdinaryDeparture
import Engine.Proofs.R9BSilent.CompetingDeparture
import Engine.Proofs.R9BSilent.RetainedSilence
import Engine.Proofs.R9BSilent.SilenceAlternatives
import Engine.Proofs.R9A.ReceiptProgress
import Engine.Proofs.R9BSilent.Continuation
import Engine.Proofs.R9BDrain.TerminalClassify

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

private theorem selectedTerminalLossWritesReplacement (r : Runner Original) (m : Nat) (key : EscalationKey)
    (current : (timed (r.state m)).current key)
    (lost : ¬ (timed (r.state (m+1))).current key) : IssueReplaced r (m+1) key := by
  obtain ⟨_, _, _, stopped | ⟨_, _, _, _, _, _, _, _, closed⟩⟩ := R9BDrain.terminalOfCurrentLoss r m key current lost
  · obtain ⟨row, actor, _, _, found⟩ := stopped
    exact ⟨_, found, Or.inr (Or.inl ⟨_, rfl, rfl⟩)⟩
  · obtain ⟨row, _, _, _, found⟩ := closed
    exact ⟨_, found, Or.inl rfl⟩

/-- Normalized silence cases: durability, real first reader loss, the
original nudge and its actual replacement. The two continuation arguments
are the shared exact cutover and the departure launch-or-exit service. -/
theorem silentReplacementFromExactContinuations (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (temporal : Temporal r) (limits : Limits)
    (config : ∀ k, (r.state k).native.limits = some limits)
    (departures : ∀ m id owed reader,
      NativeSilentArchitect (r.state m) owed.key reader → SilenceDepartureAction (r.event m) id reader →
      (world (r.state m)).dispatch.obligations id = some owed →
      (world (r.state (m+1))).dispatch.decided id = none →
      (ArchitectOwed (r.state (m+1)) owed.key ∨ PermittedSilentWait r (project r input) (m+1) owed.key id owed) →
      DepartureContinuation r input m id owed reader)
    (cutovers : SilentFenceContinuation r) :
    SilentReplacement r (project r input) := by
  intro n key id owed reader saved keys pending stamped due
  subst key
  classical
  apply Classical.byContradiction
  intro noOutcome
  have known (m : Nat) (after : n ≤ m) := (R9.recordedWakeRowsPersist r n m after).2.2 id owed saved
  have noDecision (m : Nat) (after : n ≤ m) : (world (r.state m)).dispatch.decided id = none := by
    cases wrote : (world (r.state m)).dispatch.decided id with
    | none => rfl
    | some decision =>
      have remains := R9.recordedDecisionPersists r m (m+1) id (Nat.le_succ _) decision wrote
      exact False.elim (noOutcome (Or.inr ⟨m, after, Or.inl (by rw [remains]; intro nope; cases nope)⟩))
  have sameRun (m : Nat) (after : n ≤ m) : ¬ IssueReplaced r m owed.key :=
    fun gone => noOutcome (Or.inr ⟨m, after, Or.inr (Or.inl gone)⟩)
  have currentAt := R9A.noReplacementKeepsCurrent r n owed.key (nativeSilentReaderHasCurrentRun r boot n reader owed.key stamped) sameRun
  have notWaiting (m : Nat) (after : n ≤ m) : ¬ (world (r.state m)).openPersonWait owed.key := by
    intro wait
    exact noOutcome (Or.inr ⟨m, after, Or.inr (Or.inr (Or.inl
      (currentOpenWaitDischargesWorkSilence r input boot causal temporal.1 m id owed (known m after)
        (noDecision m after) (currentAt m after) wait)))⟩)
  have noSelected (m : Nat) (after : n ≤ m) : r.event m ≠ .replaceSilent id reader := by
    intro selected
    obtain ⟨stamp, wrote, sampled, grace, ended, owing⟩ := selectedReplacementSettlesDueWork r boot n m id owed reader saved after selected
    exact noOutcome (Or.inr ⟨m, after, Or.inr (Or.inr (Or.inr (Or.inr (Or.inr
      ⟨stamp, wrote, sampled, m, Nat.le_refl _, Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr
        ⟨grace, ended, Or.inl owing⟩)))))⟩))))⟩)
  rcases firstSilentReaderInterruption r input boot causal limits config n reader owed.key stamped with stable | ⟨m, after, interval, event⟩
  · have inherited := uninterruptedReaderOffersInheritedNudges r boot limits config n id owed reader
      (fun m after => ⟨known m after, noDecision m after, (stable m after).1, (stable m after).2⟩)
    have notRetained (m : Nat) (after : n ≤ m) : (r.state m).native.workers.retained (id, owed.deadline) = none := by
      apply Classical.byContradiction
      intro retained
      obtain ⟨write, earlier, record, selected, checked, _⟩ := retainedDueDutyDischargesSilence r input boot m id owed (known m after) retained
      by_cases before : write < n
      · exact noOutcome (Or.inl ⟨write, before, record, selected, checked, saved⟩)
      have fromStart : n ≤ write := by omega
      obtain ⟨⟨stamp, wrote, sampled⟩, exactRetain⟩ := retainedWhileReaderRunsDischargesWorkSilence r input boot limits config
        write id owed reader (known write fromStart) (stable write fromStart).2.1 record selected
      exact noOutcome (Or.inr ⟨write, fromStart, Or.inr (Or.inr (Or.inr (Or.inr (Or.inr
        ⟨stamp, wrote, sampled, write, Nat.le_refl _, Or.inr (Or.inr (Or.inl exactRetain))⟩))))⟩)
    obtain ⟨row, found, _, _, _, _⟩ := stamped.2.1
    have mode := R9A.existingIssueKeepsMode r boot n owed.key.issue row found
    obtain ⟨m, after, chosen⟩ := stableReaderEventuallyReplaces r boot n id owed reader limits temporal config mode due inherited
      (fun k after _ => ⟨known k after, noDecision k after, (stable k after).1, (stable k after).2,
        notWaiting k after, notRetained k after⟩)
    exact noSelected m after chosen
  · have reading := (interval m after (Nat.le_refl _)).2
    have depart (action : SilenceDepartureAction (r.event m) id reader)
        (departed : ReaderDepartsAt (r.state m) (r.state (m+1)) owed.key reader)
        (ended : (world (r.state (m+1))).daemon.attempts reader = some ⟨owed.key, .architect, .ended⟩)
        (kept : (world (r.state (m+1))).dispatch.obligations id = some owed)
        (openNext : (world (r.state (m+1))).dispatch.decided id = none)
        (sameNudge : (world (r.state (m+1))).daemon.nudged id = (world (r.state m)).daemon.nudged id)
        (owedNext : ArchitectOwed (r.state (m+1)) owed.key ∨ PermittedSilentWait r (project r input) (m+1) owed.key id owed) :
        False := by
      have continued := departures m id owed reader reading action (known m after) openNext owedNext
      exact noOutcome (Or.inr ⟨m, after, Or.inr (Or.inr (Or.inr (Or.inl
        ⟨action, departed, reading, ended, known m after, kept, noDecision m after, openNext, sameNudge, owedNext, continued⟩)))⟩)
    rcases event with ⟨target, fence⟩ | replaced | ordinary | ⟨other, replaced⟩
    · have held := currentArchitectHasAdmittedSlot r boot m reader owed.key (currentAt m after) reading.1
      have switched := cutovers m id owed _ target fence (currentAt m after) held (known m after)
        (fun k lower => ⟨sameRun k (Nat.le_trans after lower), noDecision k (Nat.le_trans after lower), notWaiting k (Nat.le_trans after lower)⟩)
      exact noOutcome (Or.inr ⟨m, after, Or.inr (Or.inr (Or.inr (Or.inr (Or.inl switched))))⟩)
    · have lost : ¬ (timed (r.state (m+1))).current owed.key := fun still =>
        currentIssueCannotAlreadyBeReplaced r boot (m+1) owed.key still replaced
      exact sameRun (m+1) (Nat.le_trans after (Nat.le_succ _))
        (selectedTerminalLossWritesReplacement r m owed.key (currentAt m after) lost)
    · obtain ⟨departed, ended, kept, openNext, sameNudge, owedNext⟩ := actualOrdinaryEndKeepsSilentDebt r input boot causal temporal.1
        limits m (config m) id owed reader ordinary reading (known m after) (noDecision m after)
      exact depart (Or.inl ordinary) departed ended kept openNext sameNudge owedNext
    · by_cases same : other = id
      · subst other; exact noSelected m after replaced
      · obtain ⟨action, departed, ended, kept, openNext, sameNudge, owedNext⟩ := competingReplacementKeepsSilentDebt r boot
          m id other owed reader same replaced reading (known m after) (noDecision m after)
        exact depart action departed ended kept openNext sameNudge (Or.inl owedNext)

#print axioms silentReplacementFromExactContinuations

end Engine.V7.Contracts.Proofs.R9BSilent
