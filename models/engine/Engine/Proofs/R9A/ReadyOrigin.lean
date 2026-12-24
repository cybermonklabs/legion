import Engine.Contracts
import Engine.Proofs.R9A.StartOrigin
import Engine.Proofs.FairContinuation.ClockFrame

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private theorem captureGapKeepsSaved (s : RuleRunner.NativeState) (f t : TimedFleet.State) (e : GapControls.Event) :
    (s.captureGap f e t).savedReady = s.savedReady := by
  unfold RuleRunner.NativeState.captureGap
  split
  · rfl
  · cases e <;> rfl

private def SavedChange (s t : RuleRunner.State) (event : RuleRunner.Event) (id : SessionId) : Prop :=
  t.native.savedReady id = s.native.savedReady id ∨
  (∃ frame, event = .retainReady id ∧ s.native.pendingInput = some (.ready id) ∧
    Original.deferReady s id frame ∧ t.native.savedReady id = some frame) ∨
  ((event = .recoverReady id ∨ event = .retireReady id) ∧ t.native.savedReady id = none)

private theorem savedChange {s t : RuleRunner.State} {p event} (move : RuleRunner.Step Original s p event t)
    (id : SessionId) : SavedChange s t event id := by
  cases move <;> try exact Or.inl rfl
  case gap => exact Or.inl (congrFun (captureGapKeepsSaved _ _ _ _) _)
  case ingress => cases ‹RuleRunner.Ingress› <;> exact Or.inl rfl
  case releaseEndInput =>
    unfold RuleRunner.NativeState.recordReleaseEnd
    split <;> exact Or.inl rfl
  case retainReady attempt frame buffered retain =>
    by_cases same : id = attempt
    · subst id
      exact Or.inr (Or.inl ⟨frame, rfl, buffered, retain, by simp [put]⟩)
    · exact Or.inl (by simp [put, same])
  case recoverReady attempt frame next saved live current receives keeps drain =>
    by_cases same : id = attempt
    · subst id
      exact Or.inr (Or.inr ⟨Or.inl rfl, by simp [put]⟩)
    · exact Or.inl (by simp [put, same] <;> rfl)
  case retireReady attempt frame saved obsolete =>
    by_cases same : id = attempt
    · subst id
      exact Or.inr (Or.inr ⟨Or.inr rfl, by simp [put]⟩)
    · exact Or.inl (by simp [put, same])

private theorem savedChangeAt (r : Runner Original) (n : Nat) (id : SessionId) :
    SavedChange (r.state n) (r.state (n + 1)) (r.event n) id := by
  have valid := r.valid n
  cases tag : r.senderEvent n with
  | none =>
    rw [tag] at valid
    have policy : r.policy n = Original := by simp [Runner.policy]
    have step : RuleRunner.Step (r.policy n) (r.state n) (r.owner n) (r.event n) (r.state (n + 1)) := valid.1
    rw [policy] at step
    exact savedChange step id
  | some a =>
    have same := ((r.senderMoveAt n a).mp tag).2.1
    exact Or.inl (congrArg (fun s => s.native.savedReady id) same)

/-- Retention is an exact write from a buffered timely input and cannot be
faked by clock ticks, boot, or later duplicate input. -/
theorem savedReadyComesFromExactRetention (r : Runner Original) (boot : Boots r) (n id : Nat)
    (frame : RuleRunner.SavedReady) (known : (r.state n).native.savedReady id = some frame) :
    ∃ retained < n, r.event retained = .retainReady id ∧
      (r.state retained).native.pendingInput = some (.ready id) ∧
      Original.deferReady (r.state retained) id frame ∧
      (r.state (retained + 1)).native.savedReady id = some frame := by
  induction n with
  | zero =>
    have empty : (r.state 0).native = { limits := (r.state 0).native.limits } := boot.2.2.2.2.2
    rw [empty] at known
    cases known
  | succ n prior =>
    rcases savedChangeAt r n id with same | ⟨actual, label, buffered, guard, wrote⟩ | ⟨_, cleared⟩
    · obtain ⟨m, priorTo, saved⟩ := prior (same.symm.trans known)
      exact ⟨m, Nat.lt_succ_of_lt priorTo, saved⟩
    · have sameFrame := Option.some.inj (wrote.symm.trans known)
      subst actual
      exact ⟨n, Nat.lt_succ_self _, label, buffered, guard, wrote⟩
    · cases cleared.symm.trans known

/-- Until one exact handler clears it, the stored per-attempt frame survives
all steps, including raw duplicates and unrelated recovery. -/
theorem savedReadyPersistsUntilExactHandler (r : Runner Original) (n id : Nat)
    (frame : RuleRunner.SavedReady) (saved : (r.state n).native.savedReady id = some frame)
    (noRecover : r.event n ≠ .recoverReady id) (noRetire : r.event n ≠ .retireReady id) :
    (r.state (n + 1)).native.savedReady id = some frame := by
  rcases savedChangeAt r n id with same | ⟨_, _, _, guard, _⟩ | ⟨read | drop, _⟩
  · exact same.trans saved
  · cases guard.2.2.1.symm.trans saved
  · exact (noRecover read).elim
  · exact (noRetire drop).elim

/-- After the exact ticket's deadline, a later stored ready frame must
already have been stored; another input cannot create a timely frame. -/
theorem savedReadyAfterDeadlineWasAlreadyStored (r : Runner Original) (n m id : Nat) (ticket : StartClock)
    (stored : (timed (r.state n)).starts id = some ticket) (elapsed : ticket.dueAt ≤ (timed (r.state n)).now)
    (later : n ≤ m) (frame : RuleRunner.SavedReady) (saved : (r.state m).native.savedReady id = some frame) :
    (r.state n).native.savedReady id = some frame := by
  obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  have clock (d : Nat) : ticket.dueAt ≤ (timed (r.state (n + d))).now := by
    induction d with
    | zero => exact elapsed
    | succ d old => exact Nat.le_trans old (FairContinuation.composedClockMonotone (r.valid (n + d)))
  induction d with
  | zero => exact saved
  | succ d earlier =>
    apply earlier
    rcases savedChangeAt r (n+d) id with same | ⟨actual, _, _, guard, _⟩ | ⟨_, absent⟩
    · exact same.symm.trans saved
    · have valid := guard.2.2.2.2.1
      have row := startTicketPersists r n id ticket stored (n+d) (Nat.le_add_right _ _)
      have exactTicket : actual.ticket = ticket := Option.some.inj (valid.1.1.symm.trans row)
      have timely := valid.2.2.2.1
      rw [guard.2.2.2.1, exactTicket] at timely
      exact (Nat.not_lt_of_ge (clock d) timely).elim
    · cases absent.symm.trans saved

#print axioms savedReadyAfterDeadlineWasAlreadyStored

#print axioms savedReadyComesFromExactRetention
#print axioms savedReadyPersistsUntilExactHandler

end Engine.V7.Contracts.Proofs.R9A
