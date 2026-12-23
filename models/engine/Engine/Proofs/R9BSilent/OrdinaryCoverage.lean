import Engine.Proofs.R9BSilent.StartDrain
import Engine.Proofs.Outbox.DrainFreeze
import Engine.Proofs.Outbox.DrainQueueSupport
import Engine.Proofs.Outbox.QueueEpoch
import Engine.Proofs.R9.DrainCoverage

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

private theorem noHeldGrantWithAdmittedSlot (r : Runner Original) (boot : Boots r) (m : Nat)
    (key : EscalationKey) (admitted : (fleet (r.state m)).hasAdmittedSlot key) (id : Nat) :
    ¬ NativeDrain.HeldPendingGrant (timed (r.state m)) key.issue id := by
  intro pending
  obtain ⟨a, heldA, belongs, routeOrReply⟩ := admitted
  obtain ⟨b, heldB, sameId, scope, route, _, unanswered, _⟩ := pending
  have same := Outbox.occupiedReservationsAgree r boot m a b heldA heldB ((congrArg EscalationKey.issue belongs).trans scope.symm)
  subst b
  rcases routeOrReply with working | ⟨grant, committed⟩
  · cases working.symm.trans route
  · rw [← sameId, committed] at unanswered
    cases unanswered

private theorem fenceKeepsOrdinaryQueue (r : Runner Original) (n issue : Nat) (target : Mode)
    (fenced : Outbox.FenceLabel (r.state n) (r.event n) issue target) :
    ((r.state (n + 1)).native.drain.rows issue).effects = ((r.state n).native.drain.rows issue).effects := by
  have notExit : ¬ Outbox.DrainExitLabel (r.state n) (r.event n) issue := by
    intro exit
    rcases fenced with label | ⟨_, label⟩ <;>
      rcases exit with ⟨_, _, ended⟩ | ⟨_, ended⟩ | ⟨_, ⟨_, _, ended⟩ | ⟨_, ended⟩⟩ <;>
      cases label.symm.trans ended
  have pinned : r.policy n = Original := by simp [Runner.policy]
  rcases fenced with native | ⟨_, native⟩ <;>
    (have edge := r.nativeStepAt n _ native (by intro _ impossible; cases impossible)
     rw [pinned] at edge
     exact Outbox.withoutCaptureFreezesQueue edge rfl (by rwa [native] at notExit))

