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

private theorem onlyReplayAtLost {merge : OpaqueMerge.State} {p event t}
    (edge : RuleRunner.Step { request := .dropsTimedOutRetry } (lost merge) p (.request event) t) :
    ∃ reply, event = .replay 5 reply := by
  cases edge
  expose_names
  have exactCursor : ({ id := 5, timedOut := true, retained := some .committed } :
      RequestTransport.Cursor) = cursor := Option.some.inj tracked
  subst cursor
  obtain ⟨reply, selected, _⟩ := noRetryPermitsOnlyRetainedReplay rfl rfl move
  exact ⟨reply, selected⟩

theorem recoveredRequestOffersExcluded (merge : OpaqueMerge.State) :
    NoAutomaticRequest Original (recovered merge) := by
  refine ⟨?_, ?_, ?_⟩ <;> intro _ _ edge <;> exact originalReceiptClosesTransport rfl rfl edge

theorem lostRequestOffersExcluded (merge : OpaqueMerge.State) :
    NoAutomaticRequest { request := .dropsTimedOutRetry } (lost merge) := by
  refine ⟨?_, ?_, ?_⟩ <;> intro _ _ edge <;>
    obtain ⟨_, impossible⟩ := onlyReplayAtLost edge <;> cases impossible

#print axioms NoAutomaticRequest
#print axioms recoveredRequestOffersExcluded
#print axioms lostRequestOffersExcluded

end Engine.V7.Proofs.R12b.RetryTrace
