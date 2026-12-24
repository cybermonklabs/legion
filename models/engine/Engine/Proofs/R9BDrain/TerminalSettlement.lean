import Engine.Proofs.R9BDrain.TerminalClassify
import Engine.Proofs.R9BSilent.TerminalCutoverFrame
import Engine.Proofs.R9.TerminalMarkerAge

namespace Engine.V7.Contracts.Proofs.R9BDrain

open Engine.V6 TimedFleet

/-- Classify the real terminal edge, then release the reservation held at
that edge, not another reservation found later for the same issue. -/
theorem terminalLossSettlesReservation (r : Runner Original) (boot : Boots r)
    (service : Temporal r) (limits : Limits) (config : ∀ n, (r.state n).native.limits = some limits)
    (m epoch : Nat) (key : EscalationKey) (res : Admission.Reservation)
    (current : (timed (r.state m)).current key) (run : CutoverRunAt (r.state m) key epoch res)
    (granted : res.route = .alreadyWorking ∨ ∃ grant, (fleet (r.state m)).grantReplies res.id = some (.committed grant))
    (lost : ¬ (timed (r.state (m+1))).current key)
    (writes : ∀ addr effect,
      let rows := (r.state m).native.drain.rows key.issue
      rows.effects addr = some effect → rows.dispositions addr = none → effect.kind ≠ .mergeAuthorization →
      ∃ k > m, ∃ disposition,
        let ledger := (r.state k).native.drain.ledger (timed (r.state k)) key.issue
        ledger.epoch = epoch ∧ ledger.effects addr = some effect ∧ ledger.dispositions addr = none ∧
        (NativeDispositionSelects key.issue epoch addr effect (r.state k) (r.event k) ∨
          (addr = (.start, effect.id) ∧ r.event k = .drain (.cancelStart key.issue effect.id))) ∧
        ((r.state (k+1)).native.drain.rows key.issue).dispositions addr = some disposition ∧
        (disposition = .completed → ∃ stamp, rows.receipts addr = some stamp)) :
    CutoverTerminalExit r m key epoch res := by
  obtain ⟨⟨old, found, _, exactEpoch⟩, held, belongs⟩ := run
  obtain ⟨owner, coherent, _, actual⟩ := terminalOfCurrentLoss r m key current lost
  have finish := R9BSilent.terminalExitKeepsExactDrainAccounting r boot m epoch key res limits service config
    coherent current held belongs granted owner
  rcases actual with ⟨stopped, actor, oldRow, exactRun, written⟩ | ⟨id, actor, mode, authority, label, request, pending, committed, closed⟩
  · have same := Option.some.inj (oldRow.symm.trans found)
    subst stopped
    let receipt : StopReceipt := ⟨key, actor, key.epoch + 1⟩
    have newer : key.epoch < (old.withStop key actor).row.basis.epoch := by
      rw [exactRun]
      exact Nat.lt_succ_self _
    have newStop : NewStop r m receipt := by
      refine ⟨owner, old, old.withStop key actor, found, written, exactRun.symm, ?_, rfl, ?_⟩
      · intro duplicate
        exact R9.currentRunIsNotReplaced r boot m key current
          ⟨old, found, Or.inr (Or.inl ⟨receipt, duplicate, rfl⟩)⟩
      · change old.row.basis.epoch + 1 = key.epoch + 1
        exact congrArg (· + 1) (congrArg EscalationKey.epoch exactRun).symm
    exact finish _ written exactEpoch newer (Or.inl ⟨rfl, receipt, rfl, rfl, rfl, newStop⟩) writes
  · obtain ⟨closed, oldRow, exactRun, exactMode, written⟩ := closed
    have same := Option.some.inj (oldRow.symm.trans found)
    subst closed
    have modeEq : mode = epoch := exactMode.symm.trans exactEpoch
    rw [modeEq] at request
    have newer : key.epoch < (old.row.edit .done true).basis.epoch := by
      rw [exactRun]
      exact Nat.lt_succ_self _
    exact finish _ written exactEpoch newer (Or.inr ⟨rfl, rfl, id, actor, authority, request, label, pending, committed⟩) writes

#print axioms terminalLossSettlesReservation

end Engine.V7.Contracts.Proofs.R9BDrain