/-- All ordinary effects in a continuously draining admitted run get
permanent dispositions. The separate in-flight-grant case uses the held
grant's handover proof rather than cancelling it. -/
theorem admittedDrainGetsOrdinaryCoverage (r : Runner Original) (boot : Boots r)
    (dispatch : DispatchService r) (daemon : DaemonService r) (limits : Limits)
    (config : ∀ k, (r.state k).native.limits = some limits)
    (fence epoch : Nat) (key : EscalationKey) (old target : Mode)
    (fenced : Outbox.FenceLabel (r.state fence) (r.event fence) key.issue target)
    (fenceEpoch : ∀ row, (world (r.state fence)).dispatch.issues key.issue = some row → row.modeEpoch + 1 = epoch)
    (stays : ∀ m ≥ fence+1,
      ((r.state m).native.drain.ledger (timed (r.state m)) key.issue).phase = .draining old target ∧
      ((r.state m).native.drain.ledger (timed (r.state m)) key.issue).epoch = epoch)
    (slot : ∀ m ≥ fence+1, (fleet (r.state m)).hasAdmittedSlot key)
    (noExit : ∀ m ≥ fence+1, ¬ Outbox.DrainExitLabel (r.state m) (r.event m) key.issue)
    (mode : ∀ m ≥ fence+1, (r.state m).keepsMode (timed (r.state m)))
    (sentSettles : ∀ id effect, ((r.state fence).native.drain.rows key.issue).effects (.start, id) = some effect →
      ∃ ready ≥ fence+1, ∀ m ≥ ready, ∀ stamp,
        ((r.state m).native.drain.rows key.issue).receipts (.start, id) = some stamp →
        (r.state m).native.drain.mayCompleteStart (timed (r.state m)) key.issue effect stamp)
    (executionSettles : ∀ id effect, ((r.state fence).native.drain.rows key.issue).effects (.executionGrant, id) = some effect →
      ∃ ready ≥ fence+1, ∀ m ≥ ready, NativeDrain.NoLiveStart (timed (r.state m)) key.issue (.executionGrant, id))
    (workers : ∃ k ≥ fence+1, ∀ m ≥ k, (r.state m).native.drain.workerCovered (timed (r.state m)) key.issue) :
    ∃ k ≥ fence+1, ∀ m ≥ k,
      (r.state m).native.drain.coveredAtSwitch (timed (r.state m)) key.issue (epoch + 1) := by
  have frozen (m : Nat) (after : fence + 1 ≤ m) :
      ((r.state m).native.drain.rows key.issue).effects = ((r.state fence).native.drain.rows key.issue).effects :=
    (Outbox.drainQueueStaysFrozen r limits config (fence + 1) key.issue
      (fun k later => ⟨old, target, (stays k later).1⟩) noExit m after).trans
      (fenceKeepsOrdinaryQueue r fence key.issue target fenced)
  obtain ⟨support, enumerated⟩ := Outbox.bootedFiniteNativeQueue r boot limits (config 0) fence key.issue
  let exactSupport := support.filter fun addr => (((r.state fence).native.drain.rows key.issue).effects addr).isSome
  refine R9.finiteNativeDrainCoverage r key.issue (epoch + 1) (fence + 1) exactSupport ?_ ?_ ?_ workers
  · intro m later addr effect stored
    have before := (congrFun (frozen m later) addr).symm.trans stored
    exact List.mem_filter.mpr ⟨enumerated addr effect before, by rw [before]; rfl⟩
  · intro m later id held
    exact (noHeldGrantWithAdmittedSlot r boot m key (slot m later) id held).elim
  · intro addr member
    have known := (List.mem_filter.mp member).2
    cases stored : ((r.state fence).native.drain.rows key.issue).effects addr with
    | none => rw [stored] at known; cases known
    | some effect =>
      obtain ⟨typed, row, rowFound, before⟩ := Outbox.nativeQueueEpochBound r boot limits (config 0)
        fence key.issue addr effect stored
      have stale : effect.epoch < epoch := by have eq := fenceEpoch row rowFound; omega
      have every (m : Nat) (later : fence + 1 ≤ m) :
          ((r.state m).native.drain.rows key.issue).effects addr = some effect :=
        (congrFun (frozen m later) addr).trans stored
      have result : ∃ k ≥ fence + 1, ∀ m ≥ k, ∃ d,
          ((r.state m).native.drain.rows key.issue).dispositions addr = some d := by
        by_cases start : addr.1 = .start
        · have exactAddr : addr = (.start, addr.2) := Prod.ext start rfl
          rw [exactAddr]
          exact workingDrainSettlesStart r boot dispatch daemon limits config fence key.issue epoch addr.2
            old target effect fenced stays mode (fun m later => exactAddr ▸ every m later) (typed.address.trans exactAddr) stale
            (sentSettles addr.2 effect (exactAddr ▸ stored))
        · have mayComplete (m stamp : Nat) : (r.state m).native.drain.mayCompleteStart (timed (r.state m))
              key.issue effect stamp := by
            intro startKind
            exact (start ((congrArg Prod.fst typed.address).symm.trans startKind)).elim
          have permitted : ∃ ready ≥ fence+1, ∀ m ≥ ready,
              NativeDrain.NoLiveStart (timed (r.state m)) key.issue addr := by
            by_cases grant : addr.1 = .executionGrant
            · have exactAddr : addr = (.executionGrant, addr.2) := Prod.ext grant rfl
              rw [exactAddr]
              exact executionSettles addr.2 effect (exactAddr ▸ stored)
            · exact ⟨fence+1, Nat.le_refl _, fun _ _ bad => (bad.elim start grant).elim⟩
          obtain ⟨ready, after, noLive⟩ := permitted
          obtain ⟨k, later, disposed⟩ := Outbox.ordinaryDrainEventuallyDisposes r boot dispatch limits config ready
            key.issue epoch old target addr effect stale (fun m afterReady => stays m (Nat.le_trans after afterReady))
            (every ready after) (fun m _ stamp _ => mayComplete m stamp) noLive
            (fun m afterReady _ _ => noHeldGrantWithAdmittedSlot r boot m key (slot m (Nat.le_trans after afterReady)) addr.2)
            (fun m afterReady => mode m (Nat.le_trans after afterReady))
          exact ⟨k, Nat.le_trans after later, disposed⟩
      obtain ⟨k, later, settled⟩ := result
      exact ⟨k, later, fun m after => Or.inl (settled m after)⟩

#print axioms admittedDrainGetsOrdinaryCoverage

end Engine.V7.Contracts.Proofs.R9BSilent
