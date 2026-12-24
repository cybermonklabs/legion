import Engine.Proofs.R9.PendingDrainStamp
import Engine.Proofs.R9.NativeRowProvenance
import Engine.Proofs.R9.NativeStampFrame
import Engine.Proofs.R9A.AttemptDebt
import Engine.Proofs.R9A.EndedFrame
import Engine.Proofs.R9AReady.ResultFrame
import Engine.Proofs.Ownership.Mode

namespace Engine.V7.Contracts.Proofs.R9BDrain

open Engine.V6 TimedFleet

private theorem pendingSinceStart (r : Runner Original) (boot : Boots r) {j n id : Nat} {ticket : StartClock}
    (written : StartWritten r j id ticket) (pending : (timed (r.state n)).pending id ticket)
    (k : Nat) (created : j+1 ≤ k) (earlier : k ≤ n) : (timed (r.state k)).pending id ticket := by
  have saved := R9A.startTicketPersists r (j+1) id ticket written.2.1 k created
  have noResult : (timed (r.state k)).results id = none := by
    apply Classical.byContradiction
    intro recorded
    exact R9AReady.resultRemainsRecorded r k id recorded n earlier pending.2.1
  obtain ⟨attempt, found, sameKey, sameRole⟩ := R9A.storedStartHasExactAttempt r boot k id ticket saved
  have phase : attempt.phase = .pending := by
    apply Classical.byContradiction
    intro ended
    obtain ⟨_, laterFound, nonpending⟩ := R9A.nonpendingAttemptNeverPending r k id attempt found ended n earlier
    exact nonpending (congrArg Attempt.phase (Option.some.inj (laterFound.symm.trans pending.2.2)))
  refine ⟨saved, noResult, ?_⟩
  cases attempt
  simp_all

private theorem launchLabel {e : RuleRunner.Event} {event : TimedFleet.Event}
    (seen : timedEvent e = some event)
    (launch : (∃ key id, event = .start key id) ∨ (∃ key id, event = .worker key id)) :
    e.capturedFleet = some event := by
  cases e <;> try exact seen
  case duties move =>
    cases move <;> simp [timedEvent, NativeDuties.Event.timedEvent] at seen
    · cases ‹NativeDuties.Duty› <;> simp at seen
      all_goals subst event; rcases launch with ⟨_, _, bad⟩ | ⟨_, _, bad⟩ <;> cases bad
    all_goals subst event; rcases launch with ⟨_, _, bad⟩ | ⟨_, _, bad⟩ <;> cases bad
  case dutyInput duty attempt =>
    cases duty <;> simp [timedEvent, RuleRunner.Event.capturedFleet] at seen
    all_goals subst event; rcases launch with ⟨_, _, bad⟩ | ⟨_, _, bad⟩ <;> cases bad


private theorem newStartAddress (r : Runner Original) (boot : Boots r) (limits : Limits)
    (config : ∀ j, (r.state j).native.limits = some limits) (j id : Nat) (ticket : StartClock)
    (written : StartWritten r j id ticket) :
    ∃ effect, ((r.state (j+1)).native.drain.rows ticket.key.issue).effects (.start, id) = some effect ∧
      ((r.state (j+1)).native.drain.rows ticket.key.issue).dispositions (.start, id) = none := by
  have selected := R9A.startWrittenHasLabel r j id ticket written
  obtain ⟨row, known, _⟩ := Ownership.writtenStartHasStamp r j id ticket (by rw [config]; rfl) written selected
  obtain ⟨label, captured, kind⟩ : ∃ e, (r.event j).capturedFleet = some e ∧
      (e = .start ticket.key id ∨ e = .worker ticket.key id) := by
    rcases selected with architect | worker
    · exact ⟨_, launchLabel architect (Or.inl ⟨_, _, rfl⟩), Or.inl rfl⟩
    · exact ⟨_, launchLabel worker (Or.inr ⟨_, _, rfl⟩), Or.inr rfl⟩
  have edge := r.nativeStepAt j _ rfl (by intro a sender; rw [sender] at captured; cases captured)
  obtain ⟨guards, wrote, _⟩ := edge.captureEdge (by rw [config]; rfl) captured
  let effect : OpaqueModeDrain.Effect := ⟨id, .start, NativeDrain.issueMode row, row.modeEpoch⟩
  have queue : NativeDrain.captureQueue (r.state j).native.drain (timed (r.state j)) (timed (r.state (j+1)))
      label ticket.key.issue (.start, id) = some effect := by
    rcases kind with rfl | rfl <;>
      change (if decide (id = id ∧ ticket.key.issue = ticket.key.issue ∧ (timed (r.state j)).starts id = none) &&
        ((timed (r.state (j+1))).starts id).any (fun t => decide (t.key = ticket.key)) then
        ((world (r.state j)).dispatch.issues ticket.key.issue).map
          (fun x => (⟨id, .start, NativeDrain.issueMode x, x.modeEpoch⟩ : OpaqueModeDrain.Effect)) else none) = _
    all_goals simp [known, written.1, written.2.1, effect]
  obtain ⟨_, absent, _⟩ := guards.2.1 ticket.key.issue (.start, id) effect queue
  have noDisposition := (R9.nativeRowsHaveProvenance r boot j ticket.key.issue (.start, id) absent).2
  refine ⟨effect, ?_, ?_⟩ <;> rw [wrote]
  · simp [NativeDrain.State.afterFleet, queue]
  · exact noDisposition

