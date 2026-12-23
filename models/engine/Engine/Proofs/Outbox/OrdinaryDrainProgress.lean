import Engine.Proofs.Outbox.DispositionHistory
import Engine.Proofs.Outbox.LiveQuiet
import Engine.Proofs.Outbox.QueueEpoch
import Engine.Proofs.Outbox.ReceiptEpoch
import Engine.Proofs.R9.DrainEnable
import Engine.Proofs.R9.NativeStampFrame

namespace Engine.V7.Contracts.Proofs.Outbox

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

/-- At a quiet live sample of a native drain, an exact open row offers the
actual Dispatch disposition: completion after a pre-fence receipt, otherwise
cancellation behind the native live-start and held-grant guards. -/
theorem openDispositionOffered (s : RuleRunner.State) (issue epoch : Nat) (addr : NativeDrain.Addr)
    (source : OpaqueModeDrain.Effect) (live : NativeDrain.InDrain s.native.drain s.fleet issue)
    (current : (s.native.drain.ledger s.fleet issue).epoch = epoch)
    (opened : NativeDrain.Open s.native.drain issue addr source)
    (stamped : ∀ stamp, (s.native.drain.rows issue).receipts addr = some stamp → stamp < epoch)
    (settled : ∀ stamp, (s.native.drain.rows issue).receipts addr = some stamp →
      s.native.drain.mayCompleteStart s.fleet issue source stamp)
    (noStart : NativeDrain.NoLiveStart s.fleet issue addr)
    (noHeld : ∀ gen, addr.1 = .admissionGrant gen → ¬ NativeDrain.HeldPendingGrant s.fleet issue addr.2)
    (quiet : s.native.pendingInput = none) (mode : s.keepsMode s.fleet) :
    ∃ event next, NativeDispositionSelects issue epoch addr source s event ∧
      RuleRunner.Step Original s .dispatch event next ∧ RuleRunner.NativeUrgency.permits Original s event := by
  cases receipt : (s.native.drain.rows issue).receipts addr with
  | some stamp =>
    obtain ⟨next, step, urgency, selected, _⟩ := R9.drainReceiptDispositionEnabled s issue epoch stamp addr source
      live opened receipt (stamped stamp receipt) (settled stamp receipt) current quiet mode
    exact ⟨_, next, selected, step, urgency⟩
  | none =>
    obtain ⟨next, step, urgency, selected, _⟩ := R9.drainCancellationEnabled s issue epoch addr source live
      ⟨opened, receipt⟩ noStart noHeld current quiet mode
    exact ⟨_, next, selected, step, urgency⟩

private theorem dispositionEdgeWrites {rules : Rules} {s t : RuleRunner.State} {p}
    {issue : IssueId} {addr : NativeDrain.Addr} {event : NativeDrain.Event}
    (kind : event = .cancel issue addr ∨ event = .complete issue addr ∨ ∃ id, event = .transfer issue addr id)
    (step : RuleRunner.Step rules s p (.drain event) t) :
    ∃ outcome, (t.native.drain.rows issue).dispositions addr = some outcome := by
  rcases kind with rfl | rfl | ⟨id, rfl⟩
  · cases step
    expose_names
    exact ⟨_, (NativeDrain.Step.cancelWithoutPending move).2.2.2.2⟩
  · cases step
    expose_names
    exact ⟨_, (NativeDrain.Step.completedExactly move).2.2.2⟩
  · cases step
    expose_names
    obtain ⟨_, _, _, _, _, _, _, _, written, _⟩ := NativeDrain.Step.transferredExactly move
    exact ⟨_, written⟩

/-- The real runner edge that disposition service selects writes a
disposition at the selected address: cancel, complete and transfer all do. -/
theorem selectedDispositionWritten {rules : Rules} (r : Runner rules) (n issue epoch : Nat)
    (addr : NativeDrain.Addr) (source : OpaqueModeDrain.Effect)
    (selected : NativeDispositionSelects issue epoch addr source (r.state n) (r.event n)) :
    ∃ outcome, ((r.state (n + 1)).native.drain.rows issue).dispositions addr = some outcome := by
  obtain ⟨_, _, _, _, label⟩ := selected
  rcases label with taken | taken | ⟨id, taken⟩
  · exact dispositionEdgeWrites (Or.inl rfl)
      (r.nativeStepAt n _ taken (by intro _ impossible; cases impossible))
  · exact dispositionEdgeWrites (Or.inr (Or.inl rfl))
      (r.nativeStepAt n _ taken (by intro _ impossible; cases impossible))
  · exact dispositionEdgeWrites (Or.inr (Or.inr ⟨id, rfl⟩))
      (r.nativeStepAt n _ taken (by intro _ impossible; cases impossible))

