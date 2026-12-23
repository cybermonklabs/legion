import Engine.Proofs.Outbox.WorkWindow
import Engine.Proofs.Ownership.AuthorHistory
import Engine.Proofs.R9.NativeRowProvenance

namespace Engine.V7.Contracts.Proofs.Outbox

open Engine.V6 TimedFleet

structure WorkWindowAt (s : RuleRunner.State) (issue : IssueId) (addr : NativeDrain.Addr)
    (row : Issue) (effect : OpaqueModeDrain.Effect) : Prop where
  queued : (s.native.drain.rows issue).effects addr = some effect
  active : (s.native.drain.ledger s.fleet issue).phase = .active effect.mode
  epoch : (s.native.drain.ledger s.fleet issue).epoch = effect.epoch
  rowEpoch : row.modeEpoch = effect.epoch
  mode : NativeDrain.issueMode row = effect.mode
  undisposed : (s.native.drain.rows issue).dispositions addr = none

theorem authorOpensWindow (r : Runner Original) (boot : Boots r) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits) (source issue : Nat)
    (addr : NativeDrain.Addr)
    (effect : OpaqueModeDrain.Effect) (label : TimedFleet.Event)
    (actual : (r.event source).capturedFleet = some label)
    (queued : NativeDrain.captureQueue (r.state source).native.drain (timed (r.state source))
      (timed (r.state (source+1))) label issue addr = some effect)
    : ∃ row, (world (r.state (source+1))).dispatch.issues issue = some row ∧
        WorkWindowAt (r.state (source+1)) issue addr row effect := by
  have enabled : (r.state source).native.limits.isSome = true := by
    rw [r.configurationIsImmutable, configured]
    rfl
  have step := r.nativeStepAt source _ rfl (by intro action sender; rw [sender] at actual; cases actual)
  obtain ⟨guard, after, _⟩ := step.captureEdge enabled actual
  obtain ⟨_, fresh, old, found, permitted⟩ := guard.2.1 issue addr effect queued
  have active : ((r.state source).native.drain.ledger (timed (r.state source)) issue).activeAt old effect := by
    have policy : r.policy source = Original := by simp [Runner.policy]
    rw [policy] at permitted
    exact permitted
  obtain ⟨_, phase, nativeEpoch, oldEpoch, mode⟩ := active
  obtain ⟨next, stored, nextEpoch, stepless⟩ := guard.1 issue old found
  have modes : NativeDrain.issueMode next = NativeDrain.issueMode old := by simp only [NativeDrain.issueMode, stepless]
  obtain ⟨nativePhase, nativeStamp, sameDisposition⟩ :=
    R9.ordinaryWindow (s := (r.state source).native.drain) (t := (r.state (source+1)).native.drain)
      addr found stored nextEpoch modes (by rw [after]; rfl) (by rw [after]; rfl)
  have empty := (R9.nativeRowsHaveProvenance r boot source issue addr fresh).2
  have written : ((r.state (source+1)).native.drain.rows issue).effects addr = some effect := by
    rw [after]
    simp [NativeDrain.State.afterFleet, queued]
  exact ⟨next, stored, written, nativePhase.trans phase, nativeStamp.trans nativeEpoch,
    nextEpoch.trans oldEpoch, modes.trans mode, sameDisposition.trans empty⟩

private theorem authorWindow (r : Runner Original) (boot : Boots r) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits) (source n issue : Nat)
    (before : source < n) (addr : NativeDrain.Addr) (notGrant : ∀ gen, addr.1 ≠ .admissionGrant gen)
    (effect : OpaqueModeDrain.Effect) (label : TimedFleet.Event)
    (actual : (r.event source).capturedFleet = some label)
    (queued : NativeDrain.captureQueue (r.state source).native.drain (timed (r.state source))
      (timed (r.state (source+1))) label issue addr = some effect)
    (row : Issue) (current : (world (r.state n)).dispatch.issues issue = some row)
    (epoch : row.modeEpoch = effect.epoch) : WorkWindowAt (r.state n) issue addr row effect := by
  obtain ⟨first, found, initial⟩ := authorOpensWindow r boot limits configured source issue addr effect label actual queued
  obtain ⟨window, currentMode⟩ := activeWorkWindowPersists r limits configured addr notGrant effect.mode
    (Nat.succ_le_of_lt before) found current (epoch.trans initial.rowEpoch.symm) initial.active
  exact ⟨R9.queuedEffectPersists r (source+1) issue addr effect initial.queued n (Nat.succ_le_of_lt before),
    window.1.trans initial.active, window.2.1.trans initial.epoch,
    epoch, currentMode.trans initial.mode, window.2.2.trans initial.undisposed⟩

