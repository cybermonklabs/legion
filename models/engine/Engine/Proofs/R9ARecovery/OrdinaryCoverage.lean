import Engine.Proofs.R9BSilent.OrdinaryCoverage
import Engine.Proofs.R9ARecovery.ExecutionGrantOrigin
import Engine.Proofs.R9ARecovery.FrozenWorkerCoverage

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

/-- Use the durable receipt selected by the actual send. Its stable stamp
means the shared settlement result applies to all later observations. -/
theorem queuedStartGetsStableCompletionGuard (r : Runner Original) (boot : Boots r) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits) (fence issue id : Nat) (effect : OpaqueModeDrain.Effect)
    (queued : ((r.state fence).native.drain.rows issue).effects (.start, id) = some effect)
    (complete : ∀ begin stamp,
      ((r.state begin).native.drain.rows issue).receipts (.start, effect.id) = some stamp →
      ((r.state begin).native.drain.rows issue).effects (.start, effect.id) = some effect →
      ∃ fromCut ≥ begin, ∀ m ≥ fromCut, (r.state m).native.drain.mayCompleteStart (timed (r.state m)) issue effect stamp) :
    ∃ ready ≥ fence+1, ∀ m ≥ ready, ∀ stamp,
      ((r.state m).native.drain.rows issue).receipts (.start, id) = some stamp →
      (r.state m).native.drain.mayCompleteStart (timed (r.state m)) issue effect stamp := by
  by_cases sent : ∃ begin ≥ fence+1, ∃ stamp, ((r.state begin).native.drain.rows issue).receipts (.start, id) = some stamp
  · obtain ⟨begin, later, stamp, receipt⟩ := sent
    have typed := (Outbox.nativeQueueEpochBound r boot limits configured fence issue (.start, id) effect queued).1
    have exactId : effect.id = id := congrArg Prod.snd typed.address
    have saved := R9.queuedEffectPersists r fence issue (.start, id) effect queued begin (by omega)
    obtain ⟨cut, after, guard⟩ := complete begin stamp (by simpa only [exactId] using receipt)
      (by simpa only [exactId] using saved)
    refine ⟨cut, Nat.le_trans later after, fun m since observed next => ?_⟩
    have kept := (R9A.nativeAddressPersists r begin m issue (.start, id)
      (Nat.le_trans after since) (by intro gen impossible; cases impossible)).2.1 effect stamp saved receipt
    have equal := Option.some.inj (next.symm.trans kept)
    subst observed
    exact guard m since
  · exact ⟨fence+1, Nat.le_refl _, fun m after stamp recorded => (sent ⟨m, after, stamp, recorded⟩).elim⟩

#print axioms queuedStartGetsStableCompletionGuard

/-- Apply the shared finite ordinary drain proof using this same fence's
exact grant results and its own recurring frozen-worker cancellation. -/
theorem admittedOrdinaryCoverageOfSentService (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (temporal : Temporal r) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits)
    (fence epoch : Nat) (key : EscalationKey) (old target : OpaqueModeDrain.Mode)
    (initial : ActiveStampWindow (r.state fence) key.issue epoch old)
    (fenced : StartsExactFence r fence key.issue epoch old target)
    (survives : ∀ n ≥ fence, (timed (r.state n)).current key ∧ (fleet (r.state n)).hasAdmittedSlot key)
    (stays : ∀ n ≥ fence+1, IssueDrainPhase (r.state n) key.issue old target ∧
      ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).epoch = epoch+1)
    (keeps : ∀ n ≥ fence+1, (r.state n).keepsMode (timed (r.state n)))
    (noExit : ∀ n ≥ fence+1, ¬ Outbox.DrainExitLabel (r.state n) (r.event n) key.issue)
    (sentSettles : ∀ id effect, ((r.state fence).native.drain.rows key.issue).effects (.start, id) = some effect →
      ∃ ready ≥ fence+1, ∀ m ≥ ready, ∀ stamp,
        ((r.state m).native.drain.rows key.issue).receipts (.start, id) = some stamp →
        (r.state m).native.drain.mayCompleteStart (timed (r.state m)) key.issue effect stamp) :
    ∃ cut ≥ fence+1, ∀ n ≥ cut, (r.state n).native.drain.coveredAtSwitch (timed (r.state n)) key.issue (epoch+2) := by
  have cfg (n : Nat) := (r.configurationIsImmutable n).trans configured
  have workerCovered := admittedFenceFrozenWorkersAreCovered r input boot temporal.2.1 limits configured
    fence epoch key old target initial fenced (fun n later => (survives n later).1) stays keeps noExit
  have aligned (row : Issue) (known : (world (r.state fence)).dispatch.issues key.issue = some row) :
      row.modeEpoch + 1 = epoch + 1 := by
    obtain ⟨_, _, actual, found, stamp, _⟩ := initial
    have same := Option.some.inj (found.symm.trans known)
    subst actual
    rw [stamp]
  exact R9BSilent.admittedDrainGetsOrdinaryCoverage r boot temporal.2.1 temporal.1 limits cfg fence (epoch+1) key old target
    fenced.1 aligned stays (fun m later => (survives m (by omega)).2) noExit keeps sentSettles (fun id effect queued =>
      executionGrantEventuallyClearsPending r input boot causal temporal limits configured fence key.issue id
        (by rw [queued]; intro impossible; cases impossible)) workerCovered

#print axioms admittedOrdinaryCoverageOfSentService

end Engine.V7.Contracts.Proofs.R9ARecovery
