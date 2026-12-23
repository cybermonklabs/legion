import Engine.Proofs.R9.GrantHandoverFrames

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private def RowProvenance (row : NativeDrain.Rows) : Prop :=
  ∀ address, row.effects address = none → row.receipts address = none ∧ row.dispositions address = none

private def LedgerProvenance (s : NativeDrain.State) : Prop := ∀ i, RowProvenance (s.rows i)

private theorem queueCaptureKeepsProvenance (s : NativeDrain.State) (f t : TimedFleet.State)
    (event : TimedFleet.Event) (prior : LedgerProvenance s) : LedgerProvenance (s.afterFleet f event t) := by
  intro i address absent
  change (NativeDrain.captureQueue s f t event i address).orElse (fun _ => (s.rows i).effects address) = none at absent
  have previous : (s.rows i).effects address = none := by
    cases queued : NativeDrain.captureQueue s f t event i address with
    | none => simpa [queued] using absent
    | some effect => simp [queued] at absent
  obtain ⟨receipt, disposition⟩ := prior i address previous
  exact ⟨by simp [NativeDrain.State.afterFleet, previous, receipt], disposition⟩

private theorem captureFleetProvenance (s : RuleRunner.State) (t : TimedFleet.State) (event : TimedFleet.Event)
    (prior : LedgerProvenance s.native.drain) : LedgerProvenance (s.native.captureFleet s.fleet event t).drain := by
  unfold RuleRunner.NativeState.captureFleet
  split
  · exact queueCaptureKeepsProvenance _ _ _ _ prior
  · exact prior

private theorem captureGapProvenance (s : RuleRunner.State) (t : TimedFleet.State) (event : GapControls.Event)
    (prior : LedgerProvenance s.native.drain) : LedgerProvenance (s.native.captureGap s.fleet event t).drain := by
  unfold RuleRunner.NativeState.captureGap
  cases s.native.limits with
  | none => exact prior
  | some limits =>
    cases event <;> first | exact prior | exact captureFleetProvenance _ _ _ prior

private theorem setRowsProvenance (s : NativeDrain.State) (i : IssueId) (row : NativeDrain.Rows)
    (prior : LedgerProvenance s) (rowValid : RowProvenance row) : LedgerProvenance (s.setRows i row) := by
  intro j
  by_cases same : j = i
  · subst j
    simpa [NativeDrain.State.setRows] using rowValid
  · simpa [NativeDrain.State.setRows, same] using prior j

private theorem dispositionHasEffect (s : NativeDrain.State) (i : IssueId) (address : NativeDrain.Addr)
    (effect : OpaqueModeDrain.Effect) (value : OpaqueModeDrain.Disposition)
    (known : (s.rows i).effects address = some effect) (prior : LedgerProvenance s) :
    RowProvenance ((s.rows i).dispose address value) := by
  intro other absent
  obtain ⟨receipt, disposition⟩ := prior i other absent
  refine ⟨receipt, ?_⟩
  by_cases same : other = address
  · subst other
    change (s.rows i).effects address = none at absent
    rw [known] at absent
    cases absent
  · simpa [NativeDrain.Rows.dispose, put, same] using disposition

private theorem exactDispositionProvenance {s : NativeDrain.State} {i : IssueId} {address : NativeDrain.Addr}
    {effect : OpaqueModeDrain.Effect} {value : OpaqueModeDrain.Disposition}
    (known : NativeDrain.Open s i address effect) (prior : LedgerProvenance s) :
    LedgerProvenance (s.setRows i ((s.rows i).dispose address value)) :=
  setRowsProvenance _ _ _ prior (dispositionHasEffect s i address effect value known.1 prior)

private theorem transferProvenance {s : NativeDrain.State} {i : IssueId} {address : NativeDrain.Addr}
    {effect : OpaqueModeDrain.Effect} {id : Nat} {clock : Option Nat}
    (known : NativeDrain.Uncommitted s i address effect) (prior : LedgerProvenance s) :
    LedgerProvenance (s.setRows i { (s.rows i).dispose address (.transferred clock) with
      transfers := put (s.rows i).transfers address (some id) }) :=
  setRowsProvenance _ _ _ prior (dispositionHasEffect s i address effect _ known.1.1 prior)

