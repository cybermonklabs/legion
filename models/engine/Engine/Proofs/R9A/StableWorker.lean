import Engine.Proofs.R9A.AttemptDebt
import Engine.Proofs.R9A.CursorCoherence
import Engine.Proofs.R9A.LaunchProgress
import Engine.Proofs.R9A.LaunchStampFrame
import Engine.Proofs.R9A.OlderService
import Engine.Proofs.R9A.QuietJoint
import Engine.Proofs.R9A.ReceiptProgress
import Engine.Proofs.R9A.SlotFrame
import Engine.Proofs.R9A.WorkerEnable

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

/-- If the exact worker's debt remains open, release service repeatedly
makes it runnable. Its joint availability then supplies real legal edges
for this same worker ID, not an existentially chosen replacement. -/
theorem stableWorkerSubmits (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (service : Temporal r) {limits : Limits} (cfg : (r.state 0).native.limits = some limits)
    (n id : Nat) (key : EscalationKey) (joint : JointLaunchAvailability r (project r input) (.worker key id))
    (stable : ∀ m ≥ n, WorkerOwed (r.state m) key id) :
    ∃ m ≥ n, ∃ ticket, ticket.key = key ∧ ticket.role = .worker ∧ SubmittedStart r (project r input) m id ticket := by
  have current (m : Nat) (after : n ≤ m) : (timed (r.state m)).current key := (stable m after).1
  have keeps (m : Nat) (after : n ≤ m) : (r.state m).keepsMode (timed (r.state m)) := by
    obtain ⟨row, found, _⟩ := current m after
    exact existingIssueKeepsMode r boot m key.issue row found
  obtain ⟨retired, afterRetired, epochGate⟩ := stableCurrentEventuallyPassesEpochGate r boot service.1 cfg n key current
  obtain ⟨visible, _, cursorGate⟩ := stableCurrentEventuallyVisible r boot service.2.2.1 cfg n key current keeps
  let begin := max retired visible
  have later : n ≤ begin := Nat.le_trans afterRetired (Nat.le_max_left _ _)
  have repeats : ∀ k ≥ begin, ∃ m ≥ k, LaunchRunnable r (project r input) m (.worker key id) := by
    intro k after
    obtain ⟨m, past, opens⟩ := releaseOffersOpenSample r boot service cfg k
    exact ⟨m, past, stable m (Nat.le_trans later (Nat.le_trans after past)), opens⟩
  have windows := joint begin repeats
  obtain ⟨m, served, ticket, keyed, role, written⟩ := recurringWorkerLaunchSubmits r input service.1 cfg begin id key (by
    intro k after
    obtain ⟨window, lower, runnable, online, up⟩ := windows k after
    obtain ⟨j, afterWindow, _, quiet, connected, live, release⟩ := quietJointWithRelease r window key.issue
      ((r.configurationIsImmutable window).trans cfg) online up
    have past := Nat.le_trans lower afterWindow
    have since := Nat.le_trans after past
    have sinceDebt := Nat.le_trans later since
    have owed := stable j sinceDebt
    have openGate : (fleet (r.state j)).startsOpen := by rw [Fleet.State.startsOpen, release]; exact runnable.2
    have allowed := epochGate j (Nat.le_trans (Nat.le_max_left retired visible) since)
    have read := cursorGate j (Nat.le_trans (Nat.le_max_right retired visible) since)
    have noTicket := vacantAttemptHasNoTicket r boot j id owed.2.2.1
    obtain ⟨_, noResult⟩ := unusedTicketHasNoAttemptOrResult r boot j id noTicket
    have noSent := unusedTicketNeverSent r boot j id noTicket
    have noStamp := (unusedLaunchAddresses r boot j key.issue id).1 noTicket
    obtain ⟨res, held, scoped, _⟩ := owed.2.1
    have slot : key.issue ∈ (world (r.state j)).daemon.slots := by
      rw [show (fleet (r.state j)).slotsAgree from bootedSlotsAgree r boot j]
      exact List.mem_map.mpr ⟨res, held, congrArg EscalationKey.issue scoped⟩
    obtain ⟨event, next, label, actual, urgency, _⟩ := owedWorkerCanAuthor (r.state j) key id owed openGate slot
      noTicket noResult noSent quiet (keeps j sinceDebt) allowed
      (fun cursor tracked => ⟨connected cursor tracked, viewedKeyPassesNewAct _ cursor key (read cursor tracked) allowed⟩)
      live noStamp
    exact ⟨j, past, event, next, label, actual, urgency⟩)
  exact ⟨m, Nat.le_trans later served, ticket, keyed, role, written⟩

#print axioms stableWorkerSubmits

end Engine.V7.Contracts.Proofs.R9A
