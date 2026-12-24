import Engine.Proofs.R9.WakeTerminal
import Engine.Proofs.R9.WakePendingResult
import Engine.Proofs.R9.RunningArchitect

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

/-- An actual wake successor either has no live architect, has a real
running reader, or has precisely the still-pending architect ticket.
The last case exposes the answer source for the ticket settlement proof. -/
theorem exactWakeSuccessor (r : Runner Original) (input : InputTrace) (boot : Boots r) (terminal : r9C r)
    (n m : Nat) (key : EscalationKey) (ask : Nat) (wake : ExactNativeWake r n m key ask) (later : n ≤ m)
    (limits : Limits) (initial : (r.state 0).native.limits = some limits) :
    ArchitectOwed (r.state (m + 1)) key ∨
    (∃ attempt id, (world (r.state (m + 1))).currentArchitect key attempt ∧ DutyOpen (r.state (m + 1)) key id) ∨
    (∃ attempt owed since, (world (r.state (m + 1))).currentArchitect key attempt ∧
      (r.state m).native.duties.sources owed = some (.answer ask, key) ∧
      (world (r.state m)).dispatch.decided owed ≠ none ∧ (r.state (m + 1)).native.choice.candidate key since) ∨
    (∃ id ticket owed record, (timed (r.state (m + 1))).pending id ticket ∧ ticket.key = key ∧
      ticket.role = .architect ∧ (r.state (m + 1)).native.duties.sources owed = some (.answer ask, key) ∧
      (world (r.state (m + 1))).dispatch.obligations owed = some record ∧ record.key = key) ∨
    WakePendingTerminal r (m + 1) key := by
  have configured := (r.configurationIsImmutable m).trans initial
  by_cases live : LiveOrReplacing (world (r.state (m + 1))) key
  · obtain ⟨id, attempt, found, sameKey, role, phase | phase⟩ := live
    · have running : attempt = ⟨key, .architect, .running⟩ := by cases attempt; simp_all
      subst attempt
      have reader := runningArchitectBearsAuthority r input boot limits initial (m + 1) id key found
      rcases exactWakeWithLiveReaderProgress r boot terminal n m key ask wake later limits configured id reader with
        duty | choice | request
      · exact Or.inr (Or.inl duty)
      · exact Or.inr (Or.inr (Or.inl choice))
      · exact Or.inr (Or.inr (Or.inr (Or.inr request)))
    · have pending : attempt = ⟨key, .architect, .pending⟩ := by cases attempt; simp_all
      subst attempt
      obtain ⟨ticket, ticketPending, keyMatches, roleMatches⟩ := pendingAttemptHasTicket r boot (m + 1) id key .architect found
      obtain ⟨_, _, _, _, _, _, owed, record, belongs, history⟩ := wake
      have origin := history (m + 1) (Nat.le_trans later (Nat.le_succ m)) (Nat.le_refl _)
      exact Or.inr (Or.inr (Or.inr (Or.inl ⟨id, ticket, owed, record, ticketPending, keyMatches, roleMatches,
        origin.1, origin.2, belongs⟩)))
  · exact Or.inl (exactWakeOwesArchitect r n m key ask wake limits configured live)

#print axioms exactWakeSuccessor

end Engine.V7.Contracts.Proofs.R9
