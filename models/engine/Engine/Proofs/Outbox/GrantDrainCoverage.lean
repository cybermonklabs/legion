import Engine.Proofs.Outbox.HeldGrantDrain
import Engine.Proofs.Outbox.OrdinaryDrainProgress
import Engine.Proofs.Outbox.DrainQueueSupport
import Engine.Proofs.R9.DrainCoverage
import Engine.Proofs.R9BSilent.TodoWorkerCoverage

namespace Engine.V7.Contracts.Proofs.Outbox

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

private theorem heldGrantIdsAgree (r : Runner Original) (boot : Boots r) (n issue a b : Nat)
    (left : NativeDrain.HeldPendingGrant (timed (r.state n)) issue a)
    (right : NativeDrain.HeldPendingGrant (timed (r.state n)) issue b) : a = b := by
  obtain ⟨first, heldFirst, idFirst, issueFirst, _⟩ := left
  obtain ⟨second, heldSecond, idSecond, issueSecond, _⟩ := right
  have equal := occupiedReservationsAgree r boot n first second heldFirst heldSecond (issueFirst.trans issueSecond.symm)
  subst second
  exact idFirst.symm.trans idSecond

def ReadyForHandover (r : Runner Original) (n i generation : Nat) (addr : NativeDrain.Addr) : Prop :=
  (∃ d, ((r.state n).native.drain.rows i).dispositions addr = some d) ∨
    ∃ id, addr = (r.state n).native.drain.oldGrantAddr (timed (r.state n)) i id ∧
      (r.state n).native.drain.canHandoverGrant (timed (r.state n)) i generation id

private theorem addressAtFenceEventuallyCovered (r : Runner Original) (boot : Boots r) (dispatch : DispatchService r)
    (limits : Limits) (config : ∀ n, (r.state n).native.limits = some limits)
    (res : Admission.Reservation) {id fence epoch : Nat} {old target : Mode}
    (drain : PermanentGrantDrain r res id fence epoch old target)
    (mode : ∀ m ≥ fence+1, (r.state m).keepsMode (timed (r.state m)))
    (startResult : ∀ a e, a.1 = .start → ((r.state fence).native.drain.rows res.key.issue).effects a = some e →
      ∃ n ≥ fence+1, ∀ m ≥ n, ∃ d, ((r.state m).native.drain.rows res.key.issue).dispositions a = some d)
    (executionQuiesces : ∀ attempt effect,
      ((r.state fence).native.drain.rows res.key.issue).effects (.executionGrant, attempt) = some effect →
      ∃ n ≥ fence+1, ∀ m ≥ n, NativeDrain.NoLiveStart (timed (r.state m)) res.key.issue (.executionGrant, attempt))
    (a : NativeDrain.Addr) (effect : OpaqueModeDrain.Effect)
    (saved : ((r.state fence).native.drain.rows res.key.issue).effects a = some effect) :
    ∃ n ≥ fence+1, ∀ m ≥ n, ReadyForHandover r m res.key.issue (epoch+1) a := by
  obtain ⟨row, _, read, fenceEpoch, _⟩ := drain.stampAtFence
  obtain ⟨shape, rowActual, rowRead, bounded⟩ := nativeQueueEpochBound r boot limits (config 0) fence res.key.issue a effect saved
  have same := Option.some.inj (rowRead.symm.trans read)
  subst rowActual
  have oldStamp : effect.epoch < epoch := by omega
  have ordinary (noStart : a.1 ≠ .start) (entry : Nat) (afterFence : fence+1 ≤ entry)
      (noLive : ∀ m ≥ entry, NativeDrain.NoLiveStart (timed (r.state m)) res.key.issue a)
      (noGrant : ∀ m ≥ entry, ∀ g, a.1 = .admissionGrant g → ¬ NativeDrain.HeldPendingGrant (timed (r.state m)) res.key.issue a.2) :
      ∃ n ≥ fence+1, ∀ m ≥ n, ReadyForHandover r m res.key.issue (epoch+1) a := by
    obtain ⟨n, later, wrote⟩ := ordinaryDrainEventuallyDisposes r boot dispatch limits config entry res.key.issue epoch
      old target a effect oldStamp (fun m past =>
        ⟨drain.phase m (Nat.le_trans afterFence past), drain.epochAt m (Nat.le_trans afterFence past)⟩)
      ((congrFun (permanentDrainHasFrozenQueue r limits config res drain entry afterFence) a).trans saved)
      (fun _ _ _ _ kind => (noStart ((congrArg Prod.fst shape.address).symm.trans kind)).elim)
      noLive noGrant (fun m past => mode m (Nat.le_trans afterFence past))
    exact ⟨n, Nat.le_trans afterFence later, fun m after => Or.inl (wrote m after)⟩
  obtain ⟨kind, number⟩ := a
  cases kind with
  | start =>
    obtain ⟨n, later, recorded⟩ := startResult _ effect rfl saved
    exact ⟨n, later, fun m after => Or.inl (recorded m after)⟩
  | admissionGrant gen =>
    by_cases exactId : number = id
    · subst number
      by_cases generation : gen+1 = epoch
      · refine ⟨fence+1, Nat.le_refl _, fun m later => Or.inr ⟨id, ?_, permanentDrainOffersGrantHandover r boot limits config res drain m later⟩⟩
        unfold NativeDrain.State.oldGrantAddr
        rw [drain.epochAt m later, ← generation]
        rfl
      · obtain ⟨d, recorded⟩ := drain.historicalAtFence gen effect generation saved
        exact ⟨fence+1, Nat.le_refl _, fun m later => Or.inl ⟨d,
          nativeDispositionPersists r fence res.key.issue _ d recorded m (by omega)⟩⟩
    · exact ordinary (by intro bad; cases bad) (fence+1) (Nat.le_refl _) (by
        rintro _ _ (bad | bad) <;> cases bad) (fun m after _ _ other =>
        exactId (heldGrantIdsAgree r boot m res.key.issue number id other (drain.held m after)))
  | executionGrant =>
    obtain ⟨entry, afterFence, noLive⟩ := executionQuiesces number effect saved
    exact ordinary (by intro bad; cases bad) entry afterFence noLive (by intro _ _ _ bad; cases bad)
  | reportAcceptance | request | mergeAuthorization | workDecision | personAsk | terminalRequest | wait _ =>
    exact ordinary (by intro bad; cases bad) (fence+1) (Nat.le_refl _)
      (by rintro _ _ (bad | bad) <;> cases bad) (by intro _ _ _ bad; cases bad)

