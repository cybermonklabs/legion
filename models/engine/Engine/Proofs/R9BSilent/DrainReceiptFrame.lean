import Engine.Proofs.Outbox.DrainPhase

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

private theorem drainHasControl {s : NativeDrain.State} {f : TimedFleet.State} {i old target}
    (phase : (s.ledger f i).phase = .draining old target) : s.control i ≠ none := by
  intro absent
  unfold NativeDrain.State.ledger at phase
  rw [absent] at phase
  cases seen : (NativeDrain.world f).dispatch.issues i <;> simp [seen] at phase

private theorem capturedReceiptsDoNotGrow {s t : RuleRunner.State} {p event label issue old target limits}
    (step : RuleRunner.Step Original s p event t) (capture : event.capturedFleet = some label)
    (configured : s.native.limits = some limits)
    (phase : (s.native.drain.ledger s.fleet issue).phase = .draining old target) :
    (t.native.drain.rows issue).receipts = (s.native.drain.rows issue).receipts := by
  obtain ⟨guards, wrote, _⟩ := step.captureEdge (by rw [configured]; rfl) capture
  rw [wrote]
  funext address
  cases saved : NativeDrain.captureCommit s.fleet t.fleet label issue address with
  | false => simp [NativeDrain.State.afterFleet, saved]
  | true =>
    obtain ⟨existing, absent⟩ := guards.2.2 issue address saved
    cases found : (s.native.drain.rows issue).effects address with
    | none => exact (drainHasControl phase (absent found)).elim
    | some effect =>
      obtain ⟨row, _, enabled, _⟩ := existing effect found
      rcases enabled with active | ⟨mutant, _⟩
      · cases phase.symm.trans active.2.1
      · cases mutant

private theorem lowerDrainKeepsReceipts {s t : NativeDrain.State} {f g : TimedFleet.State} {p event owner}
    (move : NativeDrain.Step s f p event t g) (scope : event.cutoverIssue = some owner) (query : Nat) :
    (t.rows query).receipts = (s.rows query).receipts := by
  cases move <;> try rfl
  case fleet => cases scope
  case finishSwitch | abortSwitch => exact NativeDrain.State.handoverGrantKeepsReceipts _ _ _ _ _ _
  all_goals
    simp only [NativeDrain.State.setRows, NativeDrain.Rows.dispose]
    split <;> first | rfl | (subst query; rfl)

private theorem attachedKeepsReceipts (s : RuleRunner.NativeState) (f : TimedFleet.State)
    (owner query : Nat) (next : OpaqueModeDrain.State) (event : OpaqueModeDrain.Event) :
    ((s.afterAttachedMode f owner next event).drain.rows query).receipts = (s.drain.rows query).receipts := by
  unfold RuleRunner.NativeState.afterAttachedMode
  split
  · unfold NativeDrain.State.followAttached
    have stable : ((s.drain.switchAttachedGrants f owner next event).rows query).receipts = (s.drain.rows query).receipts := by
      cases event <;> try rfl
      case finishSwitch => exact NativeDrain.State.handoverGrantKeepsReceipts _ _ _ _ _ _
      case abortSwitch =>
        unfold NativeDrain.State.switchAttachedGrants
        cases next.phase <;> first | rfl | exact NativeDrain.State.handoverGrantKeepsReceipts _ _ _ _ _ _
    split <;> exact stable
  · rfl

private theorem nonCaptureKeepsReceipts {s t : RuleRunner.State} {p event query}
    (move : RuleRunner.Step Original s p event t) (uncaptured : event.capturedFleet = none) :
    (t.native.drain.rows query).receipts = (s.native.drain.rows query).receipts := by
  cases move <;> try rfl
  case fleet | admission | parent | acceptReady | recoverReady | eligibility => cases uncaptured
  case mode => exact attachedKeepsReceipts _ _ _ _ _ _
  case drain => exact lowerDrainKeepsReceipts (by assumption) (by assumption) _
  case gap =>
    cases ‹GapControls.Event› <;> try solve | cases uncaptured
    all_goals unfold RuleRunner.NativeState.captureGap RuleRunner.NativeState.afterFleet; split <;> rfl
  case ingress => cases ‹RuleRunner.Ingress› <;> rfl
  case releaseEndInput => unfold RuleRunner.NativeState.recordReleaseEnd; split <;> rfl

/-- An effect completed later in an unchanged drain can use only a receipt
that was already present at the start of the interval, including a stop cut. -/
theorem drainReceiptsStayFrozen (r : Runner Original) (limits : Limits)
    (configured : ∀ n, (r.state n).native.limits = some limits) (start finish issue : Nat)
    (old target : OpaqueModeDrain.Mode) (later : start ≤ finish)
    (phase : ∀ n, start ≤ n → n < finish → IssueDrainPhase (r.state n) issue old target) :
    ((r.state finish).native.drain.rows issue).receipts = ((r.state start).native.drain.rows issue).receipts := by
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction k with
  | zero => rfl
  | succ k prior =>
    have keeps := prior (fun j fromStart before => phase j fromStart (by omega))
    change ((r.state (start+k+1)).native.drain.rows issue).receipts = _
    cases sender : r.senderEvent (start+k) with
    | some action => rwa [((r.senderMoveAt (start+k) action).mp sender).2.1]
    | none =>
      have valid := r.valid (start+k)
      rw [sender] at valid
      have move : RuleRunner.Step Original (r.state (start+k)) (r.owner (start+k)) (r.event (start+k))
          (r.state (start+k+1)) := by simpa only [Runner.policy, ite_self] using valid.1
      cases captured : (r.event (start+k)).capturedFleet with
      | none => exact (nonCaptureKeepsReceipts move captured).trans keeps
      | some label => exact (capturedReceiptsDoNotGrow move captured (configured _) (phase _ (by omega) (by omega))).trans keeps

#print axioms drainReceiptsStayFrozen

end Engine.V7.Contracts.Proofs.R9BSilent