/-- While a row queued in one fixed drain stays undisposed, a legal Dispatch
disposition of that exact row is offered at a real quiet live sample past
every threshold. The exact address, the absence of a merge kind and the
pre-fence receipt stamp come from the booted run, not from assumptions. -/
theorem openDispositionRecurs (r : Runner Original) (boot : Boots r) (service : DispatchService r)
    (limits : Limits) (configured : ∀ n, (r.state n).native.limits = some limits)
    (entry issue epoch : Nat) (old target : Mode) (addr : NativeDrain.Addr) (source : OpaqueModeDrain.Effect)
    (stale : source.epoch < epoch)
    (stays : ∀ m ≥ entry, ((r.state m).native.drain.ledger (timed (r.state m)) issue).phase = .draining old target ∧
      ((r.state m).native.drain.ledger (timed (r.state m)) issue).epoch = epoch)
    (queued : ((r.state entry).native.drain.rows issue).effects addr = some source)
    (undisposed : ∀ m ≥ entry, ((r.state m).native.drain.rows issue).dispositions addr = none)
    (settled : ∀ m ≥ entry, ∀ stamp, ((r.state m).native.drain.rows issue).receipts addr = some stamp →
      (r.state m).native.drain.mayCompleteStart (timed (r.state m)) issue source stamp)
    (noStart : ∀ m ≥ entry, NativeDrain.NoLiveStart (timed (r.state m)) issue addr)
    (noHeld : ∀ m ≥ entry, ∀ gen, addr.1 = .admissionGrant gen →
      ¬ NativeDrain.HeldPendingGrant (timed (r.state m)) issue addr.2)
    (keeps : ∀ m ≥ entry, (r.state m).keepsMode (r.state m).fleet) :
    ∀ k ≥ entry, ∃ m ≥ k, ∃ event next, NativeDispositionSelects issue epoch addr source (r.state m) event ∧
      RuleRunner.Step (r.policy m) (r.state m) .dispatch event next ∧
      RuleRunner.NativeUrgency.permits (r.policy m) (r.state m) event := by
  have shape := (nativeQueueEpochBound r boot limits (configured 0) entry issue addr source queued).1
  have kind : source.kind ≠ .mergeAuthorization := by
    intro merge
    apply shape.notMerge
    rw [← shape.address]
    exact merge
  intro k lower
  obtain ⟨m, later, quiet, live⟩ := quietLiveIssueRecurs r boot service limits configured k issue
    (fun j after => keeps j (Nat.le_trans lower after))
  have past : m ≥ entry := Nat.le_trans lower later
  have saved := R9.queuedEffectPersists r entry issue addr source queued m past
  have stamped (stamp : Nat) (recorded : ((r.state m).native.drain.rows issue).receipts addr = some stamp) :
      stamp < epoch := by
    rw [receiptReadsQueuedEpoch r boot limits (configured 0) m issue addr source stamp saved recorded]
    exact stale
  have policy : r.policy m = Original := by simp [Runner.policy]
  refine ⟨m, later, ?_⟩
  rw [policy]
  exact openDispositionOffered (r.state m) issue epoch addr source ⟨live, old, target, (stays m past).1⟩
    (stays m past).2 ⟨saved, shape.address, undisposed m past, kind⟩ stamped (settled m past)
    (noStart m past) (noHeld m past)
    quiet (keeps m past)

/-- A row queued in a fixed native drain eventually has a lasting
disposition when the native live-start and held-grant guards hold for its
address. Dispatch service selects the actual cancel, complete or transfer
edge, that edge writes a disposition, and no later edge removes it. A
non-start, non-execution, non-grant address meets the guards by constructor disjointness. -/
theorem ordinaryDrainEventuallyDisposes (r : Runner Original) (boot : Boots r) (service : DispatchService r)
    (limits : Limits) (configured : ∀ n, (r.state n).native.limits = some limits)
    (entry issue epoch : Nat) (old target : Mode) (addr : NativeDrain.Addr) (source : OpaqueModeDrain.Effect)
    (stale : source.epoch < epoch)
    (stays : ∀ m ≥ entry, ((r.state m).native.drain.ledger (timed (r.state m)) issue).phase = .draining old target ∧
      ((r.state m).native.drain.ledger (timed (r.state m)) issue).epoch = epoch)
    (queued : ((r.state entry).native.drain.rows issue).effects addr = some source)
    (settled : ∀ m ≥ entry, ∀ stamp, ((r.state m).native.drain.rows issue).receipts addr = some stamp →
      (r.state m).native.drain.mayCompleteStart (timed (r.state m)) issue source stamp)
    (noStart : ∀ m ≥ entry, NativeDrain.NoLiveStart (timed (r.state m)) issue addr)
    (noHeld : ∀ m ≥ entry, ∀ gen, addr.1 = .admissionGrant gen →
      ¬ NativeDrain.HeldPendingGrant (timed (r.state m)) issue addr.2)
    (keeps : ∀ m ≥ entry, (r.state m).keepsMode (r.state m).fleet) :
    ∃ n ≥ entry, ∀ m ≥ n, ∃ outcome, ((r.state m).native.drain.rows issue).dispositions addr = some outcome := by
  by_cases disposed : ∃ n ≥ entry, ∃ outcome, ((r.state n).native.drain.rows issue).dispositions addr = some outcome
  · obtain ⟨n, later, outcome, saved⟩ := disposed
    exact ⟨n, later, fun m after => ⟨outcome, nativeDispositionPersists r n issue addr outcome saved m after⟩⟩
  · have undisposed : ∀ m ≥ entry, ((r.state m).native.drain.rows issue).dispositions addr = none := by
      intro m later
      cases found : ((r.state m).native.drain.rows issue).dispositions addr with
      | none => rfl
      | some outcome => exact (disposed ⟨m, later, outcome, found⟩).elim
    have dispositions : DrainDispositionService r := service.2.2.2.2.2.2.2.2.2.2.2.1
    obtain ⟨n, later, _, selected⟩ := dispositions.1 issue epoch addr source entry
      (openDispositionRecurs r boot service limits configured entry issue epoch old target addr source stale stays
        queued undisposed settled noStart noHeld keeps)
    obtain ⟨outcome, written⟩ := selectedDispositionWritten r n issue epoch addr source selected
    exact (disposed ⟨n + 1, Nat.le_succ_of_le later, outcome, written⟩).elim

#print axioms openDispositionOffered
#print axioms selectedDispositionWritten
#print axioms openDispositionRecurs
#print axioms ordinaryDrainEventuallyDisposes

end Engine.V7.Contracts.Proofs.Outbox
