import Engine.Proofs.R9BSilent.SilentProgress

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

private theorem replacementKeepsWorkFacts {s t : RuleRunner.State} {p duty attempt}
    (move : RuleRunner.Step Original s p (.replaceSilent duty attempt) t) :
    (world t).dispatch = (world s).dispatch ∧ (world t).daemon.nudged = (world s).daemon.nudged := by
  cases move
  exact ⟨rfl, rfl⟩

/-- The actual replacement for a different work duty is an exact departure
for this reader and does not consume this work duty's clock or nudge. -/
theorem competingReplacementKeepsSilentDebt (r : Runner Original) (boot : Boots r)
    (n queried selectedDuty : Nat) (owed : OwedRecord) (reader : SessionId)
    (different : selectedDuty ≠ queried) (selected : r.event n = .replaceSilent selectedDuty reader)
    (running : NativeSilentArchitect (r.state n) owed.key reader)
    (stored : (world (r.state n)).dispatch.obligations queried = some owed)
    (openDuty : (world (r.state n)).dispatch.decided queried = none) :
    SilenceDepartureAction (r.event n) queried reader ∧
    ReaderDepartsAt (r.state n) (r.state (n+1)) owed.key reader ∧
    (world (r.state (n+1))).daemon.attempts reader = some ⟨owed.key, .architect, .ended⟩ ∧
    (world (r.state (n+1))).dispatch.obligations queried = some owed ∧
    (world (r.state (n+1))).dispatch.decided queried = none ∧
    (world (r.state (n+1))).daemon.nudged queried = (world (r.state n)).daemon.nudged queried ∧
    ArchitectOwed (r.state (n+1)) owed.key := by
  have move := r.nativeStepAt n _ selected (by intro _ impossible; cases impossible)
  have pinned : r.policy n = Original := by simp [Runner.policy]
  rw [pinned] at move
  obtain ⟨sameDispatch, sameNudges⟩ := replacementKeepsWorkFacts move
  obtain ⟨other, before, keyCurrent, otherReader⟩ := selectedReplacementHasCurrentReader r n selectedDuty reader selected
  have keyEq : other.key = owed.key := congrArg Attempt.key (Option.some.inj (otherReader.2.symm.trans running.1.2))
  obtain ⟨actual, _, found, _, _, _, _, ended⟩ := selectedReplacementEndsAttempt r n selectedDuty reader selected
  have same := Option.some.inj (found.symm.trans before)
  subst actual
  rw [keyEq] at ended
  have lost : ¬ (world (r.state (n+1))).currentArchitect owed.key reader := by
    intro next
    cases ended.symm.trans next.2
  have held := currentArchitectHasAdmittedSlot r boot n reader other.key keyCurrent otherReader
  have owing : ArchitectOwed (r.state (n+1)) owed.key := keyEq ▸
    selectedReplacementOwesArchitect r boot n selectedDuty reader other selected before held otherReader
  have saved : (world (r.state (n+1))).dispatch.obligations queried = some owed := by rw [sameDispatch]; exact stored
  have unhandled : (world (r.state (n+1))).dispatch.decided queried = none := by rw [sameDispatch]; exact openDuty
  exact ⟨Or.inr (Or.inr ⟨selectedDuty, different, selected⟩), ⟨running.1, lost⟩,
    ended, saved, unhandled, congrFun sameNudges queried, owing⟩

#print axioms competingReplacementKeepsSilentDebt

end Engine.V7.Contracts.Proofs.R9BSilent
