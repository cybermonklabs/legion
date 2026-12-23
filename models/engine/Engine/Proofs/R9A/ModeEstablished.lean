import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private theorem newIssueEstablishesMode {s t : RuleRunner.State} {p e i} {row : Issue}
    (move : RuleRunner.Step Original s p e t) (missing : (world s).dispatch.issues i = none)
    (created : (world t).dispatch.issues i = some row) : t.keepsMode t.fleet := by
  have notSame : (world t).dispatch.issues i ≠ (world s).dispatch.issues i := by
    intro same
    rw [same, missing] at created
    cases created
  cases move <;> first | assumption | exact (notSame rfl).elim | skip
  case fleet =>
    expose_names
    cases e <;> try exact keepsMode
    cases (Audit.originalStep move)
    exact (notSame rfl).elim
  case gap =>
    expose_names
    cases e <;> try exact keepsMode
    cases ‹TimedFleet.Event› <;> try exact keepsMode
    cases move
    cases ‹TimedFleet.Step _ _ .tick _›
    exact (notSame rfl).elim
  case mode =>
    expose_names
    have known : s.keepsMode s.fleet := by
      intro issue tracked
      have same := Option.some.inj (bound.symm.trans tracked)
      subst issue
      exact observes
    exact (RuleRunner.Step.mode s move bound observes drain duties).preservesModeAttachment.2 known
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;>
      simp only [RuleRunner.Rules.afterWorkerClock] at notSame <;> exact (notSame rfl).elim
  case workerDueSource =>
    cases ‹WorkerDueSource.Step _ _ _ _ _ _ _› <;> exact (notSame rfl).elim

/-- Before creation, an attached runner can tick with no row to observe.
Once any issue exists, a real non-tick edge has established attachment
agreement, and original composed edges preserve it. -/
theorem issuePresentKeepsMode (r : Runner Original) (boot : Boots r) (n : Nat) :
    ∀ i row, (world (r.state n)).dispatch.issues i = some row →
      (r.state n).keepsMode (timed (r.state n)) := by
  induction n with
  | zero =>
    obtain ⟨⟨_, _, _, blank⟩, _⟩ := boot
    intro i row read
    change (r.state 0).fleet.fleet.engine.world.dispatch.issues i = some row at read
    rw [blank] at read
    cases read
  | succ n previous =>
    intro i row read
    cases tag : r.senderEvent n with
    | some action =>
      have same := ((r.senderMoveAt n action).mp tag).2.1
      rw [same] at read ⊢
      exact previous i row read
    | none =>
      have valid := r.valid n
      rw [tag] at valid
      have move : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n + 1)) :=
        by simpa only [Runner.policy, ite_self] using valid.1
      cases atSource : (world (r.state n)).dispatch.issues i with
      | none => exact newIssueEstablishesMode move atSource read
      | some prior => exact move.preservesModeAttachment.2 (previous i prior atSource)

#print axioms issuePresentKeepsMode

end Engine.V7.Contracts.Proofs.R9A
