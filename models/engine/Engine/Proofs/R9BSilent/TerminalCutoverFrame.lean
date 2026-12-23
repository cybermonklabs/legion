import Engine.Proofs.R9BSilent.TerminalRelease
import Engine.Proofs.R9.HeldWorkingSlot

import Engine.Proofs.R9BSilent.DispositionWriter
import Engine.Proofs.R9BSilent.DrainReceiptFrame
import Engine.Proofs.Outbox.DrainFreeze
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

private theorem firstSomeDisposition (records : Nat → Option OpaqueModeDrain.Disposition) (m bound : Nat)
    (empty : records m = none) (later : m < bound) (nonempty : records bound ≠ none) :
    ∃ k, m ≤ k ∧ k < bound ∧ records k = none ∧ records (k+1) ≠ none := by
  induction bound with
  | zero => omega
  | succ bound ih =>
    by_cases earlier : records bound = none
    · exact ⟨bound, by omega, Nat.lt_succ_self _, earlier, nonempty⟩
    · have after : m < bound := by
        by_cases same : m = bound
        · subst bound; exact (earlier empty).elim
        · omega
      obtain ⟨k, lower, upper, before, after⟩ := ih after earlier
      exact ⟨k, lower, Nat.lt_trans upper (Nat.lt_succ_self _), before, after⟩

/-- Eventual settlement on one continuing terminal drain names its first
actual writer. This excludes a handover written by a compare-and-set. -/
theorem terminalDrainSettlementNamesFirstWriter (r : Runner Original) (limits : Limits)
    (config : ∀ j, (r.state j).native.limits = some limits) (terminal issue epoch : Nat)
    (old target : OpaqueModeDrain.Mode) (address : NativeDrain.Addr) (effect : OpaqueModeDrain.Effect)
    (queued : ((r.state terminal).native.drain.rows issue).effects address = some effect)
    (vacant : ((r.state (terminal+1)).native.drain.rows issue).dispositions address = none)
    (phase : ∀ k ≥ terminal, IssueDrainPhase (r.state k) issue old target)
    (era : ∀ k ≥ terminal, ((r.state k).native.drain.ledger (timed (r.state k)) issue).epoch = epoch)
    (noExit : ∀ k ≥ terminal, ¬ Outbox.DrainExitLabel (r.state k) (r.event k) issue)
    (settled : ∃ bound > terminal+1, ((r.state bound).native.drain.rows issue).dispositions address ≠ none) :
    ∃ k > terminal, ∃ outcome,
      let ledger := (r.state k).native.drain.ledger (timed (r.state k)) issue
      ledger.epoch = epoch ∧ ledger.effects address = some effect ∧ ledger.dispositions address = none ∧
      (NativeDispositionSelects issue epoch address effect (r.state k) (r.event k) ∨
        (address = (.start, effect.id) ∧ r.event k = .drain (.cancelStart issue effect.id))) ∧
      ((r.state (k+1)).native.drain.rows issue).dispositions address = some outcome ∧
      (outcome = .completed → ∃ stamp, ((r.state terminal).native.drain.rows issue).receipts address = some stamp) := by
  obtain ⟨bound, later, final⟩ := settled
  obtain ⟨k, first, _, empty, didWrite⟩ := firstSomeDisposition
    (fun j => ((r.state j).native.drain.rows issue).dispositions address) (terminal+1) bound vacant later final
  have lower : terminal ≤ k := by omega
  cases saved : ((r.state (k+1)).native.drain.rows issue).dispositions address with
  | none => exact (didWrite saved).elim
  | some outcome =>
    have sameQueue := Outbox.drainQueueStaysFrozen r limits config terminal issue
      (fun j after => ⟨old, target, phase j after⟩) noExit k lower
    have stored := (congrFun sameQueue address).trans queued
    have selected := firstOrdinaryDispositionNamesWriter r k issue epoch address effect outcome
      ⟨old, target, phase k lower⟩ (era k lower) stored (noExit k lower) empty saved
    refine ⟨k, first, outcome, era k lower, stored, empty, selected, saved, ?_⟩
    rcases selected with disposition | ⟨atAddress, cancelled⟩
    · have receipts := drainReceiptsStayFrozen r limits config terminal k issue old target lower
        (fun j after _ => phase j after)
      obtain ⟨same, written, justified⟩ :=
        selectedTerminalDispositionReadsOldReceipt r terminal k issue epoch address effect disposition (congrFun receipts address)
      have eq := Option.some.inj (written.symm.trans saved)
      exact fun complete => justified (eq.trans complete)
    · have step := (r.nativeStepAt k _ cancelled (by intro _ impossible; cases impossible)).drainEffect
      have wrote := step.cancelledStartExactly.2.2.2.2.2.2
      rw [atAddress] at saved
      have eq := Option.some.inj (wrote.symm.trans saved)
      exact fun complete => OpaqueModeDrain.Disposition.noConfusion (eq.trans complete)

#print axioms terminalDrainSettlementNamesFirstWriter

end Engine.V7.Contracts.Proofs.R9BSilent
