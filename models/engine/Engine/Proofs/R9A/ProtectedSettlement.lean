import Engine.Proofs.R9A.DrainBootService
import Engine.Proofs.R9A.OlderService
import Engine.Proofs.R9A.ReadyService
import Engine.Proofs.R9A.SendOrigin
import Engine.Proofs.R9A.StartSettlement

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private theorem savedFrameCurrent {s : RuleRunner.State} {id : Nat} {frame : RuleRunner.SavedReady}
    (valid : s.validReady id frame) : s.fleet.current frame.ticket.key := by
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, row, found, exactKey, active, _⟩ := valid
  exact ⟨row, found, exactKey, active⟩

/-- A continuously valid retained frame settles under the local recovery
services. The controller need not deliver another raw ready input, and
Envoy connectivity need not coincide with a live drain. -/
theorem persistentProtectedFrameSettles (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (service : Temporal r) {limits : Limits} (cfg : (r.state 0).native.limits = some limits)
    (n id : Nat) (frame : RuleRunner.SavedReady)
    (stored : ∀ m ≥ n, (r.state m).native.savedReady id = some frame ∧ (r.state m).validReady id frame) :
    ∃ m ≥ n, StartSettled r (project r input) m id frame.ticket := by
  have keeps (m : Nat) (after : n ≤ m) : (r.state m).keepsMode (timed (r.state m)) :=
    sentKeepsMode r boot m id (stored m after).2.2.1
  obtain ⟨begin, later, passes⟩ := stableCurrentEventuallyPassesEpochGate r boot service.1 cfg n frame.ticket.key
    (fun m after => savedFrameCurrent (stored m after).2)
  obtain ⟨m, after, selected, _⟩ := recurringSavedReadyRecovers r service.1 begin id frame (by
    intro k lower
    have fromStart := Nat.le_trans later lower
    obtain ⟨m, after, quiet, live⟩ := eventuallyQuietLiveDrain r boot service.2.1 cfg k frame.ticket.key.issue
      (fun j late => keeps j (Nat.le_trans fromStart late))
    have ge := Nat.le_trans lower after
    have past := Nat.le_trans later ge
    exact ⟨m, after, (stored m past).1, (stored m past).2, live, passes m ge, keeps m past, quiet⟩)
  have past := Nat.le_trans later after
  obtain ⟨actual, pending, settled⟩ := recoveredReadySettlesSent r input m id selected
  have exactTicket : actual = frame.ticket := Option.some.inj (pending.1.symm.trans (stored m past).2.1.1)
  subst actual
  exact ⟨m, past, settled⟩

#print axioms persistentProtectedFrameSettles

end Engine.V7.Contracts.Proofs.R9A
