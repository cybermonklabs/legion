import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6
open OpaqueModeDrain (Mode)

/-- Process crashes do not themselves end a mode window. Its phase, epoch, and
recorded disposition (if any) are the facts a pending request needs. -/
def SameTerminalWindow (s t : NativeDrain.State) (f g : TimedFleet.State) (i : IssueId)
    (address : NativeDrain.Addr) : Prop :=
  (t.ledger g i).phase = (s.ledger f i).phase ∧
  (t.ledger g i).epoch = (s.ledger f i).epoch ∧
  (t.rows i).dispositions address = (s.rows i).dispositions address

private theorem activeNotDraining {s : NativeDrain.State} {f : TimedFleet.State} {i : IssueId} {mode : Mode}
    (active : (s.ledger f i).phase = .active mode) (draining : NativeDrain.InDrain s f i) : False := by
  obtain ⟨_, old, next, phase⟩ := draining
  rw [active] at phase
  cases phase

private theorem controlProcessDoesNotChangeWindow (s : NativeDrain.State) (f : TimedFleet.State)
    (i : IssueId) (address : NativeDrain.Addr) (process : OpaqueModeDrain.Process) :
    SameTerminalWindow s
      (s.setControl i { (s.ledger f i).toControl with process }) f f i address := by
  simp [SameTerminalWindow, NativeDrain.State.setControl, NativeDrain.State.ledger, put]

/-- For an ordinary fleet edge, stable issue mode fields and native control
rows are enough to keep the pending request's mode window. -/
theorem ordinaryWindow {s t : NativeDrain.State} {f g : TimedFleet.State} {i : IssueId}
    {before after : Issue} (address : NativeDrain.Addr)
    (seen : (NativeDrain.world f).dispatch.issues i = some before)
    (stored : (NativeDrain.world g).dispatch.issues i = some after)
    (epoch : after.modeEpoch = before.modeEpoch) (mode : NativeDrain.issueMode after = NativeDrain.issueMode before)
    (control : t.control i = s.control i)
    (disposition : (t.rows i).dispositions address = (s.rows i).dispositions address) :
    SameTerminalWindow s t f g i address := by
  have sameControl : (t.ledger g i).toControl = (s.ledger f i).toControl := by
    simp [NativeDrain.State.ledger, control, seen, stored, epoch, mode]
  exact ⟨congrArg NativeDrain.Control.phase sameControl, congrArg NativeDrain.Control.epoch sameControl, disposition⟩

/-- A cutover handler for another issue cannot alter the selected issue's
control, dispositions, or canonical issue row. -/
theorem nativeCutoverFramesOtherIssue {s t : NativeDrain.State} {f g : TimedFleet.State} {p e owner i}
    (move : NativeDrain.Step s f p e t g) (scope : e.cutoverIssue = some owner) (other : i ≠ owner) :
    t.ledger g i = s.ledger f i ∧
      (NativeDrain.world g).dispatch.issues i = (NativeDrain.world f).dispatch.issues i := by
  cases move <;> cases scope <;>
    simp only [NativeDrain.State.ledger, NativeDrain.State.setControl, NativeDrain.State.setRows,
      NativeDrain.State.handoverGrants, NativeDrain.State.freezeWorkers,
      NativeDrain.reflect, NativeDrain.retireStart, NativeDrain.writeObligation,
      NativeDrain.world, put, ite_eq_right other, and_self]
  unfold NativeDrain.writeWorkerRedecision
  split <;> exact ⟨rfl, rfl⟩

private theorem reflectedRow (f : TimedFleet.State) (i : IssueId) (x : Issue) (mode : Mode) (epoch : Nat) :
    (NativeDrain.world (NativeDrain.reflect f i x mode epoch)).dispatch.issues i =
      some { x with stepless := decide (mode = .a2), modeEpoch := epoch } := by
  simp [NativeDrain.reflect, NativeDrain.world, put]

/-- Native cutover for this issue cannot change its active request window
within the same issue-mode epoch. A fence advances the epoch; dispositions
require a drain; a crash or boot changes only the process. -/
theorem nativeOwnerKeepsActiveWindow {s t : NativeDrain.State} {f g : TimedFleet.State} {p e i}
    (move : NativeDrain.Step s f p e t g) (own : e.cutoverIssue = some i)
    (address : NativeDrain.Addr) (mode : Mode)
    (active : (s.ledger f i).phase = .active mode)
    {before after : Issue}
    (seen : (NativeDrain.world f).dispatch.issues i = some before)
    (later : (NativeDrain.world g).dispatch.issues i = some after)
    (sameEpoch : after.modeEpoch = before.modeEpoch) :
    SameTerminalWindow s t f g i address ∧ NativeDrain.issueMode after = NativeDrain.issueMode before := by
  cases move with
  | fleet => cases own
  | fence =>
    expose_names
    have exactIssue := Option.some.inj own
    subst i
    have oldEq : x = before := Option.some.inj (found.symm.trans seen)
    subst before
    have newEq := Option.some.inj (later.symm.trans (reflectedRow _ _ _ _ _))
    rw [newEq] at sameEpoch
    have impossible : x.modeEpoch + 1 = x.modeEpoch := sameEpoch
    omega
  | authorizeStartCancellation =>
    expose_names
    have exactIssue := Option.some.inj own
    subst i
    exact (activeNotDraining active draining).elim
  | cancelStart =>
    expose_names
    have exactIssue := Option.some.inj own
    subst i
    exact (activeNotDraining active draining).elim
  | cancelWorkerReservation =>
    expose_names
    cases Option.some.inj own
    obtain ⟨_, _, draining⟩ := allowed.1.2
    exact (activeNotDraining active draining).elim
  | cancel =>
    expose_names
    have exactIssue := Option.some.inj own
    subst i
    exact (activeNotDraining active draining).elim
  | complete =>
    expose_names
    have exactIssue := Option.some.inj own
    subst i
    exact (activeNotDraining active draining).elim
  | transfer =>
    expose_names
    have exactIssue := Option.some.inj own
    subst i
    exact (activeNotDraining active draining).elim
  | finishSwitch =>
    expose_names
    have exactIssue := Option.some.inj own
    subst i
    rw [active] at draining
    cases draining
  | abortSwitch =>
    expose_names
    have exactIssue := Option.some.inj own
    subst i
    rw [active] at draining
    cases draining
  | crash =>
    have exactIssue := Option.some.inj own
    subst i
    have eq := Option.some.inj (later.symm.trans seen)
    subst after
    exact ⟨controlProcessDoesNotChangeWindow _ _ _ _ .crashed, rfl⟩
  | boot =>
    have exactIssue := Option.some.inj own
    subst i
    have eq := Option.some.inj (later.symm.trans seen)
    subst after
    exact ⟨controlProcessDoesNotChangeWindow _ _ _ _ .recovered, rfl⟩

#print axioms nativeOwnerKeepsActiveWindow

end Engine.V7.Contracts.Proofs.R9
