import Engine.Proofs.Outbox.StartAuthorizationWindow
import Engine.Proofs.Outbox.OrdinaryDrainProgress
import Engine.Proofs.Outbox.SentDrainCompletion

namespace Engine.V7.Contracts.Proofs.Outbox

open Engine.V6 TimedFleet

private def DrainOffered (r : Runner Original) (n : Nat) (part : Part)
    (select : RuleRunner.State → RuleRunner.Event → Prop) : Prop :=
  ∃ e t, select (r.state n) e ∧ RuleRunner.Step (r.policy n) (r.state n) part e t ∧
    RuleRunner.NativeUrgency.permits (r.policy n) (r.state n) e

private theorem somedayNoOffer (r : Runner Original) (part : Part) (select : RuleRunner.State → RuleRunner.Event → Prop)
    (service : ServicesAt r part select) (n : Nat)
    (never : ∀ m ≥ n, r.owner m = part → ¬ select (r.state m) (r.event m)) :
    ∃ k ≥ n, ∀ m ≥ k, ¬ DrainOffered r m part select := by
  apply Classical.byContradiction
  intro cannotStop
  have recurs (k : Nat) (later : n ≤ k) : ∃ m ≥ k, DrainOffered r m part select := by
    apply Classical.byContradiction
    intro empty
    exact cannotStop ⟨k, later, fun m after offered => empty ⟨m, after, offered⟩⟩
  obtain ⟨m, later, owner, chose⟩ := service n recurs
  exact never m later owner chose

private theorem quietUrgent (s : RuleRunner.State) (quiet : s.native.pendingInput = none) (e : RuleRunner.Event) :
    RuleRunner.NativeUrgency.permits Original s e := Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, quiet]))

private theorem offerAuthorize (r : Runner Original) (n i id : Nat) (ticket : StartClock) (source : OpaqueModeDrain.Effect)
    (live : NativeDrain.InDrain (r.state n).native.drain (timed (r.state n)) i)
    (opened : NativeDrain.Uncommitted (r.state n).native.drain i (.start, id) source)
    (pending : (timed (r.state n)).pending id ticket) (scope : ticket.key.issue = i)
    (unsent : (timed (r.state n)).sent id = none)
    (fresh : ((r.state n).native.drain.rows i).startCancellation id = none)
    (quiet : (r.state n).native.pendingInput = none) (keeps : (r.state n).keepsMode (r.state n).fleet) :
    DrainOffered r n .dispatch (fun _ e => e = .drain (.authorizeStartCancellation i id)) := by
  have exactPolicy : r.policy n = Original := by simp [Runner.policy]
  unfold DrainOffered
  rw [exactPolicy]
  refine ⟨_, _, rfl, .drain _ rfl (.authorizeStartCancellation _ _ i id source ticket live opened pending scope unsent fresh)
    keeps (Or.inr (Or.inl rfl)), quietUrgent _ quiet _⟩

private theorem offerCancel (r : Runner Original) (n i id : Nat) (ticket : StartClock) (source : OpaqueModeDrain.Effect)
    (live : NativeDrain.InDrain (r.state n).native.drain (timed (r.state n)) i)
    (opened : NativeDrain.Uncommitted (r.state n).native.drain i (.start, id) source)
    (pending : (timed (r.state n)).pending id ticket) (scope : ticket.key.issue = i)
    (unsent : (timed (r.state n)).sent id = none)
    (authorized : ((r.state n).native.drain.rows i).startCancellation id = some ((r.state n).native.drain.ledger (timed (r.state n)) i).epoch)
    (quiet : (r.state n).native.pendingInput = none) (keeps : (r.state n).keepsMode (r.state n).fleet) :
    DrainOffered r n .daemon (fun _ e => e = .drain (.cancelStart i id)) := by
  have exactPolicy : r.policy n = Original := by simp [Runner.policy]
  unfold DrainOffered
  rw [exactPolicy]
  have retirementKeeps : (r.state n).keepsMode (NativeDrain.retireStart (timed (r.state n)) id ticket) := keeps
  exact ⟨_, _, rfl, .drain _ rfl (.cancelStart _ _ i id source ticket live opened authorized pending scope unsent)
    retirementKeeps (Or.inr (Or.inl rfl)), quietUrgent _ quiet _⟩

