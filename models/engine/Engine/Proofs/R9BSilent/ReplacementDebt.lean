import Engine.Proofs.R9BSilent.ArchitectUniqueness

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

private theorem replacementHasCurrentReader {s t : RuleRunner.State} {p id attempt}
    (edge : RuleRunner.Step Original s p (.replaceSilent id attempt) t) :
    ∃ owed, (world s).dispatch.obligations id = some owed ∧ s.fleet.current owed.key ∧
      (world s).currentArchitect owed.key attempt := by
  cases edge with
  | replaceSilent _ _ owed _ _ _ stored _ current reader _ _ _ _ _ _ =>
    exact ⟨owed, stored, current, reader⟩

private theorem replacementPreservesObligation {s t : RuleRunner.State} {p id attempt}
    (edge : RuleRunner.Step Original s p (.replaceSilent id attempt) t)
    (owed : OwedRecord) (stored : (world s).dispatch.obligations id = some owed)
    (held : (fleet s).hasAdmittedSlot owed.key)
    (unique : ∀ other phase, (world s).daemon.attempts other = some ⟨owed.key, .architect, phase⟩ →
      phase ≠ .ended → other = attempt) : ArchitectOwed t owed.key := by
  cases edge with
  | replaceSilent _ _ actual _ _ _ found _ current _ _ noWait _ _ owned _ =>
    have same := Option.some.inj (found.symm.trans stored)
    subst actual
    obtain ⟨row, visible, currentKey, active⟩ := current
    obtain ⟨res, occupied, sameKey, admitted⟩ := held
    refine ⟨⟨row, res, occupied, sameKey, visible, currentKey.symm, active, noWait, admitted⟩, ?_, ?_⟩
    · rintro ⟨other, a, post, keyEq, role, live⟩
      change put _ attempt (some (⟨owed.key, .architect, .ended⟩ : Attempt)) other = some a at post
      by_cases sameAttempt : other = attempt
      · subst other
        have ended : (⟨owed.key, .architect, .ended⟩ : Attempt) = a := Option.some.inj (by simpa [put] using post)
        subst a
        rcases live with impossible | impossible <;> cases impossible
      · have pre : (some a : Option Attempt) = some ⟨owed.key, .architect, a.phase⟩ := by
          cases a with
          | mk k r phase =>
            change k = owed.key at keyEq
            change r = .architect at role
            subst k r
            rfl
        simp only [put, ite_eq_right sameAttempt] at post
        have phaseLive : a.phase ≠ .ended := by
          intro ended
          rw [ended] at live
          rcases live with impossible | impossible <;> cases impossible
        exact (sameAttempt (unique other a.phase (post.trans pre) phaseLive)).elim
    · rcases owned with installed | impossible
      · exact installed.1
      · cases impossible

/-- A selected silent replacement turns the same admitted work into owed
architect work rather than leaving another live architect behind. -/
theorem selectedReplacementOwesArchitect (r : Runner Original) (boot : Boots r) (n id : Nat)
    (attempt : SessionId) (owed : OwedRecord) (selected : r.event n = .replaceSilent id attempt)
    (stored : (world (r.state n)).dispatch.obligations id = some owed)
    (held : (fleet (r.state n)).hasAdmittedSlot owed.key)
    (reader : (world (r.state n)).currentArchitect owed.key attempt) :
    ArchitectOwed (r.state (n + 1)) owed.key := by
  have edge := r.nativeStepAt n _ selected (by intro _ impossible; cases impossible)
  have pinned : r.policy n = Original := by simp [Runner.policy]
  rw [pinned] at edge
  exact replacementPreservesObligation edge owed stored held fun other phase active live =>
    bootedArchitectAttemptsUnique r boot n owed.key other attempt phase .running active live reader.2 (by decide)

theorem selectedReplacementHasCurrentReader (r : Runner Original) (n id : Nat) (attempt : SessionId)
    (selected : r.event n = .replaceSilent id attempt) :
    ∃ owed, (world (r.state n)).dispatch.obligations id = some owed ∧
      (timed (r.state n)).current owed.key ∧ (world (r.state n)).currentArchitect owed.key attempt := by
  have edge := r.nativeStepAt n _ selected (by intro _ impossible; cases impossible)
  have pinned : r.policy n = Original := by simp [Runner.policy]
  rw [pinned] at edge
  exact replacementHasCurrentReader edge

#print axioms selectedReplacementOwesArchitect
#print axioms selectedReplacementHasCurrentReader

end Engine.V7.Contracts.Proofs.R9BSilent
