import Engine.Proofs.Outbox.IssueBasis

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

private def ViewOrigin (s t : RuleRunner.State) : Prop :=
  ∀ cursor, t.gap = some cursor →
    (∃ prior, s.gap = some prior ∧ cursor.observed = prior.observed) ∨
    cursor.observed = GapControls.Snapshot.read s.fleet

private theorem sameView {s t : RuleRunner.State} (same : t.gap = s.gap) : ViewOrigin s t :=
  fun cursor seen => Or.inl ⟨cursor, same.symm.trans seen, rfl⟩

private theorem mappedView {s t : RuleRunner.State} {refresh : GapControls.Cursor → GapControls.Cursor}
    (same : t.gap = s.gap.map refresh)
    (reads : ∀ cursor, (refresh cursor).observed = cursor.observed ∨
      (refresh cursor).observed = GapControls.Snapshot.read s.fleet) : ViewOrigin s t := by
  intro cursor seen
  rw [same] at seen
  cases prior : s.gap with
  | none => rw [prior] at seen; cases seen
  | some old =>
    rw [prior] at seen
    have eq : refresh old = cursor := Option.some.inj seen
    subst cursor
    rcases reads old with same | current
    · exact Or.inl ⟨old, rfl, same⟩
    · exact Or.inr current

private theorem replayViewOrigin {s t : RuleRunner.State} {p e} (step : RuleRunner.Step Original s p e t) :
    ViewOrigin s t := by
  cases step <;> try exact sameView rfl
  case mode => exact mappedView rfl (fun _ => Or.inl rfl)
  case drain => exact mappedView rfl (fun _ => Or.inl rfl)
  case eligibility => exact mappedView rfl (fun _ => Or.inl rfl)
  case applyStop =>
    apply mappedView rfl
    intro cursor
    split
    · exact Or.inl rfl
    · exact Or.inr rfl
  case gap =>
    expose_names
    intro seen found
    have exactCursor := Option.some.inj found
    subst seen
    cases move <;> first
    | exact Or.inl ⟨cursor, tracked, rfl⟩
    | exact Or.inr rfl

/-- Boot has no observed issues, and every later replay observation is of a
real earlier state. Its issue epoch cannot outrun Dispatch's current row. -/
theorem replayObservedRunEpochNotFuture (r : Runner Original) (boot : Boots r) (n issue ep : Nat)
    (cursor : GapControls.Cursor) (status : IssueStatus)
    (tracked : (r.state n).gap = some cursor) (observed : cursor.observed.issues issue = some (status, ep)) :
    ∃ row, (world (r.state n)).dispatch.issues issue = some row ∧ ep ≤ row.row.basis.epoch := by
  induction n generalizing cursor with
  | zero =>
    obtain ⟨⟨_, _, _, blank⟩, _, initial, _⟩ := boot
    rw [initial cursor tracked, blank] at observed
    cases observed
  | succ n prior =>
    cases sender : r.senderEvent n with
    | some action =>
      have same := ((r.senderMoveAt n action).mp sender).2.1
      rw [same] at tracked ⊢
      exact prior cursor tracked observed
    | none =>
      have actual := r.valid n
      rw [sender] at actual
      rcases replayViewOrigin (by simpa only [Runner.policy, ite_self] using actual.1) cursor tracked with
        ⟨old, known, same⟩ | sampled
      · rw [same] at observed
        obtain ⟨row, found, before⟩ := prior old known observed
        obtain ⟨next, recorded, monotone⟩ := Outbox.issueRunEpochAdvances r n issue row found (n+1) (Nat.le_succ _)
        exact ⟨next, recorded, Nat.le_trans before monotone⟩
      · rw [sampled] at observed
        change ((world (r.state n)).dispatch.issues issue).map _ = some (status, ep) at observed
        cases found : (world (r.state n)).dispatch.issues issue with
        | none => rw [found] at observed; cases observed
        | some row =>
          rw [found] at observed
          have exactEpoch := congrArg Prod.snd (Option.some.inj observed)
          obtain ⟨next, recorded, monotone⟩ := Outbox.issueRunEpochAdvances r n issue row found (n+1) (Nat.le_succ _)
          change row.row.basis.epoch = ep at exactEpoch
          exact ⟨next, recorded, by omega⟩

#print axioms replayObservedRunEpochNotFuture

private theorem obsoleteGapOrigin {s t : RuleRunner.State} {p id}
    (step : RuleRunner.Step Original s p (.gap (.endObsolete id)) t) :
    ∃ cursor, s.gap = some cursor ∧ ∃ issue, (cursor.withFleet s.fleet).olderAttempt issue id := by
  cases step
  expose_names
  cases move
  exact ⟨_, tracked, _, by assumption⟩

/-- Gap retirement cannot end the exact reader of an issue's current run.
Its observed epoch would have to exceed Dispatch's actual epoch. -/
theorem currentReaderCannotBeReplayRetired (r : Runner Original) (boot : Boots r)
    (n : Nat) (key : EscalationKey) (reader : SessionId)
    (current : (timed (r.state n)).current key) (reading : (world (r.state n)).currentArchitect key reader) :
    r.event n ≠ .gap (.endObsolete reader) := by
  intro selected
  have actual := r.nativeStepAt n _ selected (by intro _ impossible; cases impossible)
  have pinned : r.policy n = Original := by simp [Runner.policy]
  rw [pinned] at actual
  obtain ⟨cursor, tracked, issue, attempt, status, ep, found, belongs, _, viewed, older⟩ := obsoleteGapOrigin actual
  have same := Option.some.inj (found.symm.trans reading.2)
  subst attempt
  obtain ⟨row, stored, bound⟩ := replayObservedRunEpochNotFuture r boot n issue ep cursor status tracked viewed
  obtain ⟨now, visible, currentKey, _⟩ := current
  have scope : key.issue = issue := belongs
  rw [scope] at visible
  have sameRow := Option.some.inj (visible.symm.trans stored)
  subst now
  have epoch := congrArg EscalationKey.epoch currentKey
  change key.epoch = row.row.basis.epoch at epoch
  change key.epoch < ep at older
  omega

#print axioms currentReaderCannotBeReplayRetired

end Engine.V7.Contracts.Proofs.R9BSilent
