import Engine.Proofs.R9A.CursorCoherence
import Engine.Proofs.R9A.LaunchProgress
import Engine.Proofs.R9A.OlderService
import Engine.Proofs.R9A.QuietJoint
import Engine.Proofs.R9A.ReceiptProgress
import Engine.Proofs.R9A.SendEnable

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

/-- Recurring runnable windows serve the same unsent ticket once replay
and the older-attempt gate agree. A buffered input consumes one edge but
preserves the window's process, connection, and release phase. -/
theorem stableExactSendServiced (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (service : Temporal r) {limits : Limits} (cfg : (r.state 0).native.limits = some limits)
    (n id : Nat) (ticket : StartClock)
    (joint : JointLaunchAvailability r (project r input) (.send id ticket))
    (stays : ∀ m ≥ n, PendingStart (r.state m) id ticket ∧ ¬ StartNoLongerOwed r (project r input) m id ticket.key)
    (stamp : ∀ m ≥ n,
      ∃ row, (world (r.state m)).dispatch.issues ticket.key.issue = some row ∧ row.stepless = true ∧
      let intent : OpaqueModeDrain.Effect := ⟨id, .start, .a2, row.modeEpoch⟩
      ((r.state m).native.drain.rows ticket.key.issue).effects (.start, id) = some intent ∧
      (((r.state m).native.drain.ledger (timed (r.state m)) ticket.key.issue).process ≠ .crashed →
        ((r.state m).native.drain.ledger (timed (r.state m)) ticket.key.issue).activeAt row intent) ∧
      ((r.state m).native.drain.rows ticket.key.issue).receipts (.start, id) = none ∧
      ((r.state m).native.drain.rows ticket.key.issue).dispositions (.start, id) = none ∧
      ((r.state m).native.drain.rows ticket.key.issue).effects (.executionGrant, id) = none) :
    ∃ m ≥ n, StartSent r m id ticket.key := by
  have current (m : Nat) (after : n ≤ m) : (timed (r.state m)).current ticket.key :=
    Classical.byContradiction fun no => (stays m after).2 (Or.inl no)
  have keeps (m : Nat) (after : n ≤ m) : (r.state m).keepsMode (timed (r.state m)) := by
    obtain ⟨row, found, _⟩ := current m after
    exact existingIssueKeepsMode r boot m ticket.key.issue row found
  obtain ⟨retired, fromDebt, retirement⟩ := stableCurrentEventuallyPassesEpochGate r boot service.1 cfg n ticket.key current
  obtain ⟨visible, _, replay⟩ := stableCurrentEventuallyVisible r boot service.2.2.1 cfg n ticket.key current keeps
  let begin := max retired visible
  have past : n ≤ begin := Nat.le_trans fromDebt (Nat.le_max_left _ _)
  have recurs : ∀ k ≥ begin, ∃ m ≥ k, LaunchRunnable r (project r input) m (.send id ticket) := by
    intro k later
    obtain ⟨m, after, opened⟩ := releaseOffersOpenSample r boot service cfg k
    have present := stays m (Nat.le_trans past (Nat.le_trans later after))
    exact ⟨m, after, present.1, opened, present.2⟩
  have windows := joint begin recurs
  obtain ⟨m, later, done⟩ := recurringExactSendRecordsDisposition r service.1 begin id ticket (stays begin past).1.1 (by
    intro k later
    obtain ⟨window, after, ready, online, up⟩ := windows k later
    obtain ⟨j, afterWindow, _, quiet, connected, live, phase⟩ := quietJointWithRelease r window ticket.key.issue
      ((r.configurationIsImmutable window).trans cfg) online up
    have found := Nat.le_trans after afterWindow
    have since := Nat.le_trans later found
    have fromStart := Nat.le_trans past since
    have allowed := retirement j (Nat.le_trans (Nat.le_max_left retired visible) since)
    have here := replay j (Nat.le_trans (Nat.le_max_right retired visible) since)
    have openRelease : (fleet (r.state j)).startsOpen := by rw [Fleet.State.startsOpen, phase]; exact ready.2.1
    obtain ⟨row, known, a2, actual, active, unreceived, unresolved, fresh⟩ := stamp j fromStart
    obtain ⟨e, t, label, move, urgent, _⟩ := pendingTicketCanSend (r.state j) id ticket (stays j fromStart).1
      openRelease (current j fromStart) quiet (keeps j fromStart) allowed
      (fun c tracked => ⟨connected c tracked, viewedKeyPassesNewAct _ c ticket.key (here c tracked) allowed⟩)
      ⟨row, known, a2, actual, active live, unreceived, unresolved, fresh⟩
    exact ⟨j, found, e, t, label, move, urgent⟩)
  exact ⟨m, Nat.le_trans past later, done⟩

#print axioms stableExactSendServiced

end Engine.V7.Contracts.Proofs.R9A
