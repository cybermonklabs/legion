import Engine.Proofs.R9A.ArchitectEnable
import Engine.Proofs.R9A.CursorCoherence
import Engine.Proofs.R9A.LaunchProgress
import Engine.Proofs.R9A.ReceiptProgress
import Engine.Proofs.R9A.OlderService
import Engine.Proofs.R9A.QuietJoint

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

/-- Persistent due debt on the same run is served at its recurring joint
windows. Retiring older attempts, reading the actual cursor, and draining
one buffered input are proved before applying the launch selector. -/
theorem stableDueArchitectSubmits (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (service : Temporal r) {limits : Limits} (cfg : (r.state 0).native.limits = some limits)
    (n : Nat) (key : EscalationKey) (joint : JointLaunchAvailability r (project r input) (.architect key))
    (stable : ∀ m ≥ n, ArchitectOwed (r.state m) key ∧
      ((fleet (r.state m)).engine.retries key |>.getD {}).nextAt ≤ (timed (r.state m)).now) :
    ∃ m ≥ n, ∃ id ticket, ticket.key = key ∧ ticket.role = .architect ∧ SubmittedStart r (project r input) m id ticket := by
  have current (m : Nat) (after : n ≤ m) : (timed (r.state m)).current key := by
    obtain ⟨row, _, _, _, found, keyed, active, _⟩ := (stable m after).1.1
    exact ⟨row, found, keyed.symm, active⟩
  have keeps (m : Nat) (after : n ≤ m) : (r.state m).keepsMode (timed (r.state m)) := by
    obtain ⟨row, found, _⟩ := current m after
    exact existingIssueKeepsMode r boot m key.issue row found
  obtain ⟨retired, afterRetired, epochGate⟩ := stableCurrentEventuallyPassesEpochGate r boot service.1 cfg n key current
  obtain ⟨visible, _, cursorGate⟩ := stableCurrentEventuallyVisible r boot service.2.2.1 cfg n key current keeps
  let begin := max retired visible
  have later : n ≤ begin := Nat.le_trans afterRetired (Nat.le_max_left _ _)
  have runnable : ∀ k ≥ begin, ∃ j ≥ k, LaunchRunnable r (project r input) j (.architect key) :=
    stableDueArchitectRecurs r (project r input) boot service cfg begin key
      (fun j after => stable j (Nat.le_trans later after))
  have available := joint begin runnable
  obtain ⟨m, served, id, ticket, keyed, role, written⟩ := recurringArchitectLaunchSubmits r input service.1 cfg begin key (by
    intro floor after
    obtain ⟨window, lower, offered, online, up⟩ := available floor after
    obtain ⟨j, silent, _, quiet, connected, live, release⟩ := quietJointWithRelease r window key.issue
      ((r.configurationIsImmutable window).trans cfg) online up
    have fromFloor := Nat.le_trans lower silent
    have fromBegin := Nat.le_trans after fromFloor
    have fromDebt := Nat.le_trans later fromBegin
    have modeGate := epochGate j (Nat.le_trans (Nat.le_max_left retired visible) fromBegin)
    have seen := cursorGate j (Nat.le_trans (Nat.le_max_right retired visible) fromBegin)
    have releaseOpen : (fleet (r.state j)).startsOpen := by rw [Fleet.State.startsOpen, release]; exact offered.1.2.1
    have offer := dueArchitectIsOffered (b := project r input) (stable j fromDebt).1 releaseOpen (stable j fromDebt).2
    obtain ⟨id, event, next, label, step, urgent⟩ := offeredArchitectCanAuthor r (project r input) boot cfg j key
      offer quiet (keeps j fromDebt) modeGate
      (fun c tracked => ⟨connected c tracked, viewedKeyPassesNewAct _ c key (seen c tracked) modeGate⟩) live
    exact ⟨j, fromFloor, event, next, ⟨id, label⟩, step, urgent⟩)
  exact ⟨m, Nat.le_trans later served, id, ticket, keyed, role, written⟩

#print axioms stableDueArchitectSubmits

end Engine.V7.Contracts.Proofs.R9A
