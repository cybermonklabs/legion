import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

def completeAt (s : RuleRunner.State) (i : IssueId) (address : NativeDrain.Addr) : RuleRunner.State :=
  { s with
    native := { s.native with drain := s.native.drain.setRows i
      ((s.native.drain.rows i).dispose address .completed) }
    gap := s.gap.map fun cursor => { cursor with published := cursor.published + 1 } }

theorem completeAtStep (s : RuleRunner.State) (i : IssueId) (address : NativeDrain.Addr)
    (effect : OpaqueModeDrain.Effect) (stamp : Nat)
    (unattached : s.modeIssue = none) (drain : NativeDrain.InDrain s.native.drain s.fleet i)
    (pending : NativeDrain.Open s.native.drain i address effect)
    (receipt : (s.native.drain.rows i).receipts address = some stamp)
    (prior : stamp < (s.native.drain.ledger s.fleet i).epoch) :
    RuleRunner.Step Original s .dispatch (.drain (.complete i address)) (completeAt s i address) := by
  have edge := NativeDrain.Step.complete _ _ i address effect stamp drain pending receipt prior
  exact .drain s rfl edge (by intro j h; rw [unattached] at h; cases h)
    (Or.inr (Or.inl rfl)) trivial

private theorem completesEffects {s : RuleRunner.State} {i : IssueId} {address : NativeDrain.Addr} :
    ((completeAt s i address).native.drain.rows i).effects = (s.native.drain.rows i).effects := by
  simp [completeAt, NativeDrain.State.setRows, NativeDrain.Rows.dispose, put]

private theorem completesReceipts {s : RuleRunner.State} {i : IssueId} {address : NativeDrain.Addr} :
    ((completeAt s i address).native.drain.rows i).receipts = (s.native.drain.rows i).receipts := by
  simp [completeAt, NativeDrain.State.setRows, NativeDrain.Rows.dispose, put]

private theorem completesDisposition {s : RuleRunner.State} {i : IssueId} {address other : NativeDrain.Addr} :
    ((completeAt s i address).native.drain.rows i).dispositions other =
      if other = address then some .completed else (s.native.drain.rows i).dispositions other := by
  simp [completeAt, NativeDrain.State.setRows, NativeDrain.Rows.dispose, put]

/-- Settle all actual receipt-bearing addresses of the first fenced round.
The proof consumes existing native receipt rows, not synthetic completions;
only the ordinary disposition table and the Dispatch publication cursor change. -/
theorem completeReceiptedAddresses (s : RuleRunner.State) (i : IssueId) (addresses : List NativeDrain.Addr)
    (distinct : addresses.Nodup) (unattached : s.modeIssue = none)
    (drain : NativeDrain.InDrain s.native.drain s.fleet i)
    (receipts : ∀ address ∈ addresses, ∃ effect stamp,
      NativeDrain.Open s.native.drain i address effect ∧ (s.native.drain.rows i).receipts address = some stamp ∧
      stamp < (s.native.drain.ledger s.fleet i).epoch) :
    ∃ t, RuleRunner.Path Original s t ∧ t.fleet = s.fleet ∧ t.modeIssue = s.modeIssue ∧
      t.native.drain.control = s.native.drain.control ∧ t.native.dutyDrain = s.native.dutyDrain ∧
      (t.native.drain.rows i).effects = (s.native.drain.rows i).effects ∧
      (∀ address, (t.native.drain.rows i).dispositions address =
        if address ∈ addresses then some .completed else (s.native.drain.rows i).dispositions address) ∧
      t.gap = s.gap.map fun cursor => { cursor with published := cursor.published + addresses.length } := by
  induction addresses generalizing s with
  | nil => exact ⟨s, .initial, rfl, rfl, rfl, rfl, rfl, by simp, by cases s.gap <;> rfl⟩
  | cons address rest ih =>
    obtain ⟨effect, stamp, pending, receipt, prior⟩ := receipts address (List.mem_cons_self ..)
    let first := completeAt s i address
    have sameControl : (first.native.drain.ledger first.fleet i).toControl =
        (s.native.drain.ledger s.fleet i).toControl := rfl
    have firstEdge := completeAtStep s i address effect stamp unattached drain pending receipt prior
    have laterDrain : NativeDrain.InDrain first.native.drain first.fleet i := by
      obtain ⟨live, old, target, phase⟩ := drain
      exact ⟨live, old, target, phase⟩
    have restReceipts : ∀ other ∈ rest, ∃ effect stamp,
        NativeDrain.Open first.native.drain i other effect ∧ (first.native.drain.rows i).receipts other = some stamp ∧
        stamp < (first.native.drain.ledger first.fleet i).epoch := by
      intro other member
      obtain ⟨effect, stamp, openRow, found, older⟩ := receipts other (List.mem_cons_of_mem _ member)
      obtain ⟨saved, matches, absent, kind⟩ := openRow
      have apart : other ≠ address := fun same => (List.nodup_cons.mp distinct).1 (same ▸ member)
      exact ⟨effect, stamp, ⟨by rw [completesEffects]; exact saved, matches,
        by rw [completesDisposition, ite_eq_right apart]; exact absent, kind⟩,
        by rw [completesReceipts]; exact found, by rw [show (first.native.drain.ledger first.fleet i).epoch =
          (s.native.drain.ledger s.fleet i).epoch from congrArg NativeDrain.Control.epoch sameControl]; exact older⟩
    obtain ⟨t, path, f, mode, control, duty, effects, dispositions, gap⟩ := ih first (List.nodup_cons.mp distinct).2
      unattached laterDrain restReceipts
    have lifted : RuleRunner.Path Original s t := by
      induction path with
      | initial => exact .next .initial firstEdge
      | next _ edge ih => exact .next ih edge
    refine ⟨t, lifted, f, mode, control, duty, effects.trans completesEffects, ?_, ?_⟩
    · intro other
      rw [dispositions, completesDisposition]
      by_cases member : other ∈ rest <;> simp [member]
    · rw [gap]
      change (s.gap.map _).map _ = _
      cases s.gap <;> simp [first, completeAt, Nat.add_assoc, Nat.add_comm, Nat.add_left_comm]

#print axioms completeReceiptedAddresses
#print axioms completeAt
#print axioms completeAtStep

end Engine.V7.Contracts.Proofs.R9
