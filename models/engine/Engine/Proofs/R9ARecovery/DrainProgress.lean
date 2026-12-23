import Engine.Proofs.R9A.DrainBootService
import Engine.Proofs.R9ARecovery.DispositionOrigin
import Engine.Proofs.R9ARecovery.TransferHistory

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

private theorem quietDrainMayCancel (s : RuleRunner.State) (key : EscalationKey) (fence : Nat)
    (stamp : OpaqueModeDrain.Effect) (notMerge : stamp.kind ≠ .mergeAuthorization)
    (notStart : stamp.kind ≠ .start) (notGrant : ∀ id, stamp.kind ≠ .admissionGrant id)
    (quiet : s.native.pendingInput = none) (coherent : s.keepsMode s.fleet)
    (live : (s.native.drain.ledger s.fleet key.issue).process ≠ .crashed)
    (phase : ∃ old target, IssueDrainPhase s key.issue old target)
    (epoch : (s.native.drain.ledger s.fleet key.issue).epoch = fence)
    (effect : (s.native.drain.rows key.issue).effects (NativeDrain.address stamp) = some stamp)
    (disposition : (s.native.drain.rows key.issue).dispositions (NativeDrain.address stamp) = none)
    (receipt : (s.native.drain.rows key.issue).receipts (NativeDrain.address stamp) = none) :
    ∃ e out, NativeDispositionSelects key.issue fence (NativeDrain.address stamp) stamp s e ∧
      RuleRunner.Step Original s .dispatch e out ∧ RuleRunner.NativeUrgency.permits Original s e := by
  let address := NativeDrain.address stamp
  let event : NativeDrain.Event := .cancel key.issue address
  have cancel : NativeDrain.Step s.native.drain s.fleet .dispatch event
      (s.native.drain.setRows key.issue ((s.native.drain.rows key.issue).dispose address .cancelled)) s.fleet :=
    .cancel _ _ _ _ _ ⟨live, phase⟩ ⟨⟨effect, rfl, disposition, notMerge⟩, receipt⟩
      (fun starts => (notStart starts).elim) (fun id same => (notGrant id same).elim)
  have edge : ∃ out, RuleRunner.Step Original s .dispatch (.drain event) out :=
    ⟨_, .drain s rfl cancel coherent (Or.inr (Or.inl rfl)) trivial⟩
  obtain ⟨out, move⟩ := edge
  have normal : Original.allowsNormal s.native := by simp [RuleRunner.Rules.allowsNormal, quiet]
  exact ⟨.drain event, out, ⟨phase, epoch, effect, disposition, Or.inl rfl⟩, move, Or.inr (Or.inl normal)⟩

/-- For an ordinary pending effect, the live drain always permits its exact
cancellation. Fair service may choose transfer instead; either way we
recover the actual first authoritative write, not a later sampled row. -/
theorem survivingUnreceivedEffectGetsFirstDrainRecord (r : Runner Original) (boot : Boots r)
    (service : DispatchService r) (limits : Limits) (configured : (r.state 0).native.limits = some limits)
    (n fence : Nat) (key : EscalationKey) (stamp : OpaqueModeDrain.Effect)
    (notMerge : stamp.kind ≠ .mergeAuthorization) (notStart : stamp.kind ≠ .start)
    (notGrant : ∀ id, stamp.kind ≠ .admissionGrant id) (older : stamp.epoch < fence)
    (fresh : ((r.state n).native.drain.rows key.issue).dispositions (NativeDrain.address stamp) = none)
    (coherent : ∀ m ≥ n, (r.state m).keepsMode (r.state m).fleet)
    (kept : ∀ m ≥ n, let s := r.state m; let address := NativeDrain.address stamp
      (s.native.drain.rows key.issue).dispositions address = none →
        (∃ old target, IssueDrainPhase s key.issue old target) ∧
        (s.native.drain.ledger s.fleet key.issue).epoch = fence ∧
        (s.native.drain.rows key.issue).effects address = some stamp ∧
        (s.native.drain.rows key.issue).receipts address = none ∧
        ∃ row, (world s).dispatch.issues key.issue = some row ∧ row.key key.issue = key ∧ row.modeEpoch = fence) :
    ∃ m ≥ n, ∃ result, NativeRecoveryDrainAt r m key stamp result := by
  let address := NativeDrain.address stamp
  by_cases done : ∃ m ≥ n, ((r.state m).native.drain.rows key.issue).dispositions address ≠ none
  · obtain ⟨m, _, recorded⟩ := done
    obtain ⟨k, _, before, written, event⟩ := ordinaryDispositionHasFirstEdge r boot m key.issue address notGrant recorded
    have later : n ≤ k := Classical.byContradiction fun early => by
      cases result : ((r.state (k+1)).native.drain.rows key.issue).dispositions address with
      | none => exact written result
      | some outcome =>
        have same := Outbox.nativeDispositionPersists r (k+1) key.issue address outcome result n (by omega)
        rw [fresh] at same
        cases same
    obtain ⟨phase, epoch, effect, receipt, row, found, scope, rowEpoch⟩ := kept k later before
    have label : (r.event k = .drain (.cancel key.issue address) ∨ r.event k = .drain (.complete key.issue address) ∨
        ∃ id, r.event k = .drain (.transfer key.issue address id)) := by
      generalize selected : r.event k = e at event ⊢
      cases e <;> try exact False.elim event
      case drain action =>
        cases action <;> try exact False.elim event
        case cancel i a => obtain ⟨rfl, rfl⟩ := event; exact Or.inl rfl
        case complete i a => obtain ⟨rfl, rfl⟩ := event; exact Or.inr (Or.inl rfl)
        case transfer i a id => obtain ⟨rfl, rfl⟩ := event; exact Or.inr (Or.inr ⟨id, rfl⟩)
        case cancelStart i id => exact (notStart (congrArg Prod.fst event.2).symm).elim
    exact ⟨k, later, nativeDispositionSelectionWrites r boot k fence key stamp row
      ⟨phase, epoch, effect, before, label⟩ found scope rowEpoch older⟩
  · have pending (m : Nat) (later : n ≤ m) :
        ((r.state m).native.drain.rows key.issue).dispositions address = none :=
      Classical.byContradiction fun someResult => done ⟨m, later, someResult⟩
    obtain ⟨_, _, _, _, _, _, _, _, _, _, _, dispatchDrain, _⟩ := service
    obtain ⟨m, later, _, selected⟩ := dispatchDrain.1 key.issue fence address stamp n (by
      intro k after
      obtain ⟨m, later, quiet, live⟩ := R9A.eventuallyQuietLiveDrain r boot service configured k key.issue
        (fun cut next => coherent cut (Nat.le_trans after next))
      have atWindow := Nat.le_trans after later
      have missing := pending m atWindow
      obtain ⟨phase, epoch, effect, receipt, _⟩ := kept m atWindow missing
      obtain ⟨e, out, selected, move, urgent⟩ := quietDrainMayCancel (r.state m) key fence stamp notMerge notStart
        notGrant quiet (coherent m atWindow) live phase epoch effect missing receipt
      have policy : r.policy m = Original := by simp [Runner.policy]
      exact ⟨m, later, e, out, selected, policy.symm ▸ move, policy.symm ▸ urgent⟩)
    have missing := pending m later
    obtain ⟨_, _, _, _, row, found, scope, rowEpoch⟩ := kept m later missing
    exact ⟨m, later, nativeDispositionSelectionWrites r boot m fence key stamp row selected found scope rowEpoch older⟩

#print axioms survivingUnreceivedEffectGetsFirstDrainRecord

end Engine.V7.Contracts.Proofs.R9ARecovery
