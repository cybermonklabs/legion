import Engine.NativeDuties
import Engine.NativeDrain

namespace Engine.V7.NativeDutyDrain

open Engine.V6 OpaqueModeDrain
open NativeDuties (Duty world)

/-- The obligation itself is not reissued on handover. Its entire source
clock is saved, together with the prior durable nudge if there was one. -/
structure Debt where
  key : EscalationKey
  since : Nat
  deadline : Nat
  nudged : Option Nat
  deriving DecidableEq, Repr

abbrev Address := IssueId × Nat × Duty

def source (f : TimedFleet.State) : Duty → Option Debt
  | .work id => ((world f).dispatch.obligations id).map fun d =>
      ⟨d.key, d.since, d.deadline, (world f).daemon.nudged id⟩
  | .refusal id => (f.refusalDuties id).map fun d => ⟨d.key, 0, d.nextBy, none⟩
  | .parent id => (f.fleet.engine.owed id).map fun d => ⟨id.parent, d.owedSince, d.deadline, none⟩

noncomputable def eligible (f : TimedFleet.State) (issue : IssueId) (duty : Duty) : Option Debt := by
  classical
  exact (source f duty).filter fun d => decide (d.key.issue = issue ∧ NativeDuties.Open f d.key duty)

theorem eligibleSource {f : TimedFleet.State} {issue : IssueId} {duty : Duty} {debt : Debt}
    (found : eligible f issue duty = some debt) :
    source f duty = some debt ∧ debt.key.issue = issue ∧ NativeDuties.Open f debt.key duty := by
  classical
  unfold eligible at found
  cases stored : source f duty with
  | none => simp [stored] at found
  | some d =>
    simp [stored] at found
    exact ⟨congrArg some found.1, found.2⟩

theorem eligibleOfSource {f : TimedFleet.State} {issue : IssueId} {duty : Duty} {debt : Debt}
    (stored : source f duty = some debt) (keys : debt.key.issue = issue)
    (openDuty : NativeDuties.Open f debt.key duty) : eligible f issue duty = some debt := by
  unfold eligible
  rw [stored]
  simp [keys, openDuty]

inductive Conclusion where
  | handled | cancelled | carry
  deriving DecidableEq, Repr

structure Disposition where
  debt : Debt
  conclusion : Conclusion
  deriving DecidableEq, Repr

structure Successor where
  debt : Debt
  owner : Mode
  epoch : Nat
  deriving DecidableEq, Repr

structure State where
  snapshots : Table Address Debt := fun _ => none
  readers : Table Address SessionId := fun _ => none
  dispositions : Table Address Disposition := fun _ => none
  inherited : Table Address (NativeDrain.Addr × Debt) := fun _ => none
  successors : Table Address Successor := fun _ => none

noncomputable def State.fence (s : State) (f : TimedFleet.State) (issue : IssueId) (old : Mode) (epoch : Nat) : State :=
  match old with
  | .a1 => s
  | .a2 => { s with
      snapshots := fun (id, stamp, duty) =>
        if id = issue ∧ stamp = epoch then
          (eligible f issue duty).orElse fun _ => s.snapshots (id, stamp, duty)
        else s.snapshots (id, stamp, duty)
      readers := fun (id, stamp, duty) =>
        if id = issue ∧ stamp = epoch then
          ((eligible f issue duty).bind fun d => (world f).daemon.architectAuthority d.key).orElse
            fun _ => s.readers (id, stamp, duty)
        else s.readers (id, stamp, duty) }

/-- Work arriving during a drain stays in the original durable source table;
conclusion examines both the fence snapshot and those late arrivals. -/
noncomputable def State.cut (s : State) (f : TimedFleet.State) (issue : IssueId) (old : Mode)
    (epoch : Nat) (duty : Duty) : Option Debt :=
  match old with
  | .a1 => none
  | .a2 => (s.snapshots (issue, epoch, duty)).orElse fun _ =>
      (eligible f issue duty).filter fun current =>
        !(s.inherited (issue, epoch, duty)).any (fun prior => decide (prior.2 = current))

/-- A successor created by an already-recorded opaque transfer belongs to
the target. It is not a late arrival for the old decider to transfer again. -/
def State.inherit (s : State) (f : TimedFleet.State) (issue epoch id : Nat) (old : NativeDrain.Addr) : State :=
  { s with inherited := put s.inherited (issue, epoch, .work id) ((source f (.work id)).map (old, ·)) }

