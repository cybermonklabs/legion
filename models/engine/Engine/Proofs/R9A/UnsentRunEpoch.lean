import Engine.Proofs.R9.QuietSample
import Engine.Proofs.R9A.CurrentRunFrame

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

/-- A pending ticket that survives every later sample has not crossed a
new run epoch. Once the row advances, the exact older-attempt daemon
service remains enabled at quiet samples, even across a mode switch. -/
theorem persistentPendingCannotLagRunEpoch (r : Runner Original) (service : Temporal r) {limits : Limits}
    (cfg : (r.state 0).native.limits = some limits) (n id : Nat) (ticket : StartClock)
    (pending : ∀ m ≥ n, (timed (r.state m)).pending id ticket) :
    ∀ m ≥ n, ∀ row, (world (r.state m)).dispatch.issues ticket.key.issue = some row →
      row.row.basis.epoch ≤ ticket.key.epoch := by
  intro m after row found
  apply Nat.le_of_not_gt
  intro older
  obtain ⟨j, later, _, attempt, before, ended⟩ := r.retireOlderWhenRecurring m id service.1 (by
    intro floor lower
    obtain ⟨j, later, quiet⟩ := Proofs.R9.nextQuietSample r limits floor
      (fun index => (r.configurationIsImmutable index).trans cfg)
    have past := Nat.le_trans lower later
    obtain ⟨new, read, epoch⟩ := issueRunEpochNeverDecreases r m ticket.key.issue row found j past
    have present := pending j (Nat.le_trans after past)
    refine ⟨j, later, ⟨ticket.key, ticket.role, .pending⟩, new, present.2.2, read,
      Nat.lt_of_lt_of_le older epoch, (by intro impossible; cases impossible), ?_⟩
    have plain : r.policy j = Original := by simp [Runner.policy]
    rw [plain]
    exact Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, quiet])))
  have exactAttempt := Option.some.inj (before.symm.trans (pending j (Nat.le_trans after later)).2.2)
  subst attempt
  have phase := congrArg Attempt.phase (Option.some.inj
    (ended.symm.trans (pending (j + 1) (Nat.le_trans (Nat.le_trans after later) (Nat.le_succ _))).2.2))
  cases phase

#print axioms persistentPendingCannotLagRunEpoch

end Engine.V7.Contracts.Proofs.R9A
