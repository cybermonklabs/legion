import Engine.Proofs.R12b.RetryHistory
import Engine.Proofs.R12b.RetryCut

namespace Engine.V7.Proofs.R12b.RetryTrace

open Engine.V6 Contracts

/-- Only the three automatic request handlers are excluded here. Retained-reply
replay is an outside input and needs a separate script check. -/
def NoAutomaticRequest (rules : Rules) (s : RuleRunner.State) : Prop :=
  (∀ id t, ¬ RuleRunner.Step rules s .dispatch (.request (.publish id)) t) ∧
  (∀ id t, ¬ RuleRunner.Step rules s .daemon (.request (.receive id)) t) ∧
  (∀ id t, ¬ RuleRunner.Step rules s .daemon (.request (.retry id)) t)

private theorem trackedRequestMove {rules : Rules} {s t : RuleRunner.State} {c p event}
    (atCursor : s.request = some c) (edge : RuleRunner.Step rules s p (.request event) t) :
    ∃ next, RequestTransport.Step rules.request s.fleet c p event next := by
  cases edge
  expose_names
  cases Option.some.inj (atCursor.symm.trans tracked)
  exact ⟨_, move⟩

theorem committedCursorOffersExcluded {rules : Rules} {s : RuleRunner.State} {id : Nat}
    (atCursor : s.request = some { id, receipt := some .committed }) :
    NoAutomaticRequest rules s := by
  constructor
  · intro _ _ edge
    obtain ⟨_, move⟩ := trackedRequestMove atCursor edge
    cases move
    have absent : some WorkReply.committed = none := by assumption
    cases absent
  · constructor
    · intro _ _ edge
      obtain ⟨_, move⟩ := trackedRequestMove atCursor edge
      cases move
      have sent : ∃ reply, (none : Option WorkReply) = some reply := ⟨_, by assumption⟩
      obtain ⟨_, impossible⟩ := sent
      cases impossible
    · intro _ _ edge
      obtain ⟨_, move⟩ := trackedRequestMove atCursor edge
      cases move
      expose_names
      rcases allowed with ⟨⟨unseen, _, _⟩, _⟩ | ⟨_, refusal | timeout⟩
      · cases unseen
      · cases refusal.1
      · cases timeout.1

theorem strandedCursorOffersExcluded {s : RuleRunner.State} {c : RequestTransport.Cursor}
    (atCursor : s.request = some c) (timedOut : c.timedOut = true) (offWire : c.wire = none) :
    NoAutomaticRequest { request := .dropsTimedOutRetry } s := by
  refine ⟨?_, ?_, ?_⟩ <;> intro _ _ edge <;>
    obtain ⟨_, move⟩ := trackedRequestMove atCursor edge <;>
    obtain ⟨_, impossible, _⟩ := noRetryPermitsOnlyRetainedReplay timedOut offWire move <;>
    cases impossible

theorem recoveredRequestOffersExcluded (merge : OpaqueMerge.State) :
    NoAutomaticRequest Original (recovered merge) :=
  committedCursorOffersExcluded rfl

theorem lostRequestOffersExcluded (merge : OpaqueMerge.State) :
    NoAutomaticRequest { request := .dropsTimedOutRetry } (lost merge) :=
  strandedCursorOffersExcluded rfl rfl rfl

#print axioms NoAutomaticRequest
#print axioms committedCursorOffersExcluded
#print axioms strandedCursorOffersExcluded
#print axioms recoveredRequestOffersExcluded
#print axioms lostRequestOffersExcluded

end Engine.V7.Proofs.R12b.RetryTrace
