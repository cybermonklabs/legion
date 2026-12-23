import Engine.Proofs.R12b.RetryHistory

namespace Engine.V7.Proofs.R12b.RetryTrace

open Engine.V6

/-- Only the three automatic request handlers are excluded here. Retained-reply
replay is an outside input and needs a separate script check. -/
def NoAutomaticRequest (rules : Rules) (s : RuleRunner.State) : Prop :=
  (∀ id t, ¬ RuleRunner.Step rules s .dispatch (.request (.publish id)) t) ∧
  (∀ id t, ¬ RuleRunner.Step rules s .daemon (.request (.receive id)) t) ∧
  (∀ id t, ¬ RuleRunner.Step rules s .daemon (.request (.retry id)) t)

private theorem excludesOffers {rules : Rules} {s : RuleRunner.State} {cursor : RequestTransport.Cursor}
    (tracked : s.request = some cursor) (offWire : cursor.wire = none)
    (noPublish : cursor.receipt ≠ none ∨ cursor.timedOut = true)
    (noRetry : rules.request = .dropsTimedOutRetry ∨ (rules.request = .original ∧ cursor.receipt ≠ none)) :
    NoAutomaticRequest rules s := by
  constructor
  · intro id t edge
    cases edge with
    | request _ found move =>
      have same := Option.some.inj (tracked.symm.trans found)
      cases same
      cases move
      rcases noPublish with received | expired
      · exact received (by assumption)
      · have openWire : cursor.timedOut = false := by assumption
        cases expired.symm.trans openWire
  · constructor
    · intro id t edge
      cases edge with
      | request _ found move =>
        have same := Option.some.inj (tracked.symm.trans found)
        cases same
        cases move
        have sent : ∃ reply, cursor.wire = some reply := ⟨_, by assumption⟩
        obtain ⟨_, sent⟩ := sent
        cases offWire.symm.trans sent
    · intro id t edge
      cases edge with
      | request _ found move =>
        have same := Option.some.inj (tracked.symm.trans found)
        cases same
        cases move with
        | retry _ _ _ allowed =>
          rcases noRetry with dropped | ⟨original, received⟩
          · rw [dropped] at allowed
            exact allowed.elim (fun h => h.2 rfl) (fun h => by cases h.1)
          · rw [original] at allowed
            exact allowed.elim (fun h => received h.1.1) (fun h => by cases h.1)

theorem recoveredRequestOffersExcluded (merge : OpaqueMerge.State) :
    NoAutomaticRequest Original (recovered merge) :=
  excludesOffers rfl rfl (.inl (fun impossible => by cases impossible))
    (.inr ⟨rfl, fun impossible => by cases impossible⟩)

theorem lostRequestOffersExcluded (merge : OpaqueMerge.State) :
    NoAutomaticRequest { request := .dropsTimedOutRetry } (lost merge) :=
  excludesOffers rfl rfl (.inr rfl) (.inl rfl)

#print axioms NoAutomaticRequest
#print axioms recoveredRequestOffersExcluded
#print axioms lostRequestOffersExcluded

end Engine.V7.Proofs.R12b.RetryTrace
