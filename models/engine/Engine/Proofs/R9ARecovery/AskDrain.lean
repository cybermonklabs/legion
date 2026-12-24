import Engine.Proofs.R9ARecovery.AskService
import Engine.Proofs.R9ARecovery.TransferHistory

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

/-- The same unpublished ask is settled at its selected cancel edge, or
at the actual CAS that installs the successor of its selected transfer. -/
theorem exactUnpublishedAskDrainRecordsDisposition (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (limits : Limits) (configured : (r.state 0).native.limits = some limits)
    (n write issue id : Nat) (ask : PersonAsk) (stamp : OpaqueModeDrain.Effect)
    (later : n+1 ≤ write) (authored : (world (r.state (n+1))).agents.personAskIntents id = some ask)
    (origin : RecoveryActionStamp (r.state (n+1)) (r.state write) issue (.ask id) ask.key stamp)
    (unpublished : ∀ m, (world (r.state m)).dispatch.personAsks id = none)
    (result : OpaqueModeDrain.Disposition) (drained : NativeRecoveryDrainAt r write ask.key stamp result)
    (conclusion : ∀ deadline, result = .transferred deadline →
      ∃ install > write, ∃ old target abort,
        CutoverConclusion r install ask.key.issue
          ((r.state write).native.drain.ledger (timed (r.state write)) ask.key.issue).epoch old target abort ∧
        ∃ row, (world (r.state install)).dispatch.issues ask.key.issue = some row ∧ row.key ask.key.issue = ask.key) :
    ∃ m ≥ n, DispositionAt r (project r input) (n+1) m issue (.ask id) .drained := by
  have address : NativeDrain.address stamp = (.personAsk, id) := by
    obtain ⟨_, candidate, row, known, _, _, _, _, marked, _⟩ := origin
    have same := Option.some.inj (authored.symm.trans known)
    subst candidate
    rw [marked]
    rfl
  cases result with
  | cancelled =>
    exact ⟨write, by omega, write, ask.key, stamp, .cancelled, later, Nat.le_refl _, origin, trivial,
      drained, rfl, (by intro impossible; cases impossible), (fun _ => unpublished write)⟩
  | completed =>
    have missing := unpublishedAskHasNoReceipt r boot write ask.key.issue id configured (fun m _ => unpublished m)
    obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, receipt, saved, _⟩ := drained.2
    change ((r.state write).native.drain.rows ask.key.issue).receipts (NativeDrain.address stamp) = some receipt at saved
    rw [address, missing] at saved
    cases saved
  | transferred deadline =>
    obtain ⟨install, after, old, target, abort, cas, current⟩ := conclusion deadline rfl
    have cfg := (r.configurationIsImmutable write).trans configured
    have installed := transferSettlesAtExactConclusion r write install ask.key stamp deadline old target abort
      cfg drained after cas current
    exact ⟨install, by omega, write, ask.key, stamp, .transferred deadline, later, Nat.le_of_lt after, origin,
      trivial, drained, installed, (by intro impossible; cases impossible), (fun _ => unpublished write)⟩
  | grantHandedOver =>
    exact False.elim drained.1

#print axioms exactUnpublishedAskDrainRecordsDisposition

end Engine.V7.Contracts.Proofs.R9ARecovery
