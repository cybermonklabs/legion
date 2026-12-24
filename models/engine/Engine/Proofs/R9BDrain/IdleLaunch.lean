import Engine.Proofs.R9A.AuthoredStart
import Engine.Proofs.R9A.AttemptDebt

namespace Engine.V7.Contracts.Proofs.R9BDrain

open Engine.V6 TimedFleet

/-- A later live architect on the exact run, after a known idle sample,
needs its own actual start. The pre-launch cut exposes native responsibility. -/
theorem architectReappearsOnlyAfterOwedCut (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (limits : Limits) (config : (r.state 0).native.limits = some limits)
    (first last : Nat) (key : EscalationKey) (ordered : first ≤ last)
    (idle : ¬ LiveOrReplacing (world (r.state first)) key)
    (live : LiveOrReplacing (world (r.state last)) key) :
    ∃ j, first ≤ j ∧ j < last ∧ ArchitectOwed (r.state j) key := by
  obtain ⟨id, current, found, same, role, phase⟩ := live
  obtain ⟨ticket, saved, ticketKey, ticketRole⟩ := R9A.attemptTicketMatches r boot last id current found
  have keyEq := ticketKey.trans same
  have roleEq := ticketRole.trans role
  obtain ⟨launch, before, written⟩ := R9A.startTicketOrigin r boot last id ticket saved
  have earlier : first ≤ launch := by
    by_cases late : first ≤ launch
    · exact late
    · have start := R9A.startTicketPersists r (launch+1) id ticket written.2.1 first (by omega)
      obtain ⟨prior, beforeFound, priorKey, priorRole⟩ := R9A.storedStartHasExactAttempt r boot first id ticket start
      have ended : prior.phase = .ended := by
        cases p : prior.phase with
        | ended => rfl
        | pending => exact (idle ⟨id, prior, beforeFound, priorKey.trans keyEq, priorRole.trans roleEq, Or.inr p⟩).elim
        | running => exact (idle ⟨id, prior, beforeFound, priorKey.trans keyEq, priorRole.trans roleEq, Or.inl p⟩).elim
      have still := R9A.endedAttemptPersists r first id prior beforeFound ended last ordered
      have eq := Option.some.inj (still.symm.trans found)
      have actuallyEnded := (congrArg Attempt.phase eq).symm.trans ended
      rcases phase with running | pending
      · cases actuallyEnded.symm.trans running
      · cases actuallyEnded.symm.trans pending
  obtain ⟨_, offered | worker⟩ := R9A.writtenStartWasSubmitted r (project r input) limits config launch id ticket written
  · have owes := offered.2.1
    exact ⟨launch, earlier, before, keyEq ▸ owes⟩
  · cases roleEq.symm.trans worker.1

#print axioms architectReappearsOnlyAfterOwedCut

end Engine.V7.Contracts.Proofs.R9BDrain
