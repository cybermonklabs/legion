import Engine.Proofs.Outbox.GrantActiveReply

namespace Engine.V7.Contracts.Proofs.Outbox

open Engine.V6 TimedFleet

theorem drainingUsesDispatchEpoch (r : Runner Original) (boot : Boots r) (limits : Limits)
    (config : (r.state 0).native.limits = some limits) (n i : Nat) :
    ∀ ep, DrainingAt (r.state n).native.drain (timed (r.state n)) i ep →
      ∃ row, (world (r.state n)).dispatch.issues i = some row ∧ row.modeEpoch = ep := by
  induction n with
  | zero =>
    intro ep ⟨⟨old, target, phase⟩, _⟩
    obtain ⟨_, _, _, _, _, empty⟩ := boot
    rw [empty] at phase
    cases found : (world (r.state 0)).dispatch.issues i <;>
      simp [NativeDrain.State.ledger, NativeDrain.world, world, timed, found] at phase
  | succ n ih =>
    intro ep post
    have configured : (r.state n).native.limits = some limits := (r.configurationIsImmutable n).trans config
    cases sender : r.senderEvent n with
    | some a =>
      have stable := ((r.senderMoveAt n a).mp sender).2.1
      rw [stable] at post ⊢
      exact ih ep post
    | none =>
      have actual := r.valid n
      rw [sender] at actual
      have step : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n+1)) :=
        by simpa only [Runner.policy, ite_self] using actual.1
      rcases drainingHasEarlierLedgerOrAlignedRow step configured post with before | known
      · obtain ⟨row, visible, stamp⟩ := ih ep before
        rcases Ownership.runPhaseMove r n i configured with ordinary | ⟨_, _, _, _, known⟩ | ⟨generation, concluded⟩
        · obtain ⟨next, found, _⟩ := R9.issueModeEpochNeverBackwards r limits config n i row visible (n+1) (Nat.le_succ _)
          exact ⟨next, found, (ordinary.1 row next visible found).1.symm.trans stamp⟩
        · obtain ⟨next, found, epoch⟩ := known
          exact ⟨next, found, epoch.trans post.2⟩
        · obtain ⟨mode, result⟩ := Ownership.certifiedConclusionAt r n i generation configured concluded
          obtain ⟨old, target, draining⟩ := post.1
          rw [result.installed.1] at draining
          cases draining
      · exact known

#print axioms drainingUsesDispatchEpoch

end Engine.V7.Contracts.Proofs.Outbox
