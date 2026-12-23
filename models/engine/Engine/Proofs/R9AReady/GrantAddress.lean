import Engine.Proofs.R9.GrantHandoverFrames
import Engine.Proofs.Ownership.Mode
import Engine.Proofs.R9AReady.ResultFrame

namespace Engine.V7.Contracts.Proofs.R9AReady

open Engine.V6 TimedFleet

private abbrev ExecutionReceipt (s : NativeDrain.State) (issue id : Nat) :=
  (s.rows issue).receipts (.executionGrant, id)

private theorem captureReceivesExactId {s t : TimedFleet.State} {e : TimedFleet.Event} {issue id : Nat}
    (captured : NativeDrain.captureCommit s t e issue (.executionGrant, id) = true) :
    e = .connected id ∧ t.results id = some (.running s.now) := by
  cases e <;> try cases captured
  case base a =>
    cases a <;> try cases captured
    all_goals
      rename_i event
      cases event <;> try cases captured
      all_goals cases ‹Engine.V6.Event› <;> cases captured
  case connected other =>
    change (decide (other = id ∧ t.results id = some (.running s.now)) && _) = true at captured
    have facts := of_decide_eq_true (Bool.and_eq_true_iff.mp captured).1
    exact ⟨congrArg TimedFleet.Event.connected facts.1, facts.2⟩

private def ReceiptFrame (s t : NativeDrain.State) (before after : TimedFleet.State) (issue id : Nat) : Prop :=
  ExecutionReceipt t issue id = ExecutionReceipt s issue id ∨
    after.results id = some (.running before.now)

private theorem afterFleetReceipts (s : NativeDrain.State) (before after : TimedFleet.State)
    (event : TimedFleet.Event) (issue id : Nat) : ReceiptFrame s (s.afterFleet before event after) before after issue id := by
  by_cases captures : NativeDrain.captureCommit before after event issue (.executionGrant, id) = true
  · exact Or.inr (captureReceivesExactId captures).2
  · exact Or.inl (by simp [ExecutionReceipt, NativeDrain.State.afterFleet, captures])

private theorem nativeFleetReceipts (s : RuleRunner.State) (after : TimedFleet.State)
    (event : TimedFleet.Event) (issue id : Nat) :
    ReceiptFrame s.native.drain (s.native.captureFleet s.fleet event after).drain s.fleet after issue id := by
  unfold RuleRunner.NativeState.captureFleet
  split
  · exact afterFleetReceipts _ _ _ _ _ _
  · exact Or.inl rfl

private theorem gapReceipts (s : RuleRunner.State) (after : TimedFleet.State)
    (event : GapControls.Event) (issue id : Nat) :
    ReceiptFrame s.native.drain (s.native.captureGap s.fleet event after).drain s.fleet after issue id := by
  unfold RuleRunner.NativeState.captureGap
  split
  · exact Or.inl rfl
  · cases event <;> first | exact Or.inl rfl | exact nativeFleetReceipts _ _ _ _ _

private theorem setRowsKeepsExecutionReceipt (s : NativeDrain.State) (owner issue id : Nat) (row : NativeDrain.Rows)
    (unchanged : row.receipts = (s.rows owner).receipts) :
    ExecutionReceipt (s.setRows owner row) issue id = ExecutionReceipt s issue id := by
  by_cases same : issue = owner
  · subst issue
    simp [ExecutionReceipt, NativeDrain.State.setRows, unchanged]
  · simp [ExecutionReceipt, NativeDrain.State.setRows, same]

private theorem drainReceipts {s t : NativeDrain.State} {before after : TimedFleet.State} {p event}
    (step : NativeDrain.Step s before p event t after) (issue id : Nat) : ReceiptFrame s t before after issue id := by
  cases step <;> first
  | exact Or.inl rfl
  | exact afterFleetReceipts _ _ _ _ _ _
  | exact Or.inl (setRowsKeepsExecutionReceipt _ _ _ _ _ rfl)
  | exact Or.inl (congrFun (NativeDrain.State.handoverGrantKeepsReceipts _ _ _ _ _ _) _)

