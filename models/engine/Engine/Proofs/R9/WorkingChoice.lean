import Engine.Proofs.R9.ChoiceOpening
import Engine.Proofs.R9.QuietReplay
import Engine.Proofs.Ownership.FiniteRows
import Engine.Proofs.R9.ChoiceHistory

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

/-- A recurring opportunity for the same idle choice selects a fresh
canonical work obligation with its original onset, not its handler time. -/
theorem recurringIdleChoiceOpens (r : Runner Original) (boot : Boots r) (service : Temporal r)
    (limits : Limits) (configured : ∀ m, (r.state m).native.limits = some limits)
    (n : Nat) (key : EscalationKey) (since : Nat)
    (stable : ∀ m ≥ n, (r.state m).native.choice.candidate key since ∧ NativeChoice.idleScope (timed (r.state m)) key) :
    PendingChoice r n key := by
  obtain ⟨_, _, _, _, _, _, _, _, choices, _⟩ := service.2.1
  obtain ⟨m, later, _, owed, selected⟩ := choices key n (by
    intro k lower
    obtain ⟨m, after, quiet⟩ := nextQuietSample r limits k configured
    obtain ⟨candidate, idle⟩ := stable m (Nat.le_trans lower after)
    obtain ⟨owed, fresh, undecided⟩ := Ownership.freshUndecidedOwedAt r boot m
    have pinned : r.policy m = Original := by simp [Runner.policy]
    let s := r.state m
    let t := { s with
      fleet := NativeChoice.openOwed s.fleet key owed since (limits.choice key.issue)
      native := { s.native with choice := s.native.choice.openChoice key owed } }
    refine ⟨m, after, .openChoice key owed, t, ⟨owed, rfl⟩, ?_, ?_⟩
    · rw [pinned]
      exact .openChoice s key owed since limits (configured m) candidate idle fresh undecided
    · rw [pinned]
      exact Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, quiet])))
  obtain ⟨earlier, atChoice, fresh, emitted, obligation⟩ := selectedChoiceOpensExactDebt r m key owed selected
  have same := choiceCandidateHasOneOnset r boot m key earlier since atChoice (stable m later).1
  subst earlier
  exact ⟨since, (stable n (Nat.le_refl _)).1, m, later, atChoice,
    Or.inl ⟨owed, selected, fresh, emitted, obligation⟩⟩

/-- Either the exact candidate reaches a real opening or the first
authoritative invalidation is the one that supersedes its original clock. -/
theorem pendingChoiceOfObservedSupersession (r : Runner Original) (boot : Boots r) (service : Temporal r)
    (limits : Limits) (configured : ∀ m, (r.state m).native.limits = some limits)
    (n : Nat) (key : EscalationKey) (since : Nat)
    (initial : (r.state n).native.choice.candidate key since)
    (scope : ∀ m ≥ n, (r.state m).native.choice.candidate key since →
      NativeChoice.idleScope (timed (r.state m)) key)
    (authoritative : ∀ m ≥ n, (r.state m).native.choice.candidate key since →
      (r.state (m + 1)).native.choice.superseded key since →
      ¬ NativeChoice.idleScope (timed (r.state (m + 1))) key →
      IssueReplaced r (m + 1) key ∨ (∃ ask, CurrentWait (r.state (m + 1)) key ask) ∨
        (∃ duty, DutyOpen (r.state (m + 1)) key duty) ∨
        ∃ id req, (fleet (r.state (m + 1))).finalRequests id = some req ∧
          req.key = key ∧ (fleet (r.state (m + 1))).finalReplies id = none) :
    PendingChoice r n key := by
  apply Classical.byContradiction
  intro absent
  have stable (d : Nat) : (r.state (n + d)).native.choice.candidate key since := by
    induction d with
    | zero => exact initial
    | succ d prior =>
      apply Classical.byContradiction
      intro lost
      have later : n ≤ n + d := Nat.le_add_right _ _
      rcases choiceCandidateLossNamesWriter r (n + d) key since prior lost with ⟨owed, selected⟩ | ⟨marked, idle⟩
      · obtain ⟨actualSince, candidate, fresh, emitted, written⟩ :=
          selectedChoiceOpensExactDebt r (n + d) key owed selected
        have same := choiceCandidateHasOneOnset r boot (n + d) key actualSince since candidate prior
        subst actualSince
        exact absent ⟨since, initial, n + d, later, prior, Or.inl ⟨owed, selected, fresh, emitted, written⟩⟩
      · exact absent ⟨since, initial, n + d, later, prior, Or.inr
          ⟨lost, marked, authoritative (n + d) later prior marked idle⟩⟩
  apply absent
  apply recurringIdleChoiceOpens r boot service limits configured n key since
  intro m later
  obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le later
  exact ⟨stable d, scope _ (Nat.le_add_right _ _) (stable d)⟩

#print axioms pendingChoiceOfObservedSupersession

#print axioms recurringIdleChoiceOpens

end Engine.V7.Contracts.Proofs.R9