private theorem pendingUnsentUnlessOrdinaryOffered (r : Runner Original) (boot : Boots r) (limits : Limits)
    (config : (r.state 0).native.limits = some limits) (n i epoch id : Nat) (effect : OpaqueModeDrain.Effect)
    (live : NativeDrain.InDrain (r.state n).native.drain (timed (r.state n)) i)
    (generation : ((r.state n).native.drain.ledger (timed (r.state n)) i).epoch = epoch)
    (opened : NativeDrain.Open (r.state n).native.drain i (.start, id) effect)
    (noReceipt : ((r.state n).native.drain.rows i).receipts (.start, id) = none)
    (quiet : (r.state n).native.pendingInput = none) (keeps : (r.state n).keepsMode (r.state n).fleet)
    (absent : ¬ DrainOffered r n .dispatch (NativeDispositionSelects i epoch (.start, id) effect)) :
    NativeDrain.Uncommitted (r.state n).native.drain i (.start, id) effect ∧
      ∃ ticket, (timed (r.state n)).pending id ticket ∧ ticket.key.issue = i ∧ (timed (r.state n)).sent id = none := by
  have exactPolicy : r.policy n = Original := by simp [Runner.policy]
  refine ⟨⟨opened, noReceipt⟩, ?_⟩
  by_cases hasPending : ∃ ticket, (timed (r.state n)).pending id ticket ∧ ticket.key.issue = i
  · obtain ⟨ticket, pending, scope⟩ := hasPending
    refine ⟨ticket, pending, scope, ?_⟩
    cases sent : (timed (r.state n)).sent id with
    | none => rfl
    | some value =>
      cases value
      obtain ⟨stamp, saved⟩ := sentStartHasReceipt r boot limits config n id ticket sent pending.1
      rw [scope, noReceipt] at saved
      cases saved
  · obtain ⟨next, move, urgency, select, _⟩ := R9.drainCancellationEnabled (r.state n) i epoch (.start, id) effect live
      ⟨opened, noReceipt⟩ (fun _ ticket pending scope => hasPending ⟨ticket, pending, scope⟩)
      (by intro _ impossible; cases impossible) generation quiet keeps
    exact (absent ⟨_, next, select, exactPolicy.symm ▸ move, exactPolicy.symm ▸ urgency⟩).elim

