import Engine.Proofs.R9.Terminal
import Engine.Proofs.R9.NativeStampFrame
import Engine.Proofs.R9.TerminalOriginFrame
import Engine.Proofs.R9.NativeRowProvenance

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

def requestEpoch : TerminalRequest → Nat
  | .close _ _ epoch _ | .stop _ _ epoch _ => epoch

private theorem submittableHasCurrentIssue {w : World} {req : TerminalRequest}
    (authorized : req.submittable w) :
    ∃ x, w.dispatch.issues req.key.issue = some x ∧ x.modeEpoch = requestEpoch req := by
  cases req with
  | close key actor mode attempt =>
    obtain ⟨x, found, _, _, epoch, _⟩ := authorized
    exact ⟨x, found, epoch.symm⟩
  | stop key actor mode attempt =>
    obtain ⟨x, found, _, _, epoch, _⟩ := authorized
    exact ⟨x, found, epoch.symm⟩

private abbrev submitEvent (id : Nat) : TimedFleet.Event := .base (.terminal (.submit id))

private theorem exactQueue {s : NativeDrain.State} {f t : TimedFleet.State} {id : Nat}
    {req : TerminalRequest} {x : Issue}
    (fresh : f.fleet.finalRequests id = none) (written : t.fleet.finalRequests id = some req)
    (found : (NativeDuties.world f).dispatch.issues req.key.issue = some x) :
    NativeDrain.captureQueue s f t (submitEvent id) req.key.issue (.terminalRequest, id) =
      some ⟨id, .terminalRequest, NativeDrain.issueMode x, requestEpoch req⟩ := by
  cases req <;> rename_i key actor mode attempt <;>
    change NativeDrain.captureQueue s f t (submitEvent id) key.issue (.terminalRequest, id) = _
  all_goals
    unfold NativeDrain.captureQueue
    change (if decide (id = id ∧ f.fleet.finalRequests id = none) &&
        (t.fleet.finalRequests id).any (fun r => decide (r.key.issue = key.issue)) then
      ((NativeDuties.world f).dispatch.issues key.issue).map (fun y =>
        (⟨id, .terminalRequest, NativeDrain.issueMode y,
          ((t.fleet.finalRequests id).map requestEpoch).getD y.modeEpoch⟩ : OpaqueModeDrain.Effect)) else none) = _
    have atIssue : (NativeDuties.world f).dispatch.issues key.issue = some x := found
    rw [written, atIssue]
    simp [fresh, requestEpoch, TerminalRequest.key]

/-- An actual configured submission stamps the exact extant issue, payload and
mode epoch before it can be handled. Incomplete close evidence is irrelevant
at this authoring edge. -/
theorem terminalStampOnSubmission (r : Runner Original) (n id : Nat)
    (configured : (r.state n).native.limits.isSome = true) (selected : Seen r n (submitEvent id)) :
    ∃ req x effect, (fleet (r.state n)).finalRequests id = none ∧
      (fleet (r.state (n + 1))).finalRequests id = some req ∧ req.submittable (world (r.state n)) ∧
      (world (r.state n)).dispatch.issues req.key.issue = some x ∧
      effect = ⟨id, .terminalRequest, NativeDrain.issueMode x, requestEpoch req⟩ ∧
      ((r.state n).native.drain.rows req.key.issue).effects (.terminalRequest, id) = none ∧
      ((r.state (n + 1)).native.drain.rows req.key.issue).effects (.terminalRequest, id) = some effect ∧
      ((r.state n).native.drain.ledger (timed (r.state n)) req.key.issue).activeAt x effect := by
  obtain ⟨req, fresh, auth, written⟩ := terminalSubmissionOrigin r n id selected
  obtain ⟨x, found, epoch⟩ := submittableHasCurrentIssue auth
  let effect : OpaqueModeDrain.Effect := ⟨id, .terminalRequest, NativeDrain.issueMode x, requestEpoch req⟩
  have tagged : (r.event n).capturedFleet = some (submitEvent id) :=
    (terminalLabel selected).elim (fun h => by rw [h]; rfl) (fun h => by rw [h]; rfl)
  have move := r.nativeStepAt n (r.event n) rfl (by
    intro action bad
    rw [bad] at tagged
    cases tagged)
  obtain ⟨gate, capture, _⟩ := move.captureEdge configured tagged
  have queued : NativeDrain.captureQueue (r.state n).native.drain (timed (r.state n))
      (timed (r.state (n + 1))) (submitEvent id) req.key.issue (.terminalRequest, id) = some effect :=
    exactQueue fresh written found
  obtain ⟨_, noEffect, y, stored, authorized⟩ := gate.2.1 _ _ _ queued
  have exactIssue := Option.some.inj (stored.symm.trans found)
  subst y
  have active : ((r.state n).native.drain.ledger (timed (r.state n)) req.key.issue).activeAt x effect := by
    by_cases checked : (r.policy n).mode = .uncheckedEpoch
    · rw [ite_eq_left checked] at authorized
      rcases authorized with actual | ⟨intent, bad, _⟩
      · exact actual
      · cases (congrArg Prod.fst bad)
    · rwa [ite_eq_right checked] at authorized
  refine ⟨req, x, effect, fresh, written, auth, found, rfl, noEffect, ?_, active⟩
  rw [capture]
  change (NativeDrain.captureQueue (r.state n).native.drain (timed (r.state n))
        (timed (r.state (n + 1))) (submitEvent id) req.key.issue (.terminalRequest, id)).orElse _ = _
  rw [queued]
  rfl

