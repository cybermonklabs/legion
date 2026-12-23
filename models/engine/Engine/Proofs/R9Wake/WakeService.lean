import Engine.Proofs.R9.PersonWake
import Engine.Proofs.R9.WakeSelected

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private abbrev wakeEvent (issue : IssueId) : TimedFleet.Event := .base (.engine (.engine (.wakePersonWait issue)))

private theorem keepsModeLater (r : Runner Original) (n : Nat)
    (kept : (r.state n).keepsMode (r.state n).fleet) :
    ∀ m ≥ n, (r.state m).keepsMode (r.state m).fleet := by
  have step (k : Nat) : (r.state (n + k)).keepsMode (r.state (n + k)).fleet := by
    induction k with
    | zero => exact kept
    | succ k prior =>
      have valid := r.valid (n + k)
      cases tag : r.senderEvent (n + k) with
      | none =>
        rw [tag] at valid
        exact valid.1.preservesModeAttachment.2 prior
      | some action =>
        have same := ((r.senderMoveAt (n + k) action).mp tag).2.1
        change (r.state (n + k + 1)).keepsMode (r.state (n + k + 1)).fleet
        rw [same]
        exact prior
  intro m after
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le after
  exact step k

/-- Recurring joint opportunities select the exact first native wake. The
registration and reservation are required only up to that selection. -/
theorem recurringJointWakeSelects (r : Runner Original) (n : Nat) (key : EscalationKey) (ask : Nat)
    (service : Services r .daemon fun input => timedEvent input = some (wakeEvent key.issue))
    (waiting : ∀ m ≥ n, (∀ j, n ≤ j → j < m → ¬ Seen r j (wakeEvent key.issue)) →
      RegisteredWait (r.state m) key ask ∧ (world (r.state m)).dispatch.personAnswers ask = some () ∧
      (fleet (r.state m)).hasAdmittedSlot key ∧ (fleet (r.state m)).occupied = (fleet (r.state n)).occupied)
    (source : ∃ owed record, record.key = key ∧
      ∀ m ≥ n, (∀ j, n ≤ j → j < m → ¬ Seen r j (wakeEvent key.issue)) →
        (r.state m).native.duties.sources owed = some (.answer ask, key) ∧
        (world (r.state m)).dispatch.obligations owed = some record)
    (mode : (r.state n).keepsMode (timed (r.state n)))
    (opportunities : (∀ m ≥ n, ¬ Seen r m (wakeEvent key.issue)) → ∀ k ≥ n, ∃ m ≥ k,
      (r.state m).native.pendingInput = none ∧
      RuleRunner.nativeDeciderOwns (r.state m).native.drain (timed (r.state m)) key ∧
      (∀ cursor, (r.state m).gap = some cursor → cursor.connected = true)) :
    ∃ m ≥ n, ExactNativeWake r n m key ask := by
  classical
  have selected : ∃ m ≥ n, Seen r m (wakeEvent key.issue) := by
    by_cases absent : ∃ m ≥ n, Seen r m (wakeEvent key.issue)
    · exact absent
    exfalso
    have never : ∀ m ≥ n, ¬ Seen r m (wakeEvent key.issue) := by
      intro m lower seen
      exact absent ⟨m, lower, seen⟩
    obtain ⟨m, later, _, saw⟩ := service n (by
      intro k lower
      obtain ⟨m, after, quiet, owns, connected⟩ := opportunities never k lower
      have retained := Nat.le_trans lower after
      have ⟨wait, answered, held, _⟩ := waiting m retained (fun j hj _ => never j hj)
      have pinned : r.policy m = Original := by simp [Runner.policy]
      obtain ⟨e, t, label, step, priority, _⟩ := wakeEnabledAtRegisteredWait (r.state m) key ask
        wait answered held owns quiet (keepsModeLater r n mode m retained) connected
      exact ⟨m, after, e, t, label, pinned.symm ▸ step, pinned.symm ▸ priority⟩)
    exact never m later saw
  have earliest (bound : Nat) :
      (∃ m ≤ bound, n ≤ m ∧ Seen r m (wakeEvent key.issue)) →
      ∃ m, n ≤ m ∧ Seen r m (wakeEvent key.issue) ∧
        ∀ j, n ≤ j → j < m → ¬ Seen r j (wakeEvent key.issue) := by
    induction bound with
    | zero =>
      rintro ⟨m, h, lower, saw⟩
      exact ⟨m, lower, saw, by omega⟩
    | succ bound ih =>
      intro witnessed
      by_cases previous : ∃ j ≤ bound, n ≤ j ∧ Seen r j (wakeEvent key.issue)
      · exact ih previous
      · obtain ⟨m, h, lower, saw⟩ := witnessed
        exact ⟨m, lower, saw, fun j hj earlier wake => previous ⟨j, by omega, hj, wake⟩⟩
  obtain ⟨bound, lower, saw⟩ := selected
  obtain ⟨m, later, saw, first⟩ := earliest bound ⟨bound, Nat.le_refl _, lower, saw⟩
  obtain ⟨wait, answered, held, originSlot⟩ := waiting m later first
  have registration : (world (r.state m)).daemon.personWaits key.issue = some ask := by
    obtain ⟨_, _, _, _, registered, _⟩ := wait
    exact registered
  obtain ⟨_, _, cleared, occupied, replies⟩ := selectedWakeFrame r m key.issue ask saw registration
  refine ⟨m, later, saw, wait, answered, cleared, ?_, ?_, ?_⟩
  · simpa only [Fleet.State.hasAdmittedSlot, occupied, replies] using held
  · obtain ⟨res, member, keyMatches, _⟩ := held
    refine ⟨res, ⟨keyMatches, ?_⟩, occupied.symm ▸ member⟩
    intro j lower through
    obtain ⟨waitAt, _, _, slotAt⟩ := waiting j lower (fun k nLe earlier => first k nLe (by omega))
    exact ⟨waitAt, slotAt.symm ▸ (originSlot ▸ member)⟩
  · obtain ⟨owed, record, belongs, atSource⟩ := source
    refine ⟨owed, record, belongs, ?_⟩
    intro j lower through
    by_cases prior : j ≤ m
    · exact atSource j lower (fun k nLe earlier => first k nLe (by omega))
    have atNext : j = m + 1 := by omega
    subst j
    obtain ⟨sourceFrame, dispatchFrame, _⟩ := selectedWakeKeepsDebtAndReader r m key.issue saw
    rw [sourceFrame, dispatchFrame]
    exact atSource m later first

#print axioms recurringJointWakeSelects

end Engine.V7.Contracts.Proofs.R9
