import Engine.Proofs.Outbox.SentDrainCompletion
import Engine.Proofs.R9BSilent.DrainReceiptFrame

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

/-- Only the receipt already present at the start of a persistent drain
needs the completion guard. The actual same-ticket result settles it. -/
theorem sentOrdinaryRowEventuallyCompletable (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (temporal : Temporal r) (limits : Limits)
    (config : ∀ n, (r.state n).native.limits = some limits) (beginAt issue id : Nat)
    (old target : OpaqueModeDrain.Mode) (effect : OpaqueModeDrain.Effect)
    (queued : ((r.state beginAt).native.drain.rows issue).effects (.start, id) = some effect)
    (drain : ∀ m ≥ beginAt, IssueDrainPhase (r.state m) issue old target) :
    ∃ ready ≥ beginAt, ∀ m ≥ ready, ∀ stamp,
      ((r.state m).native.drain.rows issue).receipts (.start, id) = some stamp →
      (r.state m).native.drain.mayCompleteStart (timed (r.state m)) issue effect stamp := by
  have shape := (Outbox.nativeQueueEpochBound r boot limits (config 0) beginAt issue _ effect queued).1.address
  have exactId : effect.id = id := congrArg Prod.snd shape
  subst id
  have receipts (m : Nat) (later : beginAt ≤ m) := congrFun
    (drainReceiptsStayFrozen r limits config beginAt m issue old target later (fun j lo _ => drain j lo)) (.start, effect.id)
  cases sampled : ((r.state beginAt).native.drain.rows issue).receipts (.start, effect.id) with
  | none =>
    refine ⟨beginAt, Nat.le_refl _, fun m later stamp recorded => ?_⟩
    have absent := (receipts m later).trans sampled
    cases absent.symm.trans recorded
  | some exactStamp =>
    obtain ⟨ready, after, usable⟩ := Outbox.fairSentDrainReceiptEventuallyCompletable r input boot causal temporal limits
      (config 0) beginAt issue effect exactStamp sampled queued
    refine ⟨ready, after, fun m later stamp recorded => ?_⟩
    have same := Option.some.inj (recorded.symm.trans ((receipts m (Nat.le_trans after later)).trans sampled))
    subst stamp
    exact usable m later

#print axioms sentOrdinaryRowEventuallyCompletable

end Engine.V7.Contracts.Proofs.R9BSilent
