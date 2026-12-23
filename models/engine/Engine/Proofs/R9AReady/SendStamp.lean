import Engine.Proofs.Ownership.Mode
import Engine.Proofs.R9.NativeStampFrame
import Engine.Proofs.R9.NativeRowProvenance
import Engine.Proofs.R9A.StartOrigin
import Engine.Proofs.R9AReady.SendGate

namespace Engine.V7.Contracts.Proofs.R9AReady

open Engine.V6 TimedFleet R9A

/-- Sending the exact ticket leaves a durable execution grant with the mode
stamp observed when that ticket was authored, not the mode of later input. -/
theorem sentExecutionStamp (r : Runner Original) (input : InputTrace) (boot : Boots r)
    {limits : Limits} (cfg : (r.state 0).native.limits = some limits) (send id : Nat) (ticket : StartClock)
    (stored : (timed (r.state send)).starts id = some ticket)
    (sent : StartSent r send id ticket.key) :
    ((r.state (send + 1)).native.drain.rows ticket.key.issue).effects (.executionGrant, id) =
      some ⟨id, .executionGrant, .a2, (project r input).attemptMode id⟩ ∧
    ((r.state (send + 1)).native.drain.rows ticket.key.issue).dispositions (.executionGrant, id) = none ∧
    RuleRunner.nativeDeciderOwns (r.state send).native.drain (timed (r.state send)) ticket.key ∧
    ∃ row, (world (r.state send)).dispatch.issues ticket.key.issue = some row ∧
      row.modeEpoch = (project r input).attemptMode id := by
  have configured (n : Nat) : (r.state n).native.limits.isSome = true := by
    rw [(r.configurationIsImmutable n).trans cfg]; rfl
  obtain ⟨author, prior, written⟩ := startTicketOrigin r boot send id ticket stored
  obtain ⟨origin, found, queued⟩ := Ownership.writtenStartHasStamp r author id ticket
    (configured author) written (startWrittenHasLabel r author id ticket written)
  have mode := Ownership.projectedAuthorStamp r input author id ticket origin written found
    (fun n other authored => (startWrittenUnique r n author id other ticket authored written).1)
  let intent : OpaqueModeDrain.Effect := ⟨id, .start, NativeDrain.issueMode origin, origin.modeEpoch⟩
  have persisted := R9.queuedEffectPersists r (author + 1) ticket.key.issue (.start, id) intent queued send
    (Nat.succ_le_of_lt prior)
  obtain ⟨pending, ⟨current, currentRead, currentKey, _⟩, _⟩ := exactSendPassesEpoch r cfg send id ticket stored sent
  obtain ⟨_, grant⟩ := Ownership.sendConsumesStartStamp r input send ticket.key.issue id intent rfl rfl
    (configured send) sent.1 ⟨_, pending.2.2, rfl⟩ persisted
  have capture := Ownership.observedSendCaptured r send id sent.1
  have native := r.nativeStepAt send _ rfl (by intro a no; rw [no] at capture; cases capture)
  have plain : r.policy send = Original := by simp [Runner.policy]
  rw [plain] at native
  have permission := (native.captureEdge (configured send) capture).1
  have executionCapture : NativeDrain.captureQueue (r.state send).native.drain (timed (r.state send))
      (timed (r.state (send + 1))) (.send id) ticket.key.issue (.executionGrant, id) =
      some { intent with kind := .executionGrant } := by
    simp [NativeDrain.captureQueue, NativeDrain.world, pending.2.2, persisted, sent.2.1]
  have missing := (permission.2.1 _ _ _ executionCapture).2.1
  have noOldDisposition := (R9.nativeRowsHaveProvenance r boot send ticket.key.issue (.executionGrant, id) missing).2
  have unchangedDisposition : ((r.state (send + 1)).native.drain.rows ticket.key.issue).dispositions (.executionGrant, id) = none := by
    rw [(native.captureEdge (configured send) capture).2.1]
    exact noOldDisposition
  have atAddr := Ownership.sendAppliedHasCapture r send ticket.key.issue id sent.1 ⟨_, pending.2.2, rfl⟩
  obtain ⟨row, read, active | fault, _, _, stepless⟩ :=
    (permission.2.2 _ _ atAddr).1 intent persisted
  · have same := Option.some.inj (read.symm.trans currentRead)
    subst current
    obtain ⟨_, phase, ledgerEpoch, rowEpoch, label⟩ := active
    have a2 : intent.mode = .a2 := by
      exact label.symm.trans (by simp [NativeDrain.issueMode, stepless])
    have exactGrant : { intent with kind := .executionGrant } =
        (⟨id, .executionGrant, .a2, (project r input).attemptMode id⟩ : OpaqueModeDrain.Effect) := by
      change (⟨id, .executionGrant, intent.mode, origin.modeEpoch⟩ : OpaqueModeDrain.Effect) = _
      rw [a2, mode]
    rw [exactGrant] at grant
    exact ⟨grant, unchangedDisposition, ⟨row, read, currentKey, stepless, a2 ▸ phase, ledgerEpoch.trans rowEpoch.symm⟩,
      row, read, rowEpoch.trans mode.symm⟩
  · cases fault.1

#print axioms sentExecutionStamp

end Engine.V7.Contracts.Proofs.R9AReady
