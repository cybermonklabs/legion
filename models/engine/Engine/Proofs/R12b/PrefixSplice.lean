import Engine.Proofs.FairContinuation.Prefix

namespace Engine.V7.Proofs.R12b

open Contracts FairContinuation

private def splice {α : Type} (cut : Nat) (first last : Nat → α) (n : Nat) : α :=
  if n < cut then first n else last (n - cut)

private theorem spliceBefore {α : Type} {cut n : Nat} {first last : Nat → α}
    (earlier : n ≤ cut) (same : last 0 = first cut) : splice cut first last n = first n := by
  by_cases strict : n < cut
  · simp [splice, strict]
  · have atJoin : n = cut := by omega
    subst n
    simpa [splice] using same

/-- Both finite pieces already prove their own moves. The join checks the
exact state and mailbox at the single shared boundary. -/
def appendPrefix {rules : Rules} {cut length : Nat} (p : Prefix rules cut) (q : Prefix rules length)
    (states : q.state 0 = p.state cut) (mail : q.sender 0 = p.sender cut) : Prefix rules (cut + length) where
  state := splice cut p.state q.state
  sender := splice cut p.sender q.sender
  owner := splice cut p.owner q.owner
  event := splice cut p.event q.event
  senderEvent := splice cut p.senderEvent q.senderEvent
  valid n bound := by
    by_cases early : n < cut
    · have before : n ≤ cut := by omega
      have after : n + 1 ≤ cut := by omega
      rw [spliceBefore before states, spliceBefore before mail,
        spliceBefore after states, spliceBefore after mail]
      simpa only [splice, ite_eq_left early] using p.valid n early
    · have late : ¬ n + 1 < cut := by omega
      have shift : n + 1 - cut = n - cut + 1 := by omega
      simpa only [splice, ite_eq_right early, ite_eq_right late, shift] using q.valid (n - cut) (by omega)

theorem appendPrefixEnd {rules : Rules} {cut length : Nat} (p : Prefix rules cut) (q : Prefix rules length)
    (states : q.state 0 = p.state cut) (mail : q.sender 0 = p.sender cut) :
    (appendPrefix p q states mail).state (cut + length) = q.state length ∧
      (appendPrefix p q states mail).sender (cut + length) = q.sender length := by
  have late : ¬ cut + length < cut := by omega
  have shift : cut + length - cut = length := by omega
  simp only [appendPrefix, splice, ite_eq_right late, shift, and_self]

theorem appendPrefixBefore {rules : Rules} {cut length : Nat} (p : Prefix rules cut) (q : Prefix rules length)
    (states : q.state 0 = p.state cut) (mail : q.sender 0 = p.sender cut) :
    (∀ n ≤ cut, (appendPrefix p q states mail).state n = p.state n ∧
      (appendPrefix p q states mail).sender n = p.sender n) ∧
    ∀ n < cut, (appendPrefix p q states mail).owner n = p.owner n ∧
      (appendPrefix p q states mail).event n = p.event n ∧
      (appendPrefix p q states mail).senderEvent n = p.senderEvent n := by
  refine ⟨fun n early => ⟨spliceBefore early states, spliceBefore early mail⟩, ?_⟩
  intro n early
  simp only [appendPrefix, splice, ite_eq_left early, and_self]

#print axioms appendPrefixBefore

#print axioms appendPrefix
#print axioms appendPrefixEnd

end Engine.V7.Proofs.R12b
