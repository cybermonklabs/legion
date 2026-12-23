import Engine.Proofs.Outbox.GrantWait
import Engine.Proofs.Outbox.DrainBirth
import Engine.Proofs.Outbox.GrantAddressHistory

namespace Engine.V7.Contracts.Proofs.Outbox

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

structure PermanentGrantDrain (r : Runner Original) (res : Admission.Reservation) (id fence epoch : Nat)
    (old target : Mode) : Prop where
  fenceLabel : FenceLabel (r.state fence) (r.event fence) res.key.issue target
  todoBefore : ∃ row, (world (r.state fence)).dispatch.issues res.key.issue = some row ∧ row.row.status = .todo
  noExit : ∀ m ≥ fence+1, ¬ DrainExitLabel (r.state m) (r.event m) res.key.issue
  held : ∀ m ≥ fence+1, NativeDrain.HeldPendingGrant (timed (r.state m)) res.key.issue id
  todo : ∀ m ≥ fence+1, ∃ row, (world (r.state m)).dispatch.issues res.key.issue = some row ∧ row.row.status = .todo
  phase : ∀ m ≥ fence+1, ((r.state m).native.drain.ledger (timed (r.state m)) res.key.issue).phase = .draining old target
  epochAt : ∀ m ≥ fence+1, ((r.state m).native.drain.ledger (timed (r.state m)) res.key.issue).epoch = epoch
  rowEpochAt : ∀ m ≥ fence+1,
    ∃ row, (world (r.state m)).dispatch.issues res.key.issue = some row ∧ row.modeEpoch = epoch
  heldAtFence : NativeDrain.HeldPendingGrant (timed (r.state fence)) res.key.issue id
  stampAtFence : ∃ row effect, (world (r.state fence)).dispatch.issues res.key.issue = some row ∧
    row.modeEpoch + 1 = epoch ∧
    WorkWindowAt (r.state fence) res.key.issue (.admissionGrant row.modeEpoch, id) row effect
  historicalAtFence : ∀ gen e, gen + 1 ≠ epoch →
    ((r.state fence).native.drain.rows res.key.issue).effects (.admissionGrant gen, id) = some e →
    ∃ d, ((r.state fence).native.drain.rows res.key.issue).dispositions (.admissionGrant gen, id) = some d
  keepsMode : ∀ m ≥ fence+1, (r.state m).keepsMode (timed (r.state m))

/-- Permanent starvation is possible only in one actual, later fence of the
same still-todo issue. In particular, the typed drain's snapshot was taken
while the exact grant's original slot and unchanged basis were live. -/
theorem grantStarvationTracesToTodoFence (r : Runner Original) (boot : Boots r) (service : DispatchService r)
    (limits : Limits) (configured : ∀ n, (r.state n).native.limits = some limits)
    (n id k : Nat) (later : n ≤ k) (res : Admission.Reservation)
    (sent : (fleet (r.state n)).grants id = some res) (route : res.route = .needsGrant)
    (unanswered : ∀ m ≥ k, (fleet (r.state m)).grantReplies id = none)
    (absent : ∀ m ≥ k, ¬ GrantAnswerOffered r m id) :
    ∃ fence epoch old target, PermanentGrantDrain r res id fence epoch old target := by
  obtain ⟨source, prior, original, label, fresh, allocated, found⟩ := Ownership.reservationOrigin r boot n id res sent
  obtain ⟨_, _, initial⟩ := reserveOpensGrantWindow r boot limits (configured 0) source res.key.issue id
    original res label found fresh allocated rfl
  have saved := (R9.canonicalRequestsPersist r n).1 id res sent k later
  obtain ⟨tail, starts, commits⟩ := R9.quietGrantMustBeCommitIfUnanswered r boot service k id res saved route unanswered
  have todoSlots := successfulQuietTailKeepsTodoSlot r boot limits configured (source+1) id tail res allocated route
    (fun j after => unanswered j (Nat.le_trans starts after)) commits
  obtain ⟨begin, late, old, target, epoch, noExit, _, draining⟩ :=
    unavailableGrantStaysDraining r boot service limits configured n id k later res sent route unanswered absent
  have startLe : source+1 ≤ begin := by omega
  obtain ⟨fence, afterReserve, _, old, target, stamp, fenceLabel, neverExit, aligned⟩ :=
    lastFenceBeforePermanentDrain r limits (configured 0) (source+1) begin res.key.issue startLe
      (fun j lower _ => by obtain ⟨_, row, seen, _⟩ := todoSlots j lower; exact ⟨row, seen⟩)
      ⟨_, initial.active⟩ ⟨old, target, (draining begin (Nat.le_refl _)).1⟩ noExit
  have active := fenceRequiresActive r fence res.key.issue target (configured fence) fenceLabel
  obtain ⟨row, effect, visible, installed⟩ := grantWindowFromHeldHistory r boot limits (configured 0) fence id res
    source (by omega) original label fresh allocated found (fun j lower _ => (todoSlots j lower).1) active
  have nextEpoch := fenceAdvancesExactEpoch r fence res.key.issue target (configured fence) fenceLabel row visible
  have epoch := (aligned (fence+1) (Nat.le_refl _)).2.1
  refine ⟨fence, stamp, old, target, fenceLabel, (todoSlots fence afterReserve).2, neverExit,
    (fun m after => (todoSlots m (by omega)).1), (fun m after => (todoSlots m (by omega)).2),
    (fun m after => (aligned m after).1), (fun m after => (aligned m after).2.1),
    (fun m after => (aligned m after).2.2), (todoSlots fence afterReserve).1,
    ⟨row, effect, visible, nextEpoch.symm.trans epoch, installed⟩, ?_, ?_⟩
  · intro gen e earlier saved
    exact otherGrantGenerationSettled r boot limits (configured 0) fence id res source (by omega) original label fresh allocated
      found (fun j lower _ => (todoSlots j lower).1) active row visible gen
      (fun same => earlier (by rw [same]; exact nextEpoch.symm.trans epoch)) saved
  · intro m past
    exact R9.modeFramePersists r (source+1) (R9.bootedOutboxMode r boot (.grant id res) (source+1) allocated) m (by omega)

#print axioms grantStarvationTracesToTodoFence

end Engine.V7.Contracts.Proofs.Outbox
