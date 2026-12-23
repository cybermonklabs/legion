import Engine.Proofs.Ownership.Mode
import Engine.Proofs.R9.TypedTerminalStamp
import Engine.Proofs.R9.ModeEpoch
import Engine.Proofs.R9A.SendOrigin

namespace Engine.V7.Contracts.Ownership

open Engine.V6 TimedFleet

private theorem indexedIntent (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (configured : ∀ n, (r.state n).native.limits.isSome = true)
    (n : Nat) (id : SessionId) (ticket : StartClock) (known : (timed (r.state n)).starts id = some ticket) :
    ∃ effect : OpaqueModeDrain.Effect,
      NativeDrain.address effect = (.start, id) ∧ effect.epoch = (project r input).attemptMode id ∧
      ((r.state n).native.drain.rows ticket.key.issue).effects (.start, id) = some effect := by
  obtain ⟨author, earlier, wrote⟩ := Proofs.R9A.startTicketOrigin r boot n id ticket known
  have label := Proofs.R9A.startWrittenHasLabel r author id ticket wrote
  obtain ⟨row, appears, stamp⟩ := writtenStartHasStamp r author id ticket (configured author) wrote label
  let effect : OpaqueModeDrain.Effect := ⟨id, .start, NativeDrain.issueMode row, row.modeEpoch⟩
  have epoch := projectedAuthorStamp r input author id ticket row wrote appears
    (fun m other h => (Proofs.R9A.startWrittenUnique r m author id other ticket h wrote).1)
  exact ⟨effect, rfl, epoch.symm, Proofs.R9.queuedEffectPersists r (author+1) _ _ effect stamp n (by omega)⟩

/-- A send has the exact run's original start stamp and emits the required
native receipt; neither is recovered from the current epoch at send time. -/
theorem sendHasAuthorMode (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (configured : ∀ n, (r.state n).native.limits.isSome = true) (n : Nat) (id : SessionId)
    (a : Attempt) (found : (world (r.state n)).daemon.attempts id = some a) (seen : Seen r n (.send id)) :
    (∃ row, (world (r.state n)).dispatch.issues a.key.issue = some row ∧
      row.stepless = true ∧ row.modeEpoch = (project r input).attemptMode id) ∧
    ∃ effect, (project r input).effectAt n a.key.issue effect ∧ effect.id = id ∧ effect.kind = .start := by
  obtain ⟨ticket, pending, _, _⟩ := sendWrites r n id seen
  have same := Option.some.inj (pending.2.2.symm.trans found)
  subst a
  obtain ⟨effect, address, stamp, saved⟩ := indexedIntent r input boot configured n id ticket pending.1
  have kind : effect.kind = .start := congrArg Prod.fst address
  have exactId : effect.id = id := congrArg Prod.snd address
  have captured := (sendConsumesStartStamp r input n ticket.key.issue id effect kind exactId
    (configured n) seen ⟨_, found, rfl⟩ saved).1
  have selects : ∀ event, (r.event n).capturedFleet = some event → event = .send id ∨ event = .connected id := by
    intro event selected
    exact Or.inl (Option.some.inj (selected.symm.trans (observedSendCaptured r n id seen)))
  obtain ⟨row, existsRow, mode, epoch⟩ := consumedAttemptMode r input n ticket.key.issue id
    (configured n) effect captured selects
  exact ⟨⟨row, existsRow, mode, epoch.trans stamp⟩, effect, captured, exactId, kind⟩

/-- Ready consumes the grant that the earlier exact outbox send copied
from the original intent. Recovery uses the same execution-grant address. -/
theorem readyHasAuthorMode (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (configured : ∀ n, (r.state n).native.limits = some limits) (n : Nat) (id : SessionId)
    (a : Attempt) (found : (world (r.state n)).daemon.attempts id = some a) (seen : Seen r n (.connected id)) :
    (∃ row, (world (r.state n)).dispatch.issues a.key.issue = some row ∧
      row.stepless = true ∧ row.modeEpoch = (project r input).attemptMode id) ∧
    ∃ effect, (project r input).effectAt n a.key.issue effect ∧ effect.id = id ∧ effect.kind = .executionGrant := by
  have enabled (m : Nat) : (r.state m).native.limits.isSome = true := by rw [configured m]; rfl
  obtain ⟨ticket, pending, sent⟩ := configuredReadyTicket r n id (configured n) seen
  have same := Option.some.inj (pending.2.2.symm.trans found)
  subst a
  obtain ⟨send, before, clock, history⟩ := Proofs.R9A.startSendOrigin r boot n id ticket sent pending.1
  obtain ⟨other, prior, _, _⟩ := sendWrites r send id history.1
  have sameClock := Option.some.inj (prior.1.symm.trans clock)
  subst other
  obtain ⟨intent, address, epoch, initial⟩ := indexedIntent r input boot enabled send id ticket clock
  have kind : intent.kind = .start := congrArg Prod.fst address
  have sameId : intent.id = id := congrArg Prod.snd address
  have copied := (sendConsumesStartStamp r input send ticket.key.issue id intent kind sameId (enabled send)
    history.1 ⟨_, prior.2.2, rfl⟩ initial).2
  let grant : OpaqueModeDrain.Effect := { intent with kind := .executionGrant }
  have saved := Proofs.R9.queuedEffectPersists r (send+1) ticket.key.issue (.executionGrant, id) grant
    copied n (by omega)
  have addressMatches : NativeDrain.address grant = (.executionGrant, id) := by
    simp [NativeDrain.address, grant, sameId]
  have captured := readyConsumesExecutionStamp r input n ticket.key.issue id grant addressMatches (configured n)
    seen ⟨_, found, rfl⟩ saved
  have selects : ∀ event, (r.event n).capturedFleet = some event → event = .send id ∨ event = .connected id :=
    fun _ selected => Or.inr (Option.some.inj (selected.symm.trans (observedReadyCaptured r n id seen)))
  obtain ⟨row, foundRow, mode, currentEpoch⟩ := consumedAttemptMode r input n ticket.key.issue id
    (enabled n) grant captured selects
  exact ⟨⟨row, foundRow, mode, currentEpoch.trans epoch⟩, grant, captured, sameId, rfl⟩

#print axioms readyHasAuthorMode

/-- Native terminal effects consume their exact durable submission row. -/
theorem typedTerminalReceiptComplete (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (configured : ∀ n, (r.state n).native.limits.isSome = true) (n issue id : Nat)
    (applied : AppliedFleetEffect r n issue id .terminalRequest) :
    ∃ effect, (project r input).effectAt n issue effect ∧ effect.id = id ∧ effect.kind = .terminalRequest := by
  have selected := applied
  simp only [AppliedFleetEffect, reduceCtorEq, false_and, true_and, false_or, or_false, exists_false] at selected
  obtain ⟨req, known, scope, _, _, _⟩ := selected
  obtain ⟨author, earlier, observed, wrote⟩ := Proofs.R9.terminalRequestHasActualOrigin r boot n id req known
  obtain ⟨payload, row, effect, _, exactRequest, _, _, stamp, _, queued, _⟩ :=
    Proofs.R9.terminalStampOnSubmission r author id (configured author) observed
  have same := Option.some.inj (exactRequest.symm.trans wrote)
  subst payload
  subst issue
  have stored := Proofs.R9.queuedEffectPersists r (author+1) req.key.issue (.terminalRequest, id) effect
    queued n (by omega)
  have address : NativeDrain.address effect = (.terminalRequest, id) := by rw [stamp]; rfl
  exact ⟨effect, typedCapturedEffect r input n req.key.issue id .terminalRequest (Or.inr (Or.inl rfl))
    (configured n) applied effect address stored, congrArg Prod.snd address, congrArg Prod.fst address⟩

theorem cancelledStartHasExactDisposition (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (configured : (r.state 0).native.limits = some limits) (n issue id : Nat)
    (cancel : (project r input).cancelledStart n id)
    (belongs : ∃ a, (world (r.state n)).daemon.attempts id = some a ∧ a.key.issue = issue) :
    ∃ x effect, (world (r.state n)).dispatch.issues issue = some x ∧
      ((project r input).modeLedger n issue).effects (.start, id) = some effect ∧
      ((project r input).modeLedger (n+1) issue).nativeDispositions (.start, id) = some .cancelled := by
  obtain ⟨owner, label⟩ := cancel
  have edge := r.nativeStepAt n _ label (by intro a bad; cases bad)
  obtain ⟨_, _, _, ⟨effect, openRow⟩, ⟨ticket, waiting, exactOwner, _, _⟩, _, settled⟩ :=
    edge.drainEffect.cancelledStartExactly
  obtain ⟨attempt, existsAttempt, inIssue⟩ := belongs
  have same := Option.some.inj (waiting.2.2.symm.trans existsAttempt)
  subst attempt
  change ticket.key.issue = issue at inIssue
  have equal : owner = issue := exactOwner.symm.trans inIssue
  rw [equal] at openRow settled
  obtain ⟨m, earlier, wrote⟩ := Proofs.R9A.startTicketOrigin r boot n id ticket waiting.1
  have stamped_cfg (k : Nat) : (r.state k).native.limits.isSome = true := by
    rw [r.configurationIsImmutable, configured]
    rfl
  obtain ⟨old, existsOld, _⟩ :=
    writtenStartHasStamp r m id ticket (stamped_cfg m) wrote (Proofs.R9A.startWrittenHasLabel r m id ticket wrote)
  have had : (world (r.state m)).dispatch.issues issue = some old := by simpa only [inIssue] using existsOld
  obtain ⟨x, existsRow, _⟩ := Proofs.R9.issueModeEpochNeverBackwards r limits configured m issue old had n
    (Nat.le_of_lt earlier)
  exact ⟨x, effect, existsRow,
    by simpa [project, ProjectedModeLedger, NativeDrain.State.ledger, stamped_cfg n] using openRow.1.1,
    by simpa [project, ProjectedModeLedger, NativeDrain.State.ledger, stamped_cfg (n+1)] using settled⟩

#print axioms cancelledStartHasExactDisposition

#print axioms sendHasAuthorMode
#print axioms typedTerminalReceiptComplete

end Engine.V7.Contracts.Ownership