private theorem terminalReceiptHasCommit {f t : TimedFleet.State} {e i id}
    (captured : NativeDrain.captureCommit f t e i (.terminalRequest, id) = true) :
    t.fleet.finalReplies id = some .committed := by
  cases e <;> try contradiction
  case base a =>
    cases a <;> try contradiction
    case terminal e =>
      cases e <;> try contradiction
      case answer answered =>
        have exactFacts : (answered = id ∧ f.fleet.finalReplies id = none ∧
            t.fleet.finalReplies id = some .committed) ∧
            (f.fleet.finalRequests id).any (fun req => decide (req.key.issue = i)) = true := by
          simpa [NativeDrain.captureCommit] using captured
        exact exactFacts.1.2.2
    all_goals
      rename_i event
      cases event <;> try cases captured
      all_goals cases ‹Engine.V6.Event› <;> cases captured

private def ReceiptFrame (s t : NativeDrain.State) (f : TimedFleet.State) (i id : Nat) : Prop :=
  (t.rows i).receipts (.terminalRequest, id) = (s.rows i).receipts (.terminalRequest, id) ∨
    f.fleet.finalReplies id = some .committed

private theorem capturedReceiptFrame (s : NativeDrain.State) (f t : TimedFleet.State) (e : TimedFleet.Event)
    (i id : Nat) : ReceiptFrame s (s.afterFleet f e t) t i id := by
  by_cases captured : NativeDrain.captureCommit f t e i (.terminalRequest, id) = true
  · exact Or.inr (terminalReceiptHasCommit captured)
  · exact Or.inl (by simp [NativeDrain.State.afterFleet, captured])

private theorem capturedFleetReceiptFrame (s : RuleRunner.State) (f : TimedFleet.State) (e : TimedFleet.Event)
    (i id : Nat) : ReceiptFrame s.native.drain (s.native.captureFleet s.fleet e f).drain f i id := by
  unfold RuleRunner.NativeState.captureFleet
  split
  · exact capturedReceiptFrame _ _ _ _ _ _
  · exact Or.inl rfl

private theorem gapReceiptFrame (s : RuleRunner.State) (f : TimedFleet.State) (e : GapControls.Event)
    (i id : Nat) : ReceiptFrame s.native.drain (s.native.captureGap s.fleet e f).drain f i id := by
  unfold RuleRunner.NativeState.captureGap
  cases s.native.limits with
  | none => exact Or.inl rfl
  | some limits =>
    cases e <;> first | exact Or.inl rfl | exact capturedFleetReceiptFrame _ _ _ _ _

private theorem setRowsKeepsReceipt (s : NativeDrain.State) (owner i id : Nat) (row : NativeDrain.Rows)
    (unchanged : row.receipts = (s.rows owner).receipts) :
    ((s.setRows owner row).rows i).receipts (.terminalRequest, id) =
      (s.rows i).receipts (.terminalRequest, id) := by
  by_cases same : i = owner
  · subst i
    simp [NativeDrain.State.setRows, unchanged]
  · simp [NativeDrain.State.setRows, same]

private theorem cutoverReceiptFrame {s t : NativeDrain.State} {f after : TimedFleet.State}
    {p event} (move : NativeDrain.Step s f p event t after) (i id : Nat) : ReceiptFrame s t after i id := by
  cases move <;> first
  | exact Or.inl rfl
  | exact capturedReceiptFrame _ _ _ _ _ _
  | exact Or.inl (setRowsKeepsReceipt _ _ _ _ _ rfl)
  | exact Or.inl (congrFun (NativeDrain.State.handoverGrantKeepsReceipts _ _ _ _ _ _) _)

