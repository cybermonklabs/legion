import Engine.Proofs.R9.NativeStampFrame
import Engine.Proofs.R9ADelivery.FirstFence
import Engine.Proofs.R9ADelivery.AuthorityExit
import Engine.Proofs.R9.WakeCurrentFrame

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

private def SilentEra (r : Runner Original) (n : Nat) (key : EscalationKey) : Nat :=
  ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).epoch

private def ReaderBreak (r : Runner Original) (n : Nat) (key : EscalationKey) (reader : SessionId) (m : Nat) : Prop :=
  (∃ target, IssueFenceAt r key.issue (SilentEra r n key) m .a2 target) ∨
  ¬ (timed (r.state (m+1))).current key ∨ ¬ (world (r.state (m+1))).currentArchitect key reader

private theorem firstReaderBreakWithin (r : Runner Original) (n : Nat) (key : EscalationKey)
    (reader : SessionId) (bound : Nat)
    (someBreak : ∃ m, n ≤ m ∧ m ≤ bound ∧ ReaderBreak r n key reader m) :
    ∃ m, n ≤ m ∧ m ≤ bound ∧ ReaderBreak r n key reader m ∧
      ∀ j, n ≤ j → j < m → ¬ ReaderBreak r n key reader j := by
  classical
  induction bound with
  | zero =>
    obtain ⟨m, lower, upper, interrupted⟩ := someBreak
    exact ⟨m, lower, upper, interrupted, by intro j first earlier; omega⟩
  | succ bound prior =>
    by_cases already : ∃ m, n ≤ m ∧ m ≤ bound ∧ ReaderBreak r n key reader m
    · obtain ⟨m, lower, upper, interrupted, first⟩ := prior already
      exact ⟨m, lower, Nat.le_trans upper (Nat.le_succ _), interrupted, first⟩
    · obtain ⟨m, lower, upper, interrupted⟩ := someBreak
      exact ⟨m, lower, upper, interrupted, fun j a b chose => already ⟨j, a, by omega, chose⟩⟩

private theorem currentAndReaderThrough (r : Runner Original) (n m : Nat) (key : EscalationKey) (reader : SessionId)
    (current : (timed (r.state n)).current key) (running : (world (r.state n)).currentArchitect key reader)
    (lower : n ≤ m) (whole : ∀ j, n ≤ j → j < m → ¬ ReaderBreak r n key reader j) :
    (timed (r.state m)).current key ∧ (world (r.state m)).currentArchitect key reader := by
  classical
  by_cases same : n = m
  · subst m; exact ⟨current, running⟩
  · have step : m - 1 + 1 = m := by omega
    constructor
    · apply Classical.byContradiction
      intro lost
      exact whole (m-1) (by omega) (by omega) (Or.inr (Or.inl (step.symm ▸ lost)))
    · apply Classical.byContradiction
      intro lost
      exact whole (m-1) (by omega) (by omega) (Or.inr (Or.inr (step.symm ▸ lost)))

private theorem readerKeepsInstalledStamp (r : Runner Original) {limits : Limits}
    (config : (r.state 0).native.limits = some limits) (n m : Nat) (key : EscalationKey) (reader : SessionId)
    (current : (timed (r.state n)).current key) (running : NativeSilentArchitect (r.state n) key reader)
    (lower : n ≤ m) (whole : ∀ j, n ≤ j → j < m → ¬ ReaderBreak r n key reader j) :
    NativeSilentArchitect (r.state m) key reader := by
  have stays (j : Nat) (after : n ≤ j) (before : j ≤ m) := currentAndReaderThrough r n j key reader current running.1 after
    (fun k atStart beforeJ => whole k atStart (Nat.lt_of_lt_of_le beforeJ before))
  obtain ⟨owned, era⟩ := R9ADelivery.nativeOwnerThroughFenceFreeInterval r config n m key lower running.2.1
    (fun j a b => (stays j a b).1) (fun j a b target atFence => whole j a b (Or.inl ⟨target, atFence⟩))
  have stamp := R9.queuedEffectPersists r n key.issue (.start, reader) _ running.2.2 m lower
  exact ⟨(stays m lower (Nat.le_refl _)).2, owned, era.symm ▸ stamp⟩

/-- The first interrupted native reader interval ends at the actual fence,
run replacement, or removal of this exact attempt. Until that edge both the
reader and native start stamp remain current; receipt service need not
finish before the interruption is found. -/
theorem exactSilentReaderWindow (r : Runner Original) (boot : Boots r) {limits : Limits}
    (config : (r.state 0).native.limits = some limits) (n : Nat) (key : EscalationKey) (reader : SessionId)
    (current : (timed (r.state n)).current key) (running : NativeSilentArchitect (r.state n) key reader) :
    (∀ m ≥ n, (timed (r.state m)).current key ∧ NativeSilentArchitect (r.state m) key reader) ∨
    ∃ m ≥ n,
      (∀ j, n ≤ j → j ≤ m → (timed (r.state j)).current key ∧ NativeSilentArchitect (r.state j) key reader) ∧
      ((∃ target, IssueFenceAt r key.issue (SilentEra r n key) m .a2 target) ∨
        IssueReplaced r (m+1) key ∨
        (world (r.state (m+1))).daemon.attempts reader = some ⟨key, .architect, .ended⟩) := by
  classical
  by_cases interrupted : ∃ k ≥ n, ReaderBreak r n key reader k
  · obtain ⟨last, since, cut⟩ := interrupted
    obtain ⟨m, lower, _, stopped, first⟩ := firstReaderBreakWithin r n key reader last
      ⟨last, since, Nat.le_refl _, cut⟩
    have before : ∀ j, n ≤ j → j ≤ m → (timed (r.state j)).current key ∧ NativeSilentArchitect (r.state j) key reader := by
      intro j after beforeBreak
      have whole := fun k a b => first k a (Nat.lt_of_lt_of_le b beforeBreak)
      exact ⟨(currentAndReaderThrough r n j key reader current running.1 after whole).1,
        readerKeepsInstalledStamp r config n j key reader current running after whole⟩
    refine Or.inr ⟨m, lower, before, ?_⟩
    obtain ⟨present, owned⟩ := before m lower (Nat.le_refl _)
    rcases stopped with fenced | obsolete | departed
    · exact Or.inl fenced
    · exact Or.inr (Or.inl (by
        apply Classical.byContradiction
        intro same
        exact obsolete (R9.currentPersistsUnlessReplaced r m key present same)))
    · exact Or.inr (Or.inr (R9ADelivery.architectLossEndsExactAttempt r boot m key reader owned.1 departed))
  · refine Or.inl fun m lower => ?_
    have whole : ∀ j, n ≤ j → j < m → ¬ ReaderBreak r n key reader j :=
      fun j after _ cut => interrupted ⟨j, after, cut⟩
    exact ⟨(currentAndReaderThrough r n m key reader current running.1 lower whole).1,
      readerKeepsInstalledStamp r config n m key reader current running lower whole⟩

#print axioms exactSilentReaderWindow

end Engine.V7.Contracts.Proofs.R9BSilent
