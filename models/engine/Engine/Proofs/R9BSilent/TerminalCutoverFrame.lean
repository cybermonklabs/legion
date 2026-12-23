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

private theorem terminalQueueFrozenThrough (r : Runner Original) (limits : Limits)
    (config : ∀ k, (r.state k).native.limits = some limits) (first last issue : Nat)
    (old target : OpaqueModeDrain.Mode) (later : first ≤ last)
    (phase : ∀ j, first ≤ j → j < last → IssueDrainPhase (r.state j) issue old target)
    (noExit : ∀ j, first ≤ j → j < last → ¬ Outbox.DrainExitLabel (r.state j) (r.event j) issue) :
    ((r.state last).native.drain.rows issue).effects = ((r.state first).native.drain.rows issue).effects := by
  obtain ⟨len, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction len with
  | zero => rfl
  | succ len prior =>
    let j := first + len
    have after : first ≤ j := Nat.le_add_right ..
    have before : j < first + (len + 1) := by dsimp [j]; omega
    have unchanged := prior
      (fun k lower upper => phase k lower (Nat.lt_trans upper before))
      (fun k lower upper => noExit k lower (Nat.lt_trans upper before))
    cases sender : r.senderEvent j with
    | some a =>
      change ((r.state (j+1)).native.drain.rows issue).effects = _
      rw [((r.senderMoveAt j a).mp sender).2.1]
      exact unchanged
    | none =>
      have step := r.valid j
      rw [sender] at step
      have move : RuleRunner.Step Original (r.state j) (r.owner j) (r.event j) (r.state (j+1)) :=
        by simpa only [Runner.policy, ite_self] using step.1
      cases captured : (r.event j).capturedFleet with
      | none => exact (Outbox.withoutCaptureFreezesQueue move captured (noExit j after before)).trans unchanged
      | some label =>
        obtain ⟨guards, wrote, _⟩ := move.captureEdge (by rw [config j]; rfl) captured
        change ((r.state (j+1)).native.drain.rows issue).effects = _
        rw [wrote, ← unchanged]
        funext addr
        cases found : NativeDrain.captureQueue (r.state j).native.drain (r.state j).fleet
            (r.state (j+1)).fleet label issue addr with
        | none => simp [NativeDrain.State.afterFleet, found] <;> rfl
        | some effect =>
          obtain ⟨_, _, row, _, eligible⟩ := guards.2.1 issue addr effect found
          change ((r.state j).native.drain.ledger (r.state j).fleet issue).activeAt row effect at eligible
          cases (phase j after before).symm.trans eligible.2.1

/-- A settlement recorded by the end of an uninterrupted terminal drain
names its first ordinary writer, even if that end sample selects a switch. -/
theorem terminalDrainSettlementNamesFirstWriter (r : Runner Original) (limits : Limits)
    (config : ∀ j, (r.state j).native.limits = some limits) (terminal bound issue epoch : Nat)
    (old target : OpaqueModeDrain.Mode) (address : NativeDrain.Addr) (effect : OpaqueModeDrain.Effect)
    (queued : ((r.state terminal).native.drain.rows issue).effects address = some effect)
    (vacant : ((r.state (terminal+1)).native.drain.rows issue).dispositions address = none)
    (phase : ∀ k, terminal ≤ k → k < bound → IssueDrainPhase (r.state k) issue old target)
    (era : ∀ k, terminal ≤ k → k < bound → ((r.state k).native.drain.ledger (timed (r.state k)) issue).epoch = epoch)
    (noExit : ∀ k, terminal ≤ k → k < bound → ¬ Outbox.DrainExitLabel (r.state k) (r.event k) issue)
    (later : terminal+1 < bound) (settled : ((r.state bound).native.drain.rows issue).dispositions address ≠ none) :
    ∃ k > terminal, ∃ outcome,
      let ledger := (r.state k).native.drain.ledger (timed (r.state k)) issue
      ledger.epoch = epoch ∧ ledger.effects address = some effect ∧ ledger.dispositions address = none ∧
      (NativeDispositionSelects issue epoch address effect (r.state k) (r.event k) ∨
        (address = (.start, effect.id) ∧ r.event k = .drain (.cancelStart issue effect.id))) ∧
      ((r.state (k+1)).native.drain.rows issue).dispositions address = some outcome ∧
      (outcome = .completed → ∃ stamp, ((r.state terminal).native.drain.rows issue).receipts address = some stamp) := by
  obtain ⟨k, first, before, empty, didWrite⟩ := firstSomeDisposition
    (fun j => ((r.state j).native.drain.rows issue).dispositions address) (terminal+1) bound vacant later settled
  have lower : terminal ≤ k := by omega
  cases saved : ((r.state (k+1)).native.drain.rows issue).dispositions address with
  | none => exact (didWrite saved).elim
  | some outcome =>
    have sameQueue := terminalQueueFrozenThrough r limits config terminal k issue old target lower
      (fun j after earlier => phase j after (Nat.lt_trans earlier before))
      (fun j after earlier => noExit j after (Nat.lt_trans earlier before))
    have stored := (congrFun sameQueue address).trans queued
    have selected := firstOrdinaryDispositionNamesWriter r k issue epoch address effect outcome
      ⟨old, target, phase k lower before⟩ (era k lower before) stored (noExit k lower before) empty saved
    refine ⟨k, first, outcome, era k lower before, stored, empty, selected, saved, ?_⟩
    rcases selected with disposition | ⟨atAddress, cancelled⟩
    · have receipts := drainReceiptsStayFrozen r limits config terminal k issue old target lower
        (fun j after earlier => phase j after (Nat.lt_trans earlier before))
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
