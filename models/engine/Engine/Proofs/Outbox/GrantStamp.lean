import Engine.Proofs.Outbox.WorkAuthorStamp
import Engine.Proofs.R9.DrainConclusionFrame

namespace Engine.V7.Contracts.Proofs.Outbox

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

def GrantStampUnused (s : NativeDrain.State) (issue id epoch : Nat) (mode : Mode) : Prop :=
  let addr : NativeDrain.Addr := (.admissionGrant epoch, id)
  (s.rows issue).effects addr = some ⟨id, .admissionGrant epoch, mode, epoch⟩ ∧
    (s.rows issue).receipts addr = none ∧ (s.rows issue).dispositions addr = none

/-- The original reservation writes a stamp for its own issue and the
issuing mode's Dispatch epoch, before a grant can be answered. -/
theorem reserveOpensGrantWindow (r : Runner Original) (boot : Boots r) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits) (n issue id : Nat)
    (before : Issue) (reservation : Admission.Reservation)
    (label : (r.event n).capturedFleet = some (.base (.admission (.reserve id))))
    (found : (world (r.state n)).dispatch.issues issue = some before)
    (fresh : (fleet (r.state n)).grants id = none)
    (allocated : (fleet (r.state (n+1))).grants id = some reservation)
    (belongs : reservation.key.issue = issue) :
    ∃ row, (world (r.state (n+1))).dispatch.issues issue = some row ∧
      WorkWindowAt (r.state (n+1)) issue (.admissionGrant before.modeEpoch, id) row
        ⟨id, .admissionGrant before.modeEpoch, NativeDrain.issueMode before, before.modeEpoch⟩ := by
  apply authorOpensWindow r boot limits configured n issue _ _ _ label
  change (if decide (id = id ∧ (fleet (r.state n)).grants id = none) &&
    ((fleet (r.state (n+1))).grants id).any (fun a => decide (a.key.issue = issue)) &&
    ((world (r.state n)).dispatch.issues issue).any (fun x => decide (x.modeEpoch = before.modeEpoch)) then
    ((world (r.state n)).dispatch.issues issue).map (fun x =>
      (⟨id, .admissionGrant before.modeEpoch, NativeDrain.issueMode x, x.modeEpoch⟩ : OpaqueModeDrain.Effect)) else none) = _
  simp [found, fresh, allocated, belongs]

/-- The selected conclusion installs the new generation and leaves its
receipt and disposition unset. The result refers to that exact same slot. -/
theorem conclusionInstallsUnusedGrant (r : Runner Original) {m issue id epoch : Nat}
    {old target : Mode} {abort : Bool} (conclusion : CutoverConclusion r m issue epoch old target abort)
    (held : NativeDrain.HeldPendingGrant (timed (r.state m)) issue id) :
    GrantStampUnused (r.state (m+1)).native.drain issue id (if abort then epoch+1 else epoch)
      (if abort then old else target) := by
  obtain ⟨_, _, _, _, _, _, _, _, _, _, grants⟩ := conclusion
  exact ⟨(grants id held).1, (grants id held).2.1, (grants id held).2.2.1⟩

#print axioms reserveOpensGrantWindow
#print axioms conclusionInstallsUnusedGrant

end Engine.V7.Contracts.Proofs.Outbox
