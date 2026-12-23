import Engine.Proofs.R9A.SentExitSettlement
import Engine.Proofs.R9AReady.GrantAddress
import Engine.Proofs.R9AReady.Protection
import Engine.Proofs.R9AReady.SendGate

namespace Engine.V7.Contracts.Proofs.R9AReady

open Engine.V6 TimedFleet R9A

private theorem settlementWritesResult (r : Runner Original) (input : InputTrace) {limits : Limits}
    (cfg : (r.state 0).native.limits = some limits) (n id : Nat) (ticket : StartClock)
    (pending : (timed (r.state n)).pending id ticket) (sent : (timed (r.state n)).sent id = some ())
    (settled : StartSettled r (project r input) n id ticket) :
    (timed (r.state (n + 1))).results id ≠ none := by
  rcases settled with connected | ⟨disposition, notSent⟩ | ⟨_, _, fail | refuse⟩
  · rw [connectedWritesResult r cfg n id ticket pending connected.1]
    simp
  · rcases disposition with send | obsolete | expired
    · exact (notSent send).elim
    · rw [obsolete.2]; simp
    · cases expired.2.1.symm.trans sent
  · exact failureRecordsResult r n id _ (Or.inl rfl) fail.1
  · exact failureRecordsResult r n id _ (Or.inr rfl) refuse.1

/-- A sampled `none` result after the exact send certifies that no earlier
edge disposed of that ticket or turned it into a running attempt. -/
theorem sentUnansweredIsPending (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) {limits : Limits} (cfg : (r.state 0).native.limits = some limits)
    (send id : Nat) (ticket : StartClock) (stored : (timed (r.state send)).starts id = some ticket)
    (sent : StartSent r send id ticket.key) (arrival : Nat) (after : send ≤ arrival)
    (unanswered : (timed (r.state arrival)).results id = none) : (timed (r.state arrival)).pending id ticket := by
  have first := (exactSendPassesEpoch r cfg send id ticket stored sent).1
  obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le after
  clear after
  induction d with
  | zero => exact first
  | succ d ih =>
    have priorNone : (timed (r.state (send + d))).results id = none := by
      apply Classical.byContradiction
      intro recorded
      exact resultRemainsRecorded r (send + d) id recorded (send + (d + 1)) (by omega) unanswered
    have pending := ih priorNone
    rcases pendingOrExactExit r (send + d) id ticket pending with remains | exit
    · exact remains
    · by_cases firstEdge : d = 0
      · subst d
        have conflict : r.event send = .fleet (.send id) ∨ r.event send = .gap (.fleet (.send id)) := by
          exact sendEventRoute sent.1
        rcases conflict with label | label <;>
          (rcases exit with ⟨e, seen, selected⟩ | expired | retired | ⟨_, stop, _⟩ | ⟨_, cancelled⟩
           · simp [Nat.add_zero, label, timedEvent, RuleRunner.Event.capturedFleet] at seen
             subst e
             exact (show False by simpa [TimedPendingExit] using selected).elim
           · simp [label] at expired
           · simp [label] at retired
           · simp [label] at stop
           · simp [label] at cancelled)
      · have sentBit := sentBitPersists r (send + 1) id sent.2.1 (send + d) (by omega)
        have settled := exactSentExit r input boot causal cfg (send + d) id ticket pending sentBit exit
        exact (settlementWritesResult r input cfg (send + d) id ticket pending sentBit settled unanswered).elim

#print axioms sentUnansweredIsPending

end Engine.V7.Contracts.Proofs.R9AReady
