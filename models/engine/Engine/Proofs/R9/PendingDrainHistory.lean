import Engine.Proofs.R9.PendingDrainStamp
import Engine.Proofs.R9.WakeTicketSettlement
import Engine.Proofs.R9.NativeStampFrame
import Engine.Proofs.R9A.UnsentStampFrame
import Engine.Proofs.R9A.SendOrigin
import Engine.Proofs.Ownership.Mode

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

/-- A pending native ticket still has its actual, unclosed start effect.
The birth cut cannot inherit a prior send or disposition of the same ID. -/
theorem pendingTicketHasUndisposedStart (r : Runner Original) (boot : Boots r) {limits : Limits}
    (config : (r.state 0).native.limits = some limits) (n id : Nat) (ticket : StartClock)
    (pending : (timed (r.state n)).pending id ticket) :
    ∃ effect, ((r.state n).native.drain.rows ticket.key.issue).effects (.start, id) = some effect ∧
      ((r.state n).native.drain.rows ticket.key.issue).dispositions (.start, id) = none := by
  obtain ⟨birth, earlier, written⟩ := R9A.startTicketOrigin r boot n id ticket pending.1
  have history := pendingSinceWrite r boot birth n id ticket written pending
  have beforeBirth (j : Nat) (prior : j ≤ birth) : (timed (r.state j)).starts id = none := by
    cases found : (timed (r.state j)).starts id with
    | none => rfl
    | some old => cases written.1.symm.trans (R9A.startTicketPersists r j id old found birth prior)
  have bornUnsent : (timed (r.state (birth + 1))).sent id = none := by
    cases sent : (timed (r.state (birth + 1))).sent id with
    | none => rfl
    | some bit =>
      cases bit
      obtain ⟨send, earlier, before, _⟩ := R9A.startSendOrigin r boot (birth + 1) id ticket sent written.2.1
      cases (beforeBirth send (by omega)).symm.trans before
  have initial := (R9A.unsentStartAddressRemainsOpen r boot (birth + 1) ticket.key.issue id (by
    intro j prior
    refine ⟨?_, ?_⟩
    · cases sent : (timed (r.state j)).sent id with
      | none => rfl
      | some bit =>
        cases bit
        cases bornUnsent.symm.trans (R9A.sentBitPersists r j id sent (birth + 1) prior)
    · by_cases before : j ≤ birth
      · exact Or.inl (beforeBirth j before)
      · exact Or.inr ⟨ticket, history j (by omega) (by omega), rfl⟩)).2
  have stays (d : Nat) : birth + 1 + d ≤ n →
      ((r.state (birth + 1 + d)).native.drain.rows ticket.key.issue).dispositions (.start, id) = none := by
    induction d with
    | zero => intro _; exact initial
    | succ d prior =>
      intro upper
      let j := birth + 1 + d
      have earlierCut : j ≤ n := by dsimp [j]; omega
      have born : birth < j := by dsimp [j]; omega
      have old := prior earlierCut
      cases sender : r.senderEvent j with
      | some a =>
        change ((r.state (j + 1)).native.drain.rows ticket.key.issue).dispositions (.start, id) = none
        rw [((r.senderMoveAt j a).mp sender).2.1]
        exact old
      | none =>
        have valid := r.valid j
        rw [sender] at valid
        exact (pendingTicketKeepsStartDisposition valid.1 id ticket (history j born earlierCut)
          (history (j + 1) (by omega) upper)).trans old
  have configured : (r.state birth).native.limits.isSome = true := by
    rw [(r.configurationIsImmutable birth).trans config]
    rfl
  obtain ⟨row, _, issued⟩ := Ownership.writtenStartHasStamp r birth id ticket configured written
    (R9A.startWrittenHasLabel r birth id ticket written)
  refine ⟨_, queuedEffectPersists r (birth + 1) ticket.key.issue (.start, id) _ issued n earlier, ?_⟩
  obtain ⟨d, atCut⟩ := Nat.exists_eq_add_of_le earlier
  rw [atCut]
  exact stays d (by omega)

#print axioms pendingTicketHasUndisposedStart

/-- No actual covered compare-and-set can overtake this pending ticket.
A recorded send is not a substitute for settling its start effect. -/
theorem pendingTicketPreventsCutover (r : Runner Original) (boot : Boots r) {limits : Limits}
    (config : (r.state 0).native.limits = some limits) (n id epoch : Nat) (ticket : StartClock)
    (pending : (timed (r.state n)).pending id ticket) (old target : OpaqueModeDrain.Mode) (abort : Bool) :
    ¬ CutoverConclusion r n ticket.key.issue epoch old target abort := by
  intro conclusion
  obtain ⟨effect, queued, openStart⟩ := pendingTicketHasUndisposedStart r boot config n id ticket pending
  exact coveredDrainCannotLeaveUndisposedStart r n id epoch ticket effect old target abort queued openStart conclusion

#print axioms pendingTicketPreventsCutover

end Engine.V7.Contracts.Proofs.R9
