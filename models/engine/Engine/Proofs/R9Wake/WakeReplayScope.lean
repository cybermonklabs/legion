import Engine.Proofs.FairContinuation.ModelSchedule

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet
open FairContinuation (ScopedNeed)

def DrainAtEpoch (s : RuleRunner.State) (issue epoch : Nat) : Prop :=
  let ledger := s.native.drain.ledger s.fleet issue
  ledger.epoch = epoch ∧ ∃ old target, ledger.phase = .draining old target

private theorem offeredFinishNeedsDrain {r : Runner Original} {n issue epoch target t}
    (move : RuleRunner.Step (r.policy n) (r.state n) .dispatch (.drain (.finishSwitch issue epoch target)) t) :
    DrainAtEpoch (r.state n) issue epoch := by
  cases move
  cases ‹NativeDrain.Step _ _ _ _ _ _›
  exact ⟨by assumption, _, _, by assumption⟩

private theorem offeredAbortNeedsDrain {r : Runner Original} {n issue epoch t}
    (move : RuleRunner.Step (r.policy n) (r.state n) .dispatch (.drain (.abortSwitch issue epoch)) t) :
    DrainAtEpoch (r.state n) issue epoch := by
  cases move
  cases ‹NativeDrain.Step _ _ _ _ _ _›
  exact ⟨by assumption, _, _, by assumption⟩

/-- A service is scoped to the exact epoch, so revisiting the same kind of
mode drain at later epochs does not recreate an offer for an old epoch. -/
theorem advancingDrainEpochsCoverScopedServices (r : Runner Original)
    (unattached : ∀ n, (r.state n).modeIssue = none)
    (passes : ∀ issue epoch, ∃ last, ∀ n ≥ last, ¬ DrainAtEpoch (r.state n) issue epoch)
    (noDecision : ∀ n obligation, (world (r.state n)).agents.decisions obligation = none)
    {selects} (needed : ScopedNeed selects) : ServicesAt r .dispatch selects := by
  cases needed with
  | conclusion issue epoch =>
    intro n recurrent
    obtain ⟨bound, gone⟩ := passes issue epoch
    obtain ⟨m, beyond, e, t, selected, edge, _⟩ := recurrent (max n bound) (Nat.le_max_left ..)
    have impossible := gone m (Nat.le_trans (Nat.le_max_right ..) beyond)
    change (∃ target, e = .drain (.finishSwitch issue epoch target)) ∨
      e = .drain (.abortSwitch issue epoch) ∨
      ((r.state m).modeIssue = some issue ∧ ((∃ target, e = .mode (.finishSwitch epoch target)) ∨
        e = .mode (.abortSwitch epoch))) at selected
    rcases selected with ⟨target, rfl⟩ | rfl | ⟨attached, _⟩
    · exact (impossible (offeredFinishNeedsDrain edge)).elim
    · exact (impossible (offeredAbortNeedsDrain edge)).elim
    · rw [unattached] at attached; cases attached
  | nativeDisposition issue epoch address source =>
    intro n recurrent
    obtain ⟨bound, gone⟩ := passes issue epoch
    obtain ⟨m, beyond, e, t, selected, _, _⟩ := recurrent (max n bound) (Nat.le_max_left ..)
    exact (gone m (Nat.le_trans (Nat.le_max_right ..) beyond) ⟨selected.2.1, selected.1⟩).elim
  | attachedDisposition issue epoch source =>
    intro n recurrent
    obtain ⟨m, _, e, t, selected, _, _⟩ := recurrent n (Nat.le_refl n)
    have attached := selected.1
    rw [unattached] at attached
    cases attached
  | dutyDisposition issue epoch duty =>
    intro n recurrent
    obtain ⟨bound, gone⟩ := passes issue (epoch + 1)
    obtain ⟨m, beyond, e, t, selected, _, _⟩ := recurrent (max n bound) (Nat.le_max_left ..)
    obtain ⟨record, _, allowed⟩ := selected
    obtain ⟨_, _, stamped, _, target, draining, _⟩ := allowed
    exact (gone m (Nat.le_trans (Nat.le_max_right ..) beyond) ⟨stamped, .a2, target, draining⟩).elim
  | rejectDecision obligation decision =>
    intro n recurrent
    obtain ⟨m, _, _, _, selected, _, _⟩ := recurrent n (Nat.le_refl n)
    have authored := selected.1.2.1
    change (world (r.state m)).agents.decisions obligation = some decision at authored
    rw [noDecision] at authored
    cases authored

#print axioms advancingDrainEpochsCoverScopedServices

end Engine.V7.Contracts.Proofs.R9
