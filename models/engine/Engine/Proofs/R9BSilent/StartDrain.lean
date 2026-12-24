import Engine.Proofs.Outbox.StartAuthorizationWindow
import Engine.Proofs.Outbox.StartDrainHistory
import Engine.Proofs.Outbox.OrdinaryDrainProgress
import Engine.Proofs.Outbox.ReceiptEpoch

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

private def Offered (r : Runner Original) (n : Nat) (p : Part)
    (select : RuleRunner.State → RuleRunner.Event → Prop) : Prop :=
  ∃ e t, select (r.state n) e ∧ RuleRunner.Step (r.policy n) (r.state n) p e t ∧
    RuleRunner.NativeUrgency.permits (r.policy n) (r.state n) e

private theorem eventuallyUnavailable (r : Runner Original) (n : Nat) (p : Part)
    (select : RuleRunner.State → RuleRunner.Event → Prop) (service : ServicesAt r p select)
    (never : ∀ m ≥ n, r.owner m = p → ¬ select (r.state m) (r.event m)) :
    ∃ k ≥ n, ∀ m ≥ k, ¬ Offered r m p select := by
  apply Classical.byContradiction
  intro missing
  have recurrent (k : Nat) (after : n ≤ k) : ∃ m ≥ k, Offered r m p select := by
    apply Classical.byContradiction
    intro empty
    exact missing ⟨k, after, fun m later legal => empty ⟨m, later, legal⟩⟩
  obtain ⟨m, lower, owner, picked⟩ := service n recurrent
  exact never m lower owner picked

private theorem authorizeStampAtThisFence (r : Runner Original) (boot : Boots r) (limits : Limits)
    (configured : ∀ j, (r.state j).native.limits = some limits) (fence issue epoch n id stamp : Nat)
    (targetMode : Mode) (fenced : Outbox.FenceLabel (r.state fence) (r.event fence) issue targetMode)
    (epochAt : ∀ k ≥ fence + 1, ((r.state k).native.drain.ledger (timed (r.state k)) issue).epoch = epoch)
    (later : fence + 1 ≤ n)
    (recorded : ((r.state n).native.drain.rows issue).startCancellation id = some stamp)
    (unsettled : ((r.state n).native.drain.rows issue).dispositions (.start, id) = none) : stamp = epoch := by
  obtain ⟨j, earlier, selected, same⟩ := Outbox.cancellationAuthorizationOrigin r boot n issue id stamp recorded
  by_cases thisDrain : fence + 1 ≤ j
  · exact same.symm.trans (epochAt j thisDrain)
  · have before : j < fence := by
      by_cases eq : j = fence
      · subst j
        rcases fenced with edge | ⟨_, edge⟩ <;> cases selected.symm.trans edge
      · omega
    have intake := (r.nativeStepAt j _ selected (by intro _ impossible; cases impossible)).drainEffect
    have enabled {a b : NativeDrain.State} {f g : TimedFleet.State} {p}
        (move : NativeDrain.Step a f p (.authorizeStartCancellation issue id) b g) :
        NativeDrain.InDrain a f issue ∧ ∃ e, (a.rows issue).effects (.start, id) = some e := by
      cases move
      expose_names
      exact ⟨draining, _, openRow.1.1⟩
    obtain ⟨live, effect, queued⟩ := enabled intake
    rcases Outbox.lastBefore (fun k => Outbox.DrainExitLabel (r.state k) (r.event k) issue) j fence with
      noExit | ⟨k, within, beforeFence, exit, _⟩
    · obtain ⟨_, old, target, phase⟩ := live
      obtain ⟨active, fencePhase⟩ := Outbox.fenceRequiresActive r fence issue targetMode (configured fence) fenced
      have still := Outbox.keepsDrainingThrough r limits (configured 0) j issue stamp old target phase same fence (by omega) noExit
      cases fencePhase.symm.trans still.1
    · have kept := R9.queuedEffectPersists r j issue (.start, id) effect queued k within
      obtain ⟨generation, ended⟩ := Outbox.exitHasInstalledEpoch exit
      obtain ⟨_, cert⟩ := Ownership.certifiedConclusionAt r k issue generation (configured k) ended
      rcases cert.cover.2.1 _ _ kept with ⟨outcome, found⟩ | ⟨_, wrong, _⟩
      · have stable := Outbox.nativeDispositionPersists r k issue (.start, id) outcome found n (by omega)
        rw [unsettled] at stable
        cases stable
      · cases congrArg Prod.fst wrong