private theorem attachedReceiptFrame (s : RuleRunner.NativeState) (before f : TimedFleet.State)
    (issue i id : Nat) (mode : OpaqueModeDrain.State) (event : OpaqueModeDrain.Event) :
    ReceiptFrame s.drain (s.afterAttachedMode before issue mode event).drain f i id := by
  unfold RuleRunner.NativeState.afterAttachedMode
  split
  · unfold NativeDrain.State.followAttached
    split <;> exact Or.inl (congrFun (switchAttachedKeepsReceipts _ _ _ _ _ _) _)
  · exact Or.inl rfl

private theorem stepReceiptFrame {rules : Rules} {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step rules s p e t) (i id : Nat) : ReceiptFrame s.native.drain t.native.drain t.fleet i id := by
  cases step <;> first
  | exact Or.inl rfl
  | exact capturedFleetReceiptFrame _ _ _ _ _
  | exact gapReceiptFrame _ _ _ _ _
  | exact cutoverReceiptFrame (by assumption) _ _
  | exact attachedReceiptFrame _ _ _ _ _ _ _ _
  | expose_names; cases event <;> exact Or.inl rfl
  | unfold RuleRunner.NativeState.recordReleaseEnd; split <;> exact Or.inl rfl

/-- In the composed runner an unrelated transition cannot manufacture a
terminal receipt, even when a decision or ask has the same numeric ID. -/
theorem terminalReceiptChangeCommits {rules : Rules} (r : Runner rules) (n i id : Nat)
    (changed : ((r.state (n + 1)).native.drain.rows i).receipts (.terminalRequest, id) ≠
      ((r.state n).native.drain.rows i).receipts (.terminalRequest, id)) :
    (fleet (r.state (n + 1))).finalReplies id = some .committed := by
  have valid := r.valid n
  cases tag : r.senderEvent n with
  | none =>
    rw [tag] at valid
    exact (stepReceiptFrame valid.1 i id).resolve_left changed
  | some action =>
    have same := ((r.senderMoveAt n action).mp tag).2.1
    exact (changed (congrArg (fun s : RuleRunner.State => (s.native.drain.rows i).receipts (.terminalRequest, id))
      same)).elim

theorem pendingTerminalHasNoNativeReceipt (r : Runner Original) (boot : Boots r)
    (configured : ∀ m, (r.state m).native.limits.isSome = true)
    (n id : Nat) (req : TerminalRequest) (sent : (fleet (r.state n)).finalRequests id = some req)
    (pending : (fleet (r.state n)).finalReplies id = none) :
    ((r.state n).native.drain.rows req.key.issue).receipts (.terminalRequest, id) = none := by
  obtain ⟨author, earlier, selected, written⟩ := terminalRequestHasActualOrigin r boot n id req sent
  obtain ⟨payload, _, _, _, actual, _, _, _, notQueued, _, _⟩ :=
    terminalStampOnSubmission r author id (configured author) selected
  have same := Option.some.inj (actual.symm.trans written)
  subst payload
  have before : ((r.state author).native.drain.rows req.key.issue).receipts (.terminalRequest, id) = none :=
    (nativeRowsHaveProvenance r boot author _ _ notQueued).1
  have waiting := pendingTerminalWasPending r (author + 1) n id req written pending
  have stable (m : Nat) (placed : author + 1 ≤ m + 1) (byNow : m + 1 ≤ n) :
      ((r.state (m + 1)).native.drain.rows req.key.issue).receipts (.terminalRequest, id) =
        ((r.state m).native.drain.rows req.key.issue).receipts (.terminalRequest, id) := by
    apply Classical.byContradiction
    intro changed
    have answered := terminalReceiptChangeCommits r m req.key.issue id changed
    rw [waiting (m + 1) placed byNow] at answered
    cases answered
  have preserves (k : Nat) (byNow : author + 1 + k ≤ n) :
      ((r.state (author + 1 + k)).native.drain.rows req.key.issue).receipts (.terminalRequest, id) = none := by
    induction k with
    | zero => exact (stable author (Nat.le_refl _) byNow).trans before
    | succ k earlier =>
      exact (stable (author + 1 + k) (by omega) byNow).trans (earlier (by omega))
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (Nat.succ_le_of_lt earlier)
  exact preserves k (Nat.le_refl _)

#print axioms pendingTerminalHasNoNativeReceipt
#print axioms terminalReceiptChangeCommits
#print axioms terminalStampOnSubmission

end Engine.V7.Contracts.Proofs.R9