private theorem handoverProvenance (s : NativeDrain.State) (f : TimedFleet.State) (owner : IssueId)
    (target : OpaqueModeDrain.Mode) (generation : Nat) (prior : LedgerProvenance s) :
    LedgerProvenance (s.handoverGrants f owner target generation) := by
  intro i addr absent
  have before : (s.rows i).effects addr = none := by
    cases saved : (s.rows i).effects addr with
    | none => rfl
    | some effect =>
      rw [handoverKeepsEffect saved] at absent
      cases absent
  obtain ⟨receipt, disposition⟩ := prior i addr before
  refine ⟨(congrFun (s.handoverGrantKeepsReceipts f owner i target generation) addr).trans receipt, ?_⟩
  by_cases same : i = owner
  · subst i
    have notSelected : ¬ (addr = s.oldGrantAddr f owner addr.2 ∧ s.canHandoverGrant f owner generation addr.2) := by
      intro selected
      rw [selected.1] at before
      exact selected.2.2.1 before
    simp [NativeDrain.State.handoverGrants, NativeDrain.State.setRows, notSelected, disposition]
  · simpa only [NativeDrain.State.handoverGrants, NativeDrain.State.setRows, ite_eq_right same] using disposition

private theorem drainProvenance {s t : NativeDrain.State} {f g : TimedFleet.State} {p e}
    (move : NativeDrain.Step s f p e t g) (prior : LedgerProvenance s) : LedgerProvenance t := by
  cases move <;> first
  | exact prior
  | exact queueCaptureKeepsProvenance _ _ _ _ prior
  | exact setRowsProvenance _ _ _ prior (prior _)
  | exact exactDispositionProvenance (by assumption) prior
  | expose_names; exact exactDispositionProvenance openRow.1 prior
  | exact transferProvenance (by assumption) prior
  | exact handoverProvenance _ _ _ _ _ prior

private theorem attachedProvenance (s : RuleRunner.NativeState) (f : TimedFleet.State) (i : IssueId)
    (mode : OpaqueModeDrain.State) (e : OpaqueModeDrain.Event) (prior : LedgerProvenance s.drain) :
    LedgerProvenance (s.afterAttachedMode f i mode e).drain := by
  unfold RuleRunner.NativeState.afterAttachedMode
  split
  · unfold NativeDrain.State.followAttached
    have frame : LedgerProvenance (s.drain.switchAttachedGrants f i mode e) := by
      cases e <;> try exact prior
      · exact handoverProvenance _ _ _ _ _ prior
      · cases active : mode.phase <;> simp only [NativeDrain.State.switchAttachedGrants, active]
        · exact handoverProvenance _ _ _ _ _ prior
        · exact prior
    split <;> exact frame
  · exact prior

private theorem stepProvenance {rules : Rules} {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step rules s p e t) (prior : LedgerProvenance s.native.drain) : LedgerProvenance t.native.drain := by
  cases step <;> first
  | exact prior
  | exact captureFleetProvenance _ _ _ prior
  | exact captureGapProvenance _ _ _ prior
  | exact attachedProvenance _ _ _ _ _ prior
  | exact drainProvenance (by assumption) prior
  | expose_names; cases event <;> exact prior
  | unfold RuleRunner.NativeState.recordReleaseEnd; split <;> exact prior

/-- Any native disposition or native receipt in a booted composed run has a
real queued address. A missing queue entry has neither result. -/
theorem nativeRowsHaveProvenance {rules : Rules} (r : Runner rules) (boot : Boots r) (n : Nat)
    (i : IssueId) (address : NativeDrain.Addr) (absent : ((r.state n).native.drain.rows i).effects address = none) :
    ((r.state n).native.drain.rows i).receipts address = none ∧
      ((r.state n).native.drain.rows i).dispositions address = none := by
  have good (k : Nat) : LedgerProvenance (r.state k).native.drain := by
    induction k with
    | zero =>
      have native := boot.2.2.2.2.2
      change (r.state 0).native = { limits := (r.state 0).native.limits } at native
      rw [native]
      exact fun _ _ _ => ⟨rfl, rfl⟩
    | succ k prior =>
      have valid := r.valid k
      cases tag : r.senderEvent k with
      | none =>
        rw [tag] at valid
        exact stepProvenance valid.1 prior
      | some action =>
        have same := ((r.senderMoveAt k action).mp tag).2.1
        rw [same]
        exact prior
  exact good n i address absent

#print axioms nativeRowsHaveProvenance

end Engine.V7.Contracts.Proofs.R9