private theorem liveOpenStartIsUnsent {r : Runner Original} (boot : Boots r) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits) (m issue id epoch : Nat)
    (effect : OpaqueModeDrain.Effect) (stale : effect.epoch < epoch)
    (live : NativeDrain.InDrain (r.state m).native.drain (timed (r.state m)) issue)
    (currentEpoch : ((r.state m).native.drain.ledger (timed (r.state m)) issue).epoch = epoch)
    (opened : NativeDrain.Open (r.state m).native.drain issue (.start, id) effect)
    (settled : ∀ stamp, ((r.state m).native.drain.rows issue).receipts (.start, id) = some stamp →
      (r.state m).native.drain.mayCompleteStart (timed (r.state m)) issue effect stamp)
    (quiet : (r.state m).native.pendingInput = none) (mode : (r.state m).keepsMode (timed (r.state m)))
    (unavailable : ¬ Offered r m .dispatch (NativeDispositionSelects issue epoch (.start, id) effect)) :
    NativeDrain.Uncommitted (r.state m).native.drain issue (.start, id) effect ∧
    ∃ ticket, (timed (r.state m)).pending id ticket ∧ ticket.key.issue = issue ∧ (timed (r.state m)).sent id = none := by
  have original : r.policy m = Original := by simp [Runner.policy]
  have unreceived : ((r.state m).native.drain.rows issue).receipts (.start, id) = none := by
    cases receipt : ((r.state m).native.drain.rows issue).receipts (.start, id) with
    | none => rfl
    | some stamp =>
      have same := Outbox.receiptReadsQueuedEpoch r boot limits configured m issue (.start, id) effect stamp opened.1 receipt
      obtain ⟨after, step, priority, selects, _⟩ := R9.drainReceiptDispositionEnabled (r.state m) issue epoch stamp
        (.start, id) effect live opened receipt (same.symm ▸ stale) (settled stamp receipt) currentEpoch quiet mode
      exact (unavailable ⟨_, after, selects, original.symm ▸ step, original.symm ▸ priority⟩).elim
  refine ⟨⟨opened, unreceived⟩, ?_⟩
  by_cases hasPending : ∃ ticket, (timed (r.state m)).pending id ticket ∧ ticket.key.issue = issue
  · obtain ⟨ticket, pending, exactIssue⟩ := hasPending
    refine ⟨ticket, pending, exactIssue, ?_⟩
    cases sent : (timed (r.state m)).sent id with
    | none => rfl
    | some token =>
      cases token
      obtain ⟨stamp, stored⟩ := Outbox.sentStartHasReceipt r boot limits configured m id ticket sent pending.1
      rw [exactIssue, unreceived] at stored
      cases stored
  · obtain ⟨after, step, priority, selects, _⟩ := R9.drainCancellationEnabled (r.state m) issue epoch (.start, id)
      effect live ⟨opened, unreceived⟩ (fun _ ticket pending exactIssue => hasPending ⟨ticket, pending, exactIssue⟩)
      (by intro _ impossible; cases impossible) currentEpoch quiet mode
    exact (unavailable ⟨_, after, selects, original.symm ▸ step, original.symm ▸ priority⟩).elim

