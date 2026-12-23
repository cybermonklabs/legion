import Engine.Proofs.Outbox.ReceiptEpoch
import Engine.Proofs.Outbox.GrantActiveReply
import Engine.Proofs.R9A.SendOrigin

namespace Engine.V7.Contracts.Proofs.Outbox

open Engine.V6 TimedFleet

theorem sentStartHasReceipt (r : Runner Original) (boot : Boots r) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits) (n id : Nat) (ticket : StartClock)
    (sent : (timed (r.state n)).sent id = some ()) (known : (timed (r.state n)).starts id = some ticket) :
    ∃ stamp, ((r.state n).native.drain.rows ticket.key.issue).receipts (.start, id) = some stamp := by
  obtain ⟨send, earlier, stored, actual⟩ := R9A.startSendOrigin r boot n id ticket sent known
  obtain ⟨source, prior, authored⟩ := R9A.startTicketOrigin r boot send id ticket stored
  have enabled (j : Nat) : (r.state j).native.limits.isSome = true := by rw [r.configurationIsImmutable, configured]; rfl
  obtain ⟨row, _, queued⟩ := Ownership.writtenStartHasStamp r source id ticket (enabled source) authored
    (R9A.startWrittenHasLabel r source id ticket authored)
  have remains := R9.queuedEffectPersists r (source+1) ticket.key.issue (.start, id) _ queued send (Nat.succ_le_of_lt prior)
  obtain ⟨pending, wasPending, _, _⟩ := Ownership.sendWrites r send id actual.1
  have same := Option.some.inj (wasPending.1.symm.trans stored)
  subst pending
  have committed := Ownership.sendAppliedHasCapture r send ticket.key.issue id actual.1 ⟨_, wasPending.2.2, rfl⟩
  have label := Ownership.observedSendCaptured r send id actual.1
  have step := r.nativeStepAt send _ rfl (by intro _ sender; rw [sender] at label; cases label)
  have after := (step.captureEdge (enabled send) label).2.1
  have receipt : ((r.state (send+1)).native.drain.rows ticket.key.issue).receipts (.start, id) = some row.modeEpoch := by
    rw [after]
    simp [NativeDrain.State.afterFleet, committed, remains]
  exact ⟨row.modeEpoch, nativeReceiptPersists r boot limits configured (send+1) ticket.key.issue (.start, id) _ receipt n
    (Nat.succ_le_of_lt earlier)⟩

private theorem capturedStartWasSent {label : RuleRunner.Event} {id : Nat}
    (tag : label.capturedFleet = some (.send id)) : timedEvent label = some (.send id) := by
  cases label <;> first | exact tag | cases tag

