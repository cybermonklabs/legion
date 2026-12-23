import Engine.Proofs.Outbox.StartDrainHistory
import Engine.Proofs.Outbox.HeldGrantDrain
import Engine.Proofs.Outbox.DispositionHistory

namespace Engine.V7.Contracts.Proofs.Outbox

open Engine.V6 TimedFleet

private theorem authorizationReadsDrain {s t : NativeDrain.State} {f g p issue id}
    (move : NativeDrain.Step s f p (.authorizeStartCancellation issue id) t g) :
    NativeDrain.InDrain s f issue ∧ ∃ effect, (s.rows issue).effects (.start, id) = some effect := by
  cases move
  expose_names
  exact ⟨draining, _, openRow.1.1⟩

private theorem startDisposedAtConclusion (r : Runner Original) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits) (n issue id : Nat)
    (exit : DrainExitLabel (r.state n) (r.event n) issue)
    (source : OpaqueModeDrain.Effect) (queued : ((r.state n).native.drain.rows issue).effects (.start, id) = some source) :
    ∃ d, ((r.state n).native.drain.rows issue).dispositions (.start, id) = some d := by
  have cfg : (r.state n).native.limits = some limits := (r.configurationIsImmutable n).trans configured
  obtain ⟨generation, ended⟩ := exitHasInstalledEpoch exit
  obtain ⟨mode, cert⟩ := Ownership.certifiedConclusionAt r n issue generation cfg ended
  rcases cert.cover.2.1 _ _ queued with disposed | ⟨number, address, _⟩
  · exact disposed
  · have bad := congrArg Prod.fst address
    cases bad

/-- An open start cannot retain authorization from a prior drain: the
intervening conclusion would already have disposed that exact start. -/
theorem authorizedOpenStartReadsCurrentDrain (r : Runner Original) (boot : Boots r) (limits : Limits)
    (configured : ∀ n, (r.state n).native.limits = some limits) (res : Admission.Reservation)
    {grantId fence epoch : Nat} {old target : OpaqueModeDrain.Mode}
    (drain : PermanentGrantDrain r res grantId fence epoch old target) (n id stamp : Nat) (later : fence+1 ≤ n)
    (recorded : ((r.state n).native.drain.rows res.key.issue).startCancellation id = some stamp)
    (undisposed : ((r.state n).native.drain.rows res.key.issue).dispositions (.start, id) = none) : stamp = epoch := by
  obtain ⟨j, earlier, event, same⟩ := cancellationAuthorizationOrigin r boot n res.key.issue id stamp recorded
  by_cases during : fence+1 ≤ j
  · exact same.symm.trans (drain.epochAt j during)
  · have beforeFence : j < fence := by
      by_cases equal : j = fence
      · subst j
        rcases drain.fenceLabel with label | ⟨_, label⟩ <;> cases event.symm.trans label
      · omega
    have step := (r.nativeStepAt j _ event (by intro _ impossible; cases impossible)).drainEffect
    obtain ⟨live, source, queued⟩ := authorizationReadsDrain step
    rcases lastBefore (fun k => DrainExitLabel (r.state k) (r.event k) res.key.issue) j fence with none | ⟨k, after, before, exit, _⟩
    · obtain ⟨old, target, phase⟩ := live.2
      obtain ⟨active, impossible⟩ := fenceRequiresActive r fence res.key.issue _ (configured fence) drain.fenceLabel
      have remained := keepsDrainingThrough r limits (configured 0) j res.key.issue stamp old target phase same
        fence (by omega) none
      exact False.elim (by have clash := impossible.symm.trans remained.1; cases clash)
    · have kept := R9.queuedEffectPersists r j res.key.issue (.start, id) source queued k after
      obtain ⟨d, saved⟩ := startDisposedAtConclusion r limits (configured 0) k res.key.issue id exit source kept
      have still := nativeDispositionPersists r k res.key.issue (.start, id) d saved n (by omega)
      rw [undisposed] at still
      cases still

#print axioms authorizedOpenStartReadsCurrentDrain

end Engine.V7.Contracts.Proofs.Outbox