theorem grantDrainCoverageFromStartSettlement (r : Runner Original) (boot : Boots r) (dispatch : DispatchService r)
    (limits : Limits) (config : ∀ n, (r.state n).native.limits = some limits)
    (res : Admission.Reservation) {id fence epoch : Nat} {old target : Mode}
    (drain : PermanentGrantDrain r res id fence epoch old target)
    (mode : ∀ m ≥ fence+1, (r.state m).keepsMode (timed (r.state m)))
    (startResult : ∀ a e, a.1 = .start → ((r.state fence).native.drain.rows res.key.issue).effects a = some e →
      ∃ n ≥ fence+1, ∀ m ≥ n, ∃ d, ((r.state m).native.drain.rows res.key.issue).dispositions a = some d)
    (executionQuiesces : ∀ attempt effect,
      ((r.state fence).native.drain.rows res.key.issue).effects (.executionGrant, attempt) = some effect →
      ∃ n ≥ fence+1, ∀ m ≥ n, NativeDrain.NoLiveStart (timed (r.state m)) res.key.issue (.executionGrant, attempt)) :
    ∃ n ≥ fence+1, ∀ m ≥ n, (r.state m).native.drain.coveredAtSwitch (timed (r.state m)) res.key.issue (epoch+1) := by
  obtain ⟨support, includes⟩ := bootedFiniteNativeQueue r boot limits (config 0) fence res.key.issue
  let addresses := support.filter fun a => (((r.state fence).native.drain.rows res.key.issue).effects a).isSome
  refine R9.finiteNativeDrainCoverage r res.key.issue (epoch+1) (fence+1) addresses ?_ ?_ ?_ ?_
  · intro m later a e saved
    rw [permanentDrainHasFrozenQueue r limits config res drain m later] at saved
    exact List.mem_filter.mpr ⟨includes a e saved, by rw [saved]; rfl⟩
  · intro m later number held
    have same := heldGrantIdsAgree r boot m res.key.issue number id held (drain.held m later)
    subst number
    exact permanentDrainOffersGrantHandover r boot limits config res drain m later
  · intro a member
    have e := (List.mem_filter.mp member).2
    cases saved : ((r.state fence).native.drain.rows res.key.issue).effects a with
    | none => rw [saved] at e; cases e
    | some effect => exact addressAtFenceEventuallyCovered r boot dispatch limits config res drain mode startResult executionQuiesces a effect saved
  · obtain ⟨row, found, todo, stamp, selected⟩ := permanentTodoGrantFence r limits config res drain
    refine ⟨fence+1, Nat.le_refl _, Proofs.R9BSilent.todoFenceWorkersRemainCovered r boot limits config
      fence res.key.issue target row found todo selected.2.2 ?_ ?_⟩
    · intro m later
      exact (drain.epochAt m later).trans stamp.symm
    · intro m later
      obtain ⟨next, seen, epochAt⟩ := drain.rowEpochAt m later
      exact ⟨next, seen, epochAt.trans stamp.symm⟩

#print axioms grantDrainCoverageFromStartSettlement

end Engine.V7.Contracts.Proofs.Outbox