/-- A native start receipt names an actual send and the exact execution
grant it created. A later drain does not create either record. -/
theorem startReceiptHasExactSend (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (limits : Limits) (configured : (r.state 0).native.limits = some limits)
    (n issue id stamp : Nat) (intent : OpaqueModeDrain.Effect)
    (recorded : ((r.state n).native.drain.rows issue).receipts (.start, id) = some stamp)
    (queued : ((r.state n).native.drain.rows issue).effects (.start, id) = some intent) :
    ∃ j < n, ∃ ticket, ticket.key.issue = issue ∧ (timed (r.state j)).pending id ticket ∧
      Seen r j (.send id) ∧ (timed (r.state (j+1))).sent id = some () ∧
      ((r.state (j+1)).native.drain.rows issue).effects (.executionGrant, id) =
        some { intent with kind := .executionGrant } ∧ stamp = intent.epoch := by
  obtain ⟨j, earlier, event, effect, tag, taken, row, epoch⟩ :=
    nativeReceiptHasCapture r boot limits configured n issue (.start, id) stamp recorded
  have persistent := R9.queuedEffectPersists r j issue (.start, id) effect row n (Nat.le_of_lt earlier)
  have same := Option.some.inj (persistent.symm.trans queued)
  subst effect
  cases event <;> try contradiction
  case base =>
    cases ‹Fleet.Action› <;> simp [NativeDrain.captureCommit] at taken
    all_goals first | contradiction | (split at taken <;> contradiction)
  case send actual =>
    have guard : (decide (actual = id ∧ (timed (r.state (j+1))).sent id = some ()) &&
      (((world (r.state j)).daemon.attempts id).any fun a =>
        decide (a.key.issue = issue ∧ (world (r.state (j+1))).daemon.runtimeOutbox id = some a.key))) = true := taken
    obtain ⟨identity, consumed⟩ := Bool.and_eq_true_iff.mp guard
    have actualId : actual = id := (of_decide_eq_true identity).1
    subst actual
    have seen : Seen r j (.send id) := capturedStartWasSent tag
    obtain ⟨ticket, pending, sent, _⟩ := Ownership.sendWrites r j id seen
    rw [pending.2.2] at consumed
    have scope : ticket.key.issue = issue := (of_decide_eq_true consumed).1
    have shape := (nativeQueueEpochBound r boot limits configured j issue (.start, id) intent row).1.address
    have cfg : (r.state j).native.limits.isSome = true := by rw [r.configurationIsImmutable, configured]; rfl
    have grant := (Ownership.sendConsumesStartStamp r input j issue id intent
      (congrArg Prod.fst shape) (congrArg Prod.snd shape) cfg seen ⟨_, pending.2.2, scope⟩ row).2
    exact ⟨j, earlier, ticket, scope, pending, seen, sent, grant, epoch.symm⟩

#print axioms startReceiptHasExactSend

private def AuthWrite (s t : RuleRunner.State) (e : RuleRunner.Event) (i id : Nat) : Prop :=
  (t.native.drain.rows i).startCancellation id = (s.native.drain.rows i).startCancellation id ∨
    e = .drain (.authorizeStartCancellation i id) ∧
      (s.native.drain.rows i).startCancellation id = none ∧
      (t.native.drain.rows i).startCancellation id = some (s.native.drain.ledger s.fleet i).epoch

private theorem fleetAuthFrame (s : RuleRunner.NativeState) (f t : TimedFleet.State) (event : TimedFleet.Event) (i : Nat) :
    ((s.captureFleet f event t).drain.rows i).startCancellation = (s.drain.rows i).startCancellation := by
  unfold RuleRunner.NativeState.captureFleet
  split <;> rfl

private theorem gapAuthFrame (s : RuleRunner.NativeState) (f t : TimedFleet.State) (event : GapControls.Event) (i : Nat) :
    ((s.captureGap f event t).drain.rows i).startCancellation = (s.drain.rows i).startCancellation := by
  cases cfg : s.limits with
  | none => simp only [RuleRunner.NativeState.captureGap, cfg]
  | some _ =>
    cases event <;> simp only [RuleRunner.NativeState.captureGap, cfg]
    all_goals first | rfl | exact fleetAuthFrame _ _ _ _ _

private theorem handoverAuthFrame (s : NativeDrain.State) (f : TimedFleet.State) (owner i : Nat)
    (target : OpaqueModeDrain.Mode) (epoch : Nat) :
    ((s.handoverGrants f owner target epoch).rows i).startCancellation = (s.rows i).startCancellation := by
  by_cases same : i = owner <;> simp [NativeDrain.State.handoverGrants, NativeDrain.State.setRows, same]

private theorem attachedAuthFrame (s : RuleRunner.NativeState) (f : TimedFleet.State) (owner i : Nat)
    (mode : OpaqueModeDrain.State) (event : OpaqueModeDrain.Event) :
    ((s.afterAttachedMode f owner mode event).drain.rows i).startCancellation = (s.drain.rows i).startCancellation := by
  unfold RuleRunner.NativeState.afterAttachedMode
  split
  · unfold NativeDrain.State.followAttached
    have frame : ((s.drain.switchAttachedGrants f owner mode event).rows i).startCancellation = (s.drain.rows i).startCancellation := by
      cases event <;> try rfl
      case finishSwitch => exact handoverAuthFrame _ _ _ _ _ _
      case abortSwitch => unfold NativeDrain.State.switchAttachedGrants; cases mode.phase <;> first | rfl | exact handoverAuthFrame _ _ _ _ _ _
    split <;> exact frame
  · rfl

private theorem nativeAuthFrame {s t : RuleRunner.State} {p event} (step : RuleRunner.Step Original s p (.drain event) t)
    (i id : Nat) : AuthWrite s t (.drain event) i id := by
  cases step
  cases ‹NativeDrain.Step _ _ _ _ _ _› <;> try exact Or.inl rfl
  case authorizeStartCancellation =>
    expose_names
    by_cases issue : i = i_1
    · subst i
      by_cases attempt : id = id_1
      · subst id
        exact Or.inr ⟨rfl, fresh, by simp [NativeDrain.State.setRows, put]⟩
      · exact Or.inl (by simp [NativeDrain.State.setRows, put, attempt])
    · exact Or.inl (by simp [NativeDrain.State.setRows, issue])
  all_goals apply Or.inl
  all_goals first
    | exact congrFun (handoverAuthFrame _ _ _ _ _ _) _
    | simp only [NativeDrain.State.setRows, NativeDrain.Rows.dispose]; split <;> first | rfl | (subst i; rfl)

private theorem stepAuthFrame {s t : RuleRunner.State} {p e} (step : RuleRunner.Step Original s p e t)
    (i id : Nat) : AuthWrite s t e i id := by
  have actual := step
  cases step <;> try exact Or.inl rfl
  case mode => exact Or.inl (congrFun (attachedAuthFrame _ _ _ _ _ _) id)
  case gap => exact Or.inl (congrFun (gapAuthFrame _ _ _ _ _) id)
  case drain => exact nativeAuthFrame actual i id
  case ingress => cases ‹RuleRunner.Ingress› <;> exact Or.inl rfl
  case releaseEndInput => unfold RuleRunner.NativeState.recordReleaseEnd; split <;> exact Or.inl rfl
  all_goals exact Or.inl (congrFun (fleetAuthFrame _ _ _ _ _) id)

theorem cancellationAuthorizationChange (r : Runner Original) (n i id : Nat) :
    AuthWrite (r.state n) (r.state (n+1)) (r.event n) i id := by
  cases sender : r.senderEvent n with
  | some a => rw [((r.senderMoveAt n a).mp sender).2.1]; exact Or.inl rfl
  | none =>
    have valid := r.valid n
    rw [sender] at valid
    exact stepAuthFrame (by simpa only [Runner.policy, ite_self] using valid.1) i id

theorem cancellationAuthorizationPersists (r : Runner Original) (n i id ep : Nat)
    (saved : ((r.state n).native.drain.rows i).startCancellation id = some ep) :
    ∀ m ≥ n, ((r.state m).native.drain.rows i).startCancellation id = some ep := by
  intro m later
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction k with
  | zero => exact saved
  | succ k ih =>
    rcases cancellationAuthorizationChange r (n+k) i id with same | ⟨_, blank, _⟩
    · exact same.trans ih
    · rw [blank] at ih
      cases ih

theorem cancellationAuthorizationOrigin (r : Runner Original) (boot : Boots r) (n i id ep : Nat) :
    ((r.state n).native.drain.rows i).startCancellation id = some ep →
    ∃ j < n, r.event j = .drain (.authorizeStartCancellation i id) ∧
      ((r.state j).native.drain.ledger (timed (r.state j)) i).epoch = ep := by
  induction n with
  | zero =>
    obtain ⟨_, _, _, _, _, blank⟩ := boot
    intro impossible
    rw [blank] at impossible
    cases impossible
  | succ n ih =>
    intro saved
    rcases cancellationAuthorizationChange r n i id with same | ⟨event, _, stored⟩
    · obtain ⟨j, earlier, label, stamp⟩ := ih (same.symm.trans saved)
      exact ⟨j, by omega, label, stamp⟩
    · exact ⟨n, Nat.lt_succ_self _, event, Option.some.inj (stored.symm.trans saved)⟩

#print axioms sentStartHasReceipt
#print axioms cancellationAuthorizationChange
#print axioms cancellationAuthorizationPersists
#print axioms cancellationAuthorizationOrigin

end Engine.V7.Contracts.Proofs.Outbox
