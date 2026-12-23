import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R12a2.ReleaseQuietServices

open Engine.V6 RuleRunner

variable {rules : Rules} {r : Runner rules}

theorem savedReady (empty : ∀ n id, (r.state n).native.savedReady id = none) :
    (∀ id, Services r .daemon (· = .recoverReady id)) ∧
    (∀ id, Services r .daemon (· = .retireReady id)) := by
  constructor <;> intro id first recurs <;>
    obtain ⟨m, _, _, t, selected, move, _⟩ := recurs first (Nat.le_refl _) <;>
    rw [selected] at move <;> cases move <;> expose_names <;>
    rw [empty m id] at saved <;> cases saved

theorem carriedWorkerNudge (empty : ∀ n id, (r.state n).native.drain.workerCancellations id = none) :
    ∀ attempt owed, Services r .daemon (· = .applyCarriedWorkerNudge attempt owed) := by
  intro attempt owed first recurs
  obtain ⟨m, _, _, t, selected, move, _⟩ := recurs first (Nat.le_refl _)
  rw [selected] at move
  cases move
  expose_names
  obtain ⟨_, found, _⟩ := allowed
  rw [empty m attempt] at found
  cases found

private theorem notDraining (s : RuleRunner.State) (i : IssueId)
    (empty : s.native.drain.control i = none) (old target : OpaqueModeDrain.Mode) :
    (s.native.drain.ledger s.fleet i).phase ≠ .draining old target := by
  unfold NativeDrain.State.ledger
  rw [empty]
  cases (NativeDrain.world s.fleet).dispatch.issues i <;> (intro impossible; cases impossible)

theorem dispatch (detached : (r.state 0).modeIssue = none)
    (unattached : ∀ n, (r.state n).modeIssue = none)
    (noDrain : ∀ n i, (r.state n).native.drain.control i = none)
    (noDecision : ∀ n id, (world (r.state n)).agents.decisions id = none) :
    DrainConclusionService r ∧ DrainDispositionService r ∧
      ∀ obligation decision, ServicesAt r .dispatch (DecisionRejectionSelects obligation decision) := by
  refine ⟨?_, ⟨?_, ?_, ?_, ?_⟩, ?_⟩
  · intro i epoch first recurs
    obtain ⟨m, _, _, t, selected, move, _⟩ := recurs first (Nat.le_refl _)
    rcases selected with ⟨target, rfl⟩ | rfl | ⟨attached, _⟩
    · cases move
      cases ‹NativeDrain.Step _ _ .dispatch (.finishSwitch _ _ _) _ _›
      exact (notDraining _ i (noDrain m i) _ _ (by assumption)).elim
    · cases move
      cases ‹NativeDrain.Step _ _ .dispatch (.abortSwitch _ _) _ _›
      exact (notDraining _ i (noDrain m i) _ _ (by assumption)).elim
    · rw [detached] at attached
      cases attached
  · intro i epoch address source first recurs
    obtain ⟨m, _, _, _, ⟨⟨old, target, phase⟩, _⟩, _, _⟩ := recurs first (Nat.le_refl _)
    exact (notDraining _ i (noDrain m i) old target phase).elim
  · intro i epoch source first recurs
    obtain ⟨m, _, _, _, ⟨attached, _⟩, _, _⟩ := recurs first (Nat.le_refl _)
    rw [unattached m] at attached
    cases attached
  · intro i epoch duty first recurs
    obtain ⟨m, _, _, _, ⟨_, _, due⟩, _, _⟩ := recurs first (Nat.le_refl _)
    obtain ⟨_, _, _, _, target, phase, _⟩ := due
    exact (notDraining _ i (noDrain m i) .a2 target phase).elim
  · intro issue attempt source first recurs
    obtain ⟨m, _, _, _, ⟨_, _, enabled⟩, _, _⟩ := recurs first (Nat.le_refl _)
    obtain ⟨_, old, target, phase⟩ := enabled.1
    exact (notDraining _ issue (noDrain m issue) old target phase).elim
  · intro obligation decision first recurs
    obtain ⟨m, _, _, _, ⟨guard, _⟩, _, _⟩ := recurs first (Nat.le_refl _)
    have found : (world (r.state m)).agents.decisions obligation = some decision := guard.2.1
    rw [noDecision m obligation] at found
    cases found

#print axioms savedReady
#print axioms carriedWorkerNudge
#print axioms dispatch

end Engine.V7.Contracts.Proofs.R12a2.ReleaseQuietServices