/-- A live pending attempt's exact authored row has not been disposed.
Thus even an abort cannot conclude with that pending attempt still live. -/
theorem coveredConclusionHasNoPendingStart (r : Runner Original) (boot : Boots r) (limits : Limits)
    (config : ∀ j, (r.state j).native.limits = some limits) (n id epoch : Nat) (ticket : StartClock)
    (old target : OpaqueModeDrain.Mode) (abort : Bool) (pending : (timed (r.state n)).pending id ticket)
    (conclusion : CutoverConclusion r n ticket.key.issue epoch old target abort) : False := by
  obtain ⟨launch, before, written⟩ := R9A.startTicketOrigin r boot n id ticket pending.1
  obtain ⟨effect, queued, initial⟩ := newStartAddress r boot limits config launch id ticket written
  have start := R9.queuedEffectPersists r (launch+1) ticket.key.issue (.start, id) effect queued n (by omega)
  have undisposed (d : Nat) (fits : launch+1+d ≤ n) :
      ((r.state (launch+1+d)).native.drain.rows ticket.key.issue).dispositions (.start, id) = none := by
    induction d with
    | zero => exact initial
    | succ d prior =>
      let j := launch+1+d
      have previous := prior (by omega)
      cases sender : r.senderEvent j with
      | some action =>
        change ((r.state (j+1)).native.drain.rows ticket.key.issue).dispositions (.start, id) = none
        rw [((r.senderMoveAt j action).mp sender).2.1]
        exact previous
      | none =>
        have step := r.valid j
        rw [sender] at step
        exact (R9.pendingTicketKeepsStartDisposition step.1 id ticket
          (pendingSinceStart r boot written pending j (by dsimp [j]; omega) (by dsimp [j]; omega))
          (pendingSinceStart r boot written pending (j+1) (by dsimp [j]; omega) fits)).trans previous
  obtain ⟨d, atIndex⟩ := Nat.exists_eq_add_of_le (show launch+1 ≤ n by omega)
  exact R9.coveredDrainCannotLeaveUndisposedStart r n id epoch ticket effect old target abort start
    (atIndex.symm ▸ undisposed d (by omega)) conclusion

/-- The installation itself is not a ticket author either. -/
theorem coveredSuccessorHasNoPendingStart (r : Runner Original) (boot : Boots r) (limits : Limits)
    (config : ∀ j, (r.state j).native.limits = some limits) (n id epoch : Nat) (ticket : StartClock)
    (old target : OpaqueModeDrain.Mode) (abort : Bool) (pending : (timed (r.state (n+1))).pending id ticket)
    (conclusion : CutoverConclusion r n ticket.key.issue epoch old target abort) : False := by
  obtain ⟨launch, before, written⟩ := R9A.startTicketOrigin r boot (n+1) id ticket pending.1
  have early : launch < n := by
    apply Classical.byContradiction
    intro notEarlier
    have same : launch = n := by omega
    subst launch
    have timed : timedEvent (r.event n) = none := by
      rcases conclusion.2.1 with label | ⟨_, label⟩ <;> rw [label] <;> cases abort <;> rfl
    rcases R9A.startWrittenHasLabel r n id ticket written with selected | selected
    all_goals
      change timedEvent (r.event n) = some _ at selected
      rw [timed] at selected
      cases selected
  exact coveredConclusionHasNoPendingStart r boot limits config n id epoch ticket old target abort
    (pendingSinceStart r boot written pending n (by omega) (Nat.le_succ _)) conclusion

#print axioms coveredConclusionHasNoPendingStart
#print axioms coveredSuccessorHasNoPendingStart

end Engine.V7.Contracts.Proofs.R9BDrain