theorem State.inheritedExcluded {s : State} {f : TimedFleet.State} {i epoch : Nat} {duty : Duty}
    {prior : NativeDrain.Addr} {debt : Debt}
    (missing : s.snapshots (i, epoch, duty) = none)
    (inherited : s.inherited (i, epoch, duty) = some (prior, debt))
    (stored : source f duty = some debt) : s.cut f i .a2 epoch duty = none := by
  unfold State.cut
  rw [missing, inherited]
  cases found : eligible f i duty with
  | none => rfl
  | some actual =>
    have equal := Option.some.inj ((eligibleSource found).1.symm.trans stored)
    subst actual
    simp

private def sameClock (old now : Debt) : Prop :=
  old.key = now.key ∧ old.since = now.since ∧ old.deadline = now.deadline ∧
    (∀ stamp, old.nudged = some stamp → now.nudged = some stamp)

private def invalidated (f : TimedFleet.State) (key : EscalationKey) : Prop :=
  ∃ row, (world f).dispatch.issues key.issue = some row ∧
    (key ≠ row.key key.issue ∨ row.closed = some key ∨ ∃ stopped, row.stopped = some stopped ∧ stopped.stopped = key)

private def handled (f : TimedFleet.State) : Duty → Prop
  | .work id => (world f).dispatch.decided id ≠ none
  | .refusal id => f.refusalDecisions id ≠ none
  | .parent id => f.fleet.engine.decisions id ≠ none

private def cancelled (f : TimedFleet.State) (duty : Duty) (debt : Debt) : Prop :=
  invalidated f debt.key ∨ match duty with
    | .parent id => f.fleet.engine.cancelledChoices id ≠ none
    | _ => False

/-- Cancellation cannot be justified by a mode fence on its own. Carry
requires the still-open same source and preserves its original clock. -/
inductive CanRecord (s : State) (f : TimedFleet.State) (issue : IssueId) (old : Mode)
    (epoch : Nat) (duty : Duty) : Disposition → Prop where
  | handled (debt : Debt) (found : s.cut f issue old epoch duty = some debt)
      (done : NativeDutyDrain.handled f duty) : CanRecord s f issue old epoch duty ⟨debt, .handled⟩
  | cancelled (debt : Debt) (found : s.cut f issue old epoch duty = some debt)
      (authorized : NativeDutyDrain.cancelled f duty debt) : CanRecord s f issue old epoch duty ⟨debt, .cancelled⟩
  | carry (debt current : Debt) (found : s.cut f issue old epoch duty = some debt)
      (openNow : eligible f issue duty = some current) (clock : sameClock debt current) :
      CanRecord s f issue old epoch duty ⟨current, .carry⟩

def State.record (s : State) (issue : IssueId) (epoch : Nat) (duty : Duty) (disposition : Disposition) : State :=
  { s with dispositions := put s.dispositions (issue, epoch, duty) (some disposition) }

/-- The actual issue switch checks coverage and rechecks the carried source;
a detached record is not an executable successor. -/
def State.covered (s : State) (f : TimedFleet.State) (issue : IssueId) (old : Mode) (epoch : Nat) : Prop :=
  ∀ duty debt, s.cut f issue old epoch duty = some debt →
    ∃ record, s.dispositions (issue, epoch, duty) = some record ∧ CanRecord s f issue old epoch duty record

noncomputable def State.conclude (s : State) (issue : IssueId) (old : Mode) (epoch : Nat)
    (target : Mode) (installed : Nat) : State :=
  match old with
  | .a1 => s
  | .a2 => { s with successors := fun (id, stamp, duty) =>
      if id = issue ∧ stamp = epoch then
        ((s.dispositions (id, stamp, duty)).bind fun d => match d.conclusion with
          | .carry => some ⟨d.debt, target, installed⟩
          | _ => none).orElse fun _ => s.successors (id, stamp, duty)
      else s.successors (id, stamp, duty) }

theorem State.carriedClock {s : State} {f issue old epoch duty record}
    (valid : CanRecord s f issue old epoch duty record) (carry : record.conclusion = .carry) :
    ∃ oldDebt, s.cut f issue old epoch duty = some oldDebt ∧
      eligible f issue duty = some record.debt ∧ sameClock oldDebt record.debt := by
  cases valid
  · cases carry
  · cases carry
  · exact ⟨_, by assumption, by assumption, by assumption⟩

#print axioms eligibleSource
#print axioms eligibleOfSource
#print axioms State.inheritedExcluded
#print axioms State.carriedClock

end Engine.V7.NativeDutyDrain