private theorem attachedReceipts (s : RuleRunner.NativeState) (before after : TimedFleet.State)
    (attached issue id : Nat) (mode : OpaqueModeDrain.State) (event : OpaqueModeDrain.Event) :
    ReceiptFrame s.drain (s.afterAttachedMode before attached mode event).drain before after issue id := by
  unfold RuleRunner.NativeState.afterAttachedMode
  split
  · unfold NativeDrain.State.followAttached
    split <;> exact Or.inl (congrFun (R9.switchAttachedKeepsReceipts _ _ _ _ _ _) _)
  · exact Or.inl rfl

private theorem stepReceipts {rules : Rules} {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step rules s p e t) (issue id : Nat) : ReceiptFrame s.native.drain t.native.drain s.fleet t.fleet issue id := by
  cases step <;> first
  | exact Or.inl rfl
  | exact nativeFleetReceipts _ _ _ _ _
  | exact gapReceipts _ _ _ _ _
  | exact drainReceipts (by assumption) _ _
  | exact attachedReceipts _ _ _ _ _ _ _ _
  | expose_names; cases event <;> exact Or.inl rfl
  | unfold RuleRunner.NativeState.recordReleaseEnd; split <;> exact Or.inl rfl

/-- Only an edge that actually records the exact attempt running may change
its execution-grant receipt. Intake, crash, and boot cannot write one. -/
theorem executionReceiptChangeStartsRunning {rules : Rules} (r : Runner rules) (n issue id : Nat)
    (changed : ExecutionReceipt (r.state (n + 1)).native.drain issue id ≠
      ExecutionReceipt (r.state n).native.drain issue id) :
    (timed (r.state (n + 1))).results id = some (.running (timed (r.state n)).now) := by
  have valid := r.valid n
  cases tag : r.senderEvent n with
  | none =>
    rw [tag] at valid
    exact (stepReceipts valid.1 issue id).resolve_left changed
  | some action =>
    have same := ((r.senderMoveAt n action).mp tag).2.1
    exact (changed (congrArg (fun s : RuleRunner.State => ExecutionReceipt s.native.drain issue id) same)).elim

/-- No earlier edge committed this grant if no result has yet been recorded. -/
theorem unansweredExecutionHasNoReceipt (r : Runner Original) (boot : Boots r) (n issue id : Nat)
    (unanswered : (timed (r.state n)).results id = none) :
    ExecutionReceipt (r.state n).native.drain issue id = none := by
  induction n with
  | zero =>
    rw [show (r.state 0).native = { limits := (r.state 0).native.limits } from boot.2.2.2.2.2]
  | succ j earlier =>
    have old : (timed (r.state j)).results id = none := by
      apply Classical.byContradiction
      intro recorded
      exact resultRemainsRecorded r j id recorded (j + 1) (Nat.le_succ _) unanswered
    have same : ExecutionReceipt (r.state (j + 1)).native.drain issue id =
        ExecutionReceipt (r.state j).native.drain issue id := by
      apply Classical.byContradiction
      intro changed
      have recorded := executionReceiptChangeStartsRunning r j issue id changed
      rw [unanswered] at recorded
      cases recorded
    exact same.trans (earlier old)

theorem connectedWritesResult (r : Runner Original) {limits : Limits}
    (cfg : (r.state 0).native.limits = some limits) (n id : Nat) (ticket : StartClock)
    (pending : (timed (r.state n)).pending id ticket) (seen : Seen r n (.connected id)) :
    (timed (r.state (n + 1))).results id = some (.running (timed (r.state n)).now) :=
  (captureReceivesExactId (Ownership.readyAppliedHasCapture r n ticket.key.issue id
    ((r.configurationIsImmutable n).trans cfg) seen ⟨_, pending.2.2, rfl⟩)).2

#print axioms executionReceiptChangeStartsRunning
#print axioms unansweredExecutionHasNoReceipt
#print axioms connectedWritesResult

end Engine.V7.Contracts.Proofs.R9AReady