/-- General start settlement for a permanent exact drain, whether the
reservation is already admitted or is awaiting a grant reply. -/
theorem workingDrainSettlesStart (r : Runner Original) (boot : Boots r) (dispatch : DispatchService r)
    (daemon : DaemonService r) (limits : Limits) (config : ∀ k, (r.state k).native.limits = some limits)
    (fence issue epoch id : Nat) (old target : Mode) (effect : OpaqueModeDrain.Effect)
    (fenced : Outbox.FenceLabel (r.state fence) (r.event fence) issue target)
    (stays : ∀ m ≥ fence+1,
      ((r.state m).native.drain.ledger (timed (r.state m)) issue).phase = .draining old target ∧
      ((r.state m).native.drain.ledger (timed (r.state m)) issue).epoch = epoch)
    (mode : ∀ m ≥ fence+1, (r.state m).keepsMode (timed (r.state m)))
    (queued : ∀ m ≥ fence+1, ((r.state m).native.drain.rows issue).effects (.start, id) = some effect)
    (typed : NativeDrain.address effect = (.start, id)) (stale : effect.epoch < epoch)
    (sentSettles : ∃ ready ≥ fence+1, ∀ m ≥ ready, ∀ stamp,
      ((r.state m).native.drain.rows issue).receipts (.start, id) = some stamp →
      (r.state m).native.drain.mayCompleteStart (timed (r.state m)) issue effect stamp) :
    ∃ k ≥ fence+1, ∀ m ≥ k, ∃ outcome, ((r.state m).native.drain.rows issue).dispositions (.start, id) = some outcome := by
  let begin := fence + 1
  obtain ⟨ready, fromReady, complete⟩ := sentSettles
  by_cases done : ∃ k ≥ begin, ∃ d, ((r.state k).native.drain.rows issue).dispositions (.start, id) = some d
  · obtain ⟨k, after, d, saved⟩ := done
    exact ⟨k, after, fun m later => ⟨d, Outbox.nativeDispositionPersists r k issue (.start, id) d saved m later⟩⟩
  · have stillOpen (m : Nat) (later : begin ≤ m) : NativeDrain.Open (r.state m).native.drain issue (.start, id) effect := by
      refine ⟨queued m later, typed, ?_, ?_⟩
      · cases saved : ((r.state m).native.drain.rows issue).dispositions (.start, id) with
        | none => rfl
        | some d => exact (done ⟨m, later, d, saved⟩).elim
      · intro bad
        have same := congrArg Prod.fst typed
        change effect.kind = .start at same
        rw [bad] at same
        cases same
    have dispatchService := dispatch
    obtain ⟨_, _, _, _, _, _, _, _, _, auth, _, dispose, _⟩ := dispatch
    obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, cancel, _⟩ := daemon
    obtain ⟨a, fromA, absentA⟩ := eventuallyUnavailable r begin .dispatch _
      (dispose.1 issue epoch (.start, id) effect) (by
        intro m after _ selected
        obtain ⟨d, wrote⟩ := Outbox.selectedDispositionWritten r m issue epoch (.start, id) effect selected
        exact done ⟨m+1, Nat.le_trans after (Nat.le_succ m), d, wrote⟩)
    have cancelService : ServicesAt r .daemon (fun _ e => e = .drain (.cancelStart issue id)) := cancel issue id
    obtain ⟨b, fromB, absentB⟩ := eventuallyUnavailable r begin .daemon _ cancelService (by
      intro m after _ selected
      have actual := (r.nativeStepAt m _ selected (by intro _ impossible; cases impossible)).drainEffect
      exact done ⟨m+1, Nat.le_trans after (Nat.le_succ m), .cancelled, actual.cancelledStartExactly.2.2.2.2.2.2⟩)
    let start := max (max a b) ready
    have eventually (k : Nat) (after : start ≤ k) : ∃ m ≥ k, ∃ ticket,
        NativeDrain.InDrain (r.state m).native.drain (timed (r.state m)) issue ∧
        NativeDrain.Uncommitted (r.state m).native.drain issue (.start, id) effect ∧
        (timed (r.state m)).pending id ticket ∧ ticket.key.issue = issue ∧ (timed (r.state m)).sent id = none ∧
        (r.state m).native.pendingInput = none := by
      have inDrain : begin ≤ k := by dsimp [start] at after; omega
      obtain ⟨m, later, quiet, process⟩ := Outbox.quietLiveIssueRecurs r boot dispatchService limits config k issue
        (fun j more => mode j (Nat.le_trans inDrain more))
      have past := Nat.le_trans inDrain later
      have live : NativeDrain.InDrain (r.state m).native.drain (timed (r.state m)) issue :=
        ⟨process, old, target, (stays m past).1⟩
      obtain ⟨uncommitted, ticket, pending, scope, unsent⟩ := liveOpenStartIsUnsent boot limits (config 0)
        m issue id epoch effect stale live (stays m past).2 (stillOpen m past)
        (complete m (by dsimp [start] at after; omega)) quiet (mode m past)
        (absentA m (by dsimp [start] at after; omega))
      exact ⟨m, later, ticket, live, uncommitted, pending, scope, unsent, quiet⟩
    have offerCancel (m : Nat) (past : start ≤ m) (ticket : StartClock)
        (live : NativeDrain.InDrain (r.state m).native.drain (timed (r.state m)) issue)
        (opened : NativeDrain.Uncommitted (r.state m).native.drain issue (.start, id) effect)
        (pending : (timed (r.state m)).pending id ticket) (scope : ticket.key.issue = issue)
        (unsent : (timed (r.state m)).sent id = none) (quiet : (r.state m).native.pendingInput = none)
        (authorized : ((r.state m).native.drain.rows issue).startCancellation id = some epoch) : False := by
      have after : begin ≤ m := by omega
      have original : r.policy m = Original := by simp [Runner.policy]
      have write := NativeDrain.Step.cancelStart _ _ issue id effect ticket live opened
        ((stays m after).2.symm ▸ authorized) pending scope unsent
      apply absentB m (by dsimp [start] at past; omega)
      unfold Offered
      rw [original]
      exact ⟨_, _, rfl, .drain _ rfl write (mode m after) (Or.inr (Or.inl rfl)),
        Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, quiet]))⟩
    have authService : ServicesAt r .dispatch (fun _ e => e = .drain (.authorizeStartCancellation issue id)) := auth issue id
    obtain ⟨j, jAfter, _, chosen⟩ := authService start (by
      intro k later
      obtain ⟨m, after, ticket, live, opened, pending, scope, unsent, quiet⟩ := eventually k later
      have atDrain : begin ≤ m := by omega
      have empty : ((r.state m).native.drain.rows issue).startCancellation id = none := by
        cases saved : ((r.state m).native.drain.rows issue).startCancellation id with
        | none => rfl
        | some stamp =>
          have eq := authorizeStampAtThisFence r boot limits config fence issue epoch m id stamp
            target fenced (fun j past => (stays j past).2) atDrain saved (stillOpen m atDrain).2.2.1
          exact (offerCancel m (by omega) ticket live opened pending scope unsent quiet (eq ▸ saved)).elim
      have offered : Offered r m .dispatch (fun _ e => e = .drain (.authorizeStartCancellation issue id)) := by
        have original : r.policy m = Original := by simp [Runner.policy]
        unfold Offered
        rw [original]
        exact ⟨_, _, rfl,
          .drain _ rfl (.authorizeStartCancellation _ _ issue id effect ticket live opened pending scope unsent empty)
            (mode m atDrain) (Or.inr (Or.inl rfl)),
          Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, quiet]))⟩
      exact ⟨m, after, offered⟩)
    have stamp := (r.nativeStepAt j _ chosen (by intro _ impossible; cases impossible)).drainEffect.authorizedStartCancellationStamp
    obtain ⟨m, after, ticket, live, opened, pending, scope, unsent, quiet⟩ := eventually (j + 1) (by omega)
    have persisted := Outbox.cancellationAuthorizationPersists r (j + 1) issue id _ stamp.2.2.2 m after
    have exactEpoch := (stays j (by omega)).2
    exact (offerCancel m (by omega) ticket live opened pending scope unsent quiet (exactEpoch ▸ persisted)).elim

#print axioms workingDrainSettlesStart

end Engine.V7.Contracts.Proofs.R9BSilent