/-- An old start that has a receipt completes. Without a receipt, a start
with no live ticket can cancel immediately; a live ticket takes the exact
Dispatch authorization and daemon cancellation edges. -/
theorem permanentDrainSettlesStart (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (dispatch : DispatchService r) (daemon : DaemonService r)
    (limits : Limits) (configured : ∀ n, (r.state n).native.limits = some limits) (res : Admission.Reservation)
    {grantId fence epoch : Nat} {old target : OpaqueModeDrain.Mode}
    (drain : PermanentGrantDrain r res grantId fence epoch old target)
    (keeps : ∀ m ≥ fence+1, (r.state m).keepsMode (r.state m).fleet) (id : Nat) (effect : OpaqueModeDrain.Effect)
    (saved : ((r.state fence).native.drain.rows res.key.issue).effects (.start, id) = some effect) :
    ∃ n ≥ fence+1, ∀ m ≥ n, ∃ d, ((r.state m).native.drain.rows res.key.issue).dispositions (.start, id) = some d := by
  let i := res.key.issue
  let begin := fence+1
  have dispatchAll := dispatch
  obtain ⟨_, _, _, _, _, _, _, _, _, authorize, _, dispose⟩ := dispatch
  have daemonAll := daemon
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, cancel, _⟩ := daemon
  by_cases done : ∃ n ≥ begin, ∃ d, ((r.state n).native.drain.rows i).dispositions (.start, id) = some d
  · obtain ⟨n, later, d, stored⟩ := done
    exact ⟨n, later, fun m after => ⟨d, nativeDispositionPersists r n i (.start, id) d stored m after⟩⟩
  · have undisposed (n : Nat) (later : begin ≤ n) : ((r.state n).native.drain.rows i).dispositions (.start, id) = none := by
      cases e : ((r.state n).native.drain.rows i).dispositions (.start, id) with
      | none => rfl
      | some d => exact (done ⟨n, later, d, e⟩).elim
    obtain ⟨ordinaryCut, ordinaryAfter, noOrdinary⟩ := somedayNoOffer r .dispatch _ (dispose.1.1 i epoch (.start, id) effect) begin (by
      intro m later _ selected
      obtain ⟨d, found⟩ := selectedDispositionWritten r m i epoch (.start, id) effect selected
      exact done ⟨m+1, Nat.le_succ_of_le later, d, found⟩)
    have cancelService : ServicesAt r .daemon (fun _ e => e = .drain (.cancelStart i id)) := cancel i id
    obtain ⟨cancelCut, cancelAfter, noCancel⟩ := somedayNoOffer r .daemon _ cancelService begin (by
      intro m later _ chose
      have step := (r.nativeStepAt m _ chose (by intro _ bad; cases bad)).drainEffect
      exact done ⟨m+1, Nat.le_succ_of_le later, .cancelled, step.cancelledStartExactly.2.2.2.2.2.2⟩)
    obtain ⟨row, _, visible, crossed, _⟩ := drain.stampAtFence
    obtain ⟨stamped, other, found, bound⟩ := nativeQueueEpochBound r boot limits (configured 0) fence i (.start, id) effect saved
    have same := Option.some.inj (found.symm.trans visible)
    subst other
    have stale : effect.epoch < epoch := by omega
    have noReceipt (n : Nat) (later : begin ≤ n) :
        ((r.state n).native.drain.rows i).receipts (.start, id) = none := by
      cases receipt : ((r.state n).native.drain.rows i).receipts (.start, id) with
      | none => rfl
      | some stamp =>
        have queued := (congrFun (permanentDrainHasFrozenQueue r limits configured res drain n later) (.start, id)).trans saved
        have exactId : effect.id = id := congrArg Prod.snd stamped.address
        have nonpending : ∃ m ≥ n, ∃ a, (world (r.state m)).daemon.attempts effect.id = some a ∧ a.phase ≠ .pending := by
          obtain ⟨oldSend, prior, ticket, scope, pending, _, _, _, _⟩ :=
            startReceiptHasExactSend r input boot limits (configured 0) n i id stamp effect receipt queued
          have ticketAt : (timed (r.state n)).starts effect.id = some ticket := by
            rw [exactId]
            exact R9A.startTicketPersists r oldSend id ticket pending.1 n (Nat.le_of_lt prior)
          exact todoTicketEventuallyNonpending r boot daemonAll limits configured n effect.id ticket ticketAt
            (fun m after => by simpa only [scope] using drain.todo m (Nat.le_trans later after))
        obtain ⟨ready, readyAfter, mayComplete⟩ := sentDrainReceiptEventuallyCompletable r input boot causal limits
          (configured 0) n i effect stamp (by rw [exactId]; exact receipt) (by rw [exactId]; exact queued) nonpending
        let threshold := max ready ordinaryCut
        have beginAfter : begin ≤ threshold := Nat.le_trans later (Nat.le_trans readyAfter (Nat.le_max_left _ _))
        obtain ⟨m, after, quiet, up⟩ := quietLiveIssueRecurs r boot dispatchAll limits configured threshold i
          (fun m after => keeps m (Nat.le_trans beginAfter after))
        have past := Nat.le_trans beginAfter after
        have recorded := nativeReceiptPersists r boot limits (configured 0) n i (.start, id) stamp receipt m
          (Nat.le_trans readyAfter (Nat.le_trans (Nat.le_max_left _ _) after))
        have stillQueued := (congrFun (permanentDrainHasFrozenQueue r limits configured res drain m past) (.start, id)).trans saved
        have earlier := receiptReadsQueuedEpoch r boot limits (configured 0) m i (.start, id) effect stamp stillQueued recorded
        obtain ⟨next, move, urgent, select, _⟩ := R9.drainReceiptDispositionEnabled (r.state m) i epoch stamp
          (.start, id) effect ⟨up, old, target, drain.phase m past⟩
          ⟨stillQueued, stamped.address, undisposed m past, fun wrong =>
            stamped.notMerge ((congrArg Prod.fst stamped.address).symm.trans wrong)⟩ recorded
          (earlier.symm ▸ stale) (mayComplete m (Nat.le_trans (Nat.le_max_left _ _) after))
          (drain.epochAt m past) quiet (keeps m past)
        have policy : r.policy m = Original := by simp [Runner.policy]
        exact (noOrdinary m (Nat.le_trans (Nat.le_max_right _ _) after)
          ⟨_, next, select, policy.symm ▸ move, policy.symm ▸ urgent⟩).elim
    have notMerge : effect.kind ≠ .mergeAuthorization := fun e =>
      stamped.notMerge ((congrArg Prod.fst stamped.address).symm.trans e)
    let cutoff := max ordinaryCut cancelCut
    have quietTodo (k : Nat) (after : cutoff ≤ k) :
        ∃ m ≥ k, ∃ ticket, NativeDrain.InDrain (r.state m).native.drain (timed (r.state m)) i ∧
          NativeDrain.Uncommitted (r.state m).native.drain i (.start, id) effect ∧
          (timed (r.state m)).pending id ticket ∧ ticket.key.issue = i ∧ (timed (r.state m)).sent id = none ∧
          (r.state m).native.pendingInput = none := by
      have ordinaryToK : ordinaryCut ≤ k := Nat.le_trans (Nat.le_max_left _ _) after
      have beginToK := Nat.le_trans ordinaryAfter ordinaryToK
      obtain ⟨m, later, quiet, up⟩ := quietLiveIssueRecurs r boot dispatchAll limits configured k i
        (fun m past => keeps m (Nat.le_trans beginToK past))
      have past := Nat.le_trans beginToK later
      have active : NativeDrain.InDrain (r.state m).native.drain (timed (r.state m)) i :=
        ⟨up, old, target, drain.phase m past⟩
      have queued := (congrFun (permanentDrainHasFrozenQueue r limits configured res drain m past) (.start, id)).trans saved
      obtain ⟨openRow, ticket, pending, exactIssue, unsent⟩ := pendingUnsentUnlessOrdinaryOffered r boot limits
        (configured 0) m i epoch id effect active (drain.epochAt m past) ⟨queued, stamped.address, undisposed m past, notMerge⟩
        (noReceipt m past) quiet (keeps m past) (noOrdinary m (Nat.le_trans ordinaryToK later))
      exact ⟨m, later, ticket, active, openRow, pending, exactIssue, unsent, quiet⟩
    have authService : ServicesAt r .dispatch (fun _ e => e = .drain (.authorizeStartCancellation i id)) := authorize i id
    obtain ⟨j, after, _, chose⟩ := authService cutoff (by
      intro k later
      obtain ⟨m, past, ticket, live, opened, pending, scope, unsent, quiet⟩ := quietTodo k later
      have inTail := Nat.le_trans later past
      have noCancelBefore : cancelCut ≤ m := Nat.le_trans (Nat.le_max_right _ _) inTail
      have afterFence : begin ≤ m := Nat.le_trans cancelAfter noCancelBefore
      have fresh : ((r.state m).native.drain.rows i).startCancellation id = none := by
        cases hasAuth : ((r.state m).native.drain.rows i).startCancellation id with
        | none => rfl
        | some stamp =>
          have current := authorizedOpenStartReadsCurrentDrain r boot limits configured res drain m id stamp afterFence hasAuth (undisposed m afterFence)
          exact (noCancel m noCancelBefore (offerCancel r m i id ticket effect live opened pending scope unsent
            (by rwa [drain.epochAt m afterFence, ← current]) quiet (keeps m afterFence))).elim
      exact ⟨m, past, offerAuthorize r m i id ticket effect live opened pending scope unsent fresh quiet (keeps m afterFence)⟩)
    have actual := (r.nativeStepAt j _ chose (by intro _ bad; cases bad)).drainEffect.authorizedStartCancellationStamp
    obtain ⟨m, past, ticket, live, opened, pending, scope, unsent, quiet⟩ := quietTodo (j+1) (Nat.le_succ_of_le after)
    have noCancelBefore : cancelCut ≤ m := Nat.le_trans (Nat.le_max_right _ _) (Nat.le_trans (Nat.le_succ_of_le after) past)
    have afterFence : begin ≤ m := Nat.le_trans cancelAfter noCancelBefore
    have beforeAuth : begin ≤ j := Nat.le_trans cancelAfter (Nat.le_trans (Nat.le_max_right _ _) after)
    have landed := cancellationAuthorizationPersists r (j+1) i id _ actual.2.2.2 m past
    have sameEpoch : ((r.state j).native.drain.ledger (timed (r.state j)) i).epoch =
        ((r.state m).native.drain.ledger (timed (r.state m)) i).epoch :=
      (drain.epochAt j beforeAuth).trans (drain.epochAt m afterFence).symm
    exact (noCancel m noCancelBefore (offerCancel r m i id ticket effect live opened pending scope unsent
      (sameEpoch ▸ landed) quiet (keeps m afterFence))).elim

#print axioms permanentDrainSettlesStart

end Engine.V7.Contracts.Proofs.Outbox