theorem reportKeepsWorkWindow (r : Runner Original) (boot : Boots r) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits) (n issue id : Nat) (report : AuthoredReport) (row : Issue)
    (intent : (world (r.state n)).agents.reports id = some report) (belongs : report.key.issue = issue)
    (current : (world (r.state n)).dispatch.issues issue = some row) (epoch : report.modeEpoch = row.modeEpoch) :
    ∃ effect, WorkWindowAt (r.state n) issue (.reportAcceptance, id) row effect := by
  obtain ⟨k, prior, old, label, found, fresh, written⟩ := Ownership.reportHistory r boot n id report intent
  rw [belongs] at found
  let effect : OpaqueModeDrain.Effect := ⟨id, .reportAcceptance, NativeDrain.issueMode old, report.modeEpoch⟩
  refine ⟨effect, authorWindow r boot limits configured k n issue prior (.reportAcceptance, id)
    (by intro _ impossible; cases impossible) effect _ label ?_ row current epoch.symm⟩
  change (if decide (id = id ∧ (world (r.state k)).agents.reports id = none) &&
    ((world (r.state (k+1))).agents.reports id).any (fun a => decide (a.key.issue = issue)) then
      ((world (r.state k)).dispatch.issues issue).map (fun x =>
        (⟨id, .reportAcceptance, NativeDrain.issueMode x,
          ((world (r.state (k+1))).agents.reports id |>.map AuthoredReport.modeEpoch).getD x.modeEpoch⟩ : OpaqueModeDrain.Effect))
    else none) = _
  simp [effect, found, fresh, written, belongs]

theorem decisionKeepsWorkWindow (r : Runner Original) (boot : Boots r) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits) (n issue id : Nat) (decision : AuthoredDecision) (row : Issue)
    (intent : (world (r.state n)).agents.decisions id = some decision) (belongs : decision.key.issue = issue)
    (current : (world (r.state n)).dispatch.issues issue = some row) (epoch : decision.modeEpoch = row.modeEpoch) :
    ∃ effect, WorkWindowAt (r.state n) issue (.workDecision, id) row effect := by
  obtain ⟨k, prior, old, label, found, fresh, written⟩ := Ownership.workDecisionHistory r boot n id decision intent
  rw [belongs] at found
  let effect : OpaqueModeDrain.Effect := ⟨id, .workDecision, NativeDrain.issueMode old, decision.modeEpoch⟩
  refine ⟨effect, authorWindow r boot limits configured k n issue prior (.workDecision, id)
    (by intro _ impossible; cases impossible) effect _ label ?_ row current epoch.symm⟩
  change (if decide (id = id ∧ (world (r.state k)).agents.decisions id = none) &&
    ((world (r.state (k+1))).agents.decisions id).any (fun a => decide (a.key.issue = issue)) then
      ((world (r.state k)).dispatch.issues issue).map (fun x =>
        (⟨id, .workDecision, NativeDrain.issueMode x,
          ((world (r.state (k+1))).agents.decisions id |>.map AuthoredDecision.modeEpoch).getD x.modeEpoch⟩ : OpaqueModeDrain.Effect))
    else none) = _
  simp [effect, found, fresh, written, belongs]

#print axioms reportKeepsWorkWindow
#print axioms decisionKeepsWorkWindow

end Engine.V7.Contracts.Proofs.Outbox
