import Engine.Proofs.R9BSilent.TerminalRelease
import Engine.Proofs.R9.HeldWorkingSlot

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

/-- The terminal record and the later slot release account for the same
run and reservation. Address settlement must still use the actual drain
writer for each outstanding effect, not the release step's label. -/
theorem terminalExitKeepsExactDrainAccounting (r : Runner Original) (boot : Boots r)
    (m epoch : Nat) (key : EscalationKey) (res : Admission.Reservation) (limits : Limits)
    (services : Temporal r) (configured : ∀ k, (r.state k).native.limits = some limits)
    (mode : (r.state (m+1)).keepsMode (timed (r.state (m+1))))
    (current : (timed (r.state m)).current key) (held : res ∈ (fleet (r.state m)).occupied) (belongs : res.key = key)
    (committed : res.route = .alreadyWorking ∨ ∃ grant, (fleet (r.state m)).grantReplies res.id = some (.committed grant))
    (owner : r.owner m = .dispatch) (row : Issue)
    (recorded : (world (r.state (m+1))).dispatch.issues key.issue = some row)
    (modeEpoch : row.modeEpoch = epoch) (newRun : key.epoch < row.row.basis.epoch)
    (ended :
      (row.row.status = .backlog ∧ ∃ stop, stop.stopped = key ∧ stop.newEpoch = key.epoch + 1 ∧
        row.stopped = some stop ∧ NewStop r m stop) ∨
      (row.row.status = .done ∧ row.closed = some key ∧
        ∃ id actor authority, (fleet (r.state m)).finalRequests id = some (.close key actor epoch authority) ∧
          Seen r m (.base (.terminal (.answer id))) ∧ (fleet (r.state m)).finalReplies id = none ∧
          (fleet (r.state (m+1))).finalReplies id = some .committed))
    (disposed : ∀ addr effect,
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
  have stillHeld := (R9.currentAdmittedReservationStays r boot m key res current belongs held committed).1
  have exactRow : (world (r.state (m+1))).dispatch.issues res.key.issue = some row := by rwa [belongs]
  have retired : res.key.epoch < row.row.basis.epoch := by rwa [belongs]
  obtain ⟨k, later, daemon, actual, heldAt, removed, vacant⟩ := releaseAfterRunEpochAdvances r boot (m+1) res row limits
    services.1 services.2.2.1 configured mode stillHeld exactRow retired
  refine ⟨owner, ⟨row, recorded, modeEpoch, ended⟩, ⟨k, later, daemon, actual, heldAt, removed, ?_⟩, disposed⟩
  simpa only [belongs] using vacant

#print axioms terminalExitKeepsExactDrainAccounting

/-- A selected disposition writes its real outcome. Completion can count
only if the exact receipt was already present at the terminal cut. -/
theorem selectedTerminalDispositionReadsOldReceipt (r : Runner Original) (m k issue epoch : Nat)
    (address : NativeDrain.Addr) (effect : OpaqueModeDrain.Effect)
    (selected : NativeDispositionSelects issue epoch address effect (r.state k) (r.event k))
    (receipts : ((r.state k).native.drain.rows issue).receipts address =
      ((r.state m).native.drain.rows issue).receipts address) :
    ∃ outcome, ((r.state (k+1)).native.drain.rows issue).dispositions address = some outcome ∧
      (outcome = .completed → ∃ stamp, ((r.state m).native.drain.rows issue).receipts address = some stamp) := by
  obtain ⟨_, _, _, _, label⟩ := selected
  rcases label with cancelled | completed | ⟨id, transferred⟩
  · have step := (r.nativeStepAt k _ cancelled (by intro _ impossible; cases impossible)).drainEffect
    exact ⟨.cancelled, step.cancelWithoutPending.2.2.2.2, fun impossible => by cases impossible⟩
  · have step := (r.nativeStepAt k _ completed (by intro _ impossible; cases impossible)).drainEffect
    obtain ⟨_, _, ⟨_, stamp, _, read, _⟩, written⟩ := step.completedExactly
    exact ⟨.completed, written, fun _ => ⟨stamp, receipts.symm.trans read⟩⟩
  · have step := (r.nativeStepAt k _ transferred (by intro _ impossible; cases impossible)).drainEffect
    obtain ⟨_, _, _, _, _, _, _, _, written, _⟩ := step.transferredExactly
    exact ⟨_, written, fun impossible => by cases impossible⟩

#print axioms selectedTerminalDispositionReadsOldReceipt

end Engine.V7.Contracts.Proofs.R9BSilent
