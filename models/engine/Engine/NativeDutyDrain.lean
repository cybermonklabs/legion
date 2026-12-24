import Engine.NativeDuties
import Engine.NativeDrain

namespace Engine.V7.NativeDutyDrain

open Engine.V6 OpaqueModeDrain
open NativeDuties (Duty world)

/-- The obligation itself is not reissued on handover. Its owed time is
saved, with the deadline of a transferred declared wait if it has one. -/
structure Debt where
  key : EscalationKey
  since : Nat
  deadline : Option Nat
  deriving DecidableEq, Repr

abbrev Address := IssueId × Nat × Duty

def source (f : TimedFleet.State) : Duty → Option Debt
  | .work id => ((world f).dispatch.obligations id).map fun d => ⟨d.key, d.since, d.deadline⟩
  | .refusal id => (f.refusalDuties id).map fun d => ⟨d.key, d.since, none⟩
  | .parent id => (f.fleet.engine.owed id).map fun d => ⟨id.parent, d.owedSince, none⟩

noncomputable def eligible (f : TimedFleet.State) (issue : IssueId) (duty : Duty) : Option Debt := by
  classical
  exact (source f duty).filter fun d =>
    decide (d.key.issue = issue ∧ f.current d.key ∧ NativeDuties.Open f d.key duty)

theorem eligibleSource {f : TimedFleet.State} {issue : IssueId} {duty : Duty} {debt : Debt}
    (found : eligible f issue duty = some debt) :
    source f duty = some debt ∧ debt.key.issue = issue ∧ f.current debt.key ∧ NativeDuties.Open f debt.key duty := by
  classical
  unfold eligible at found
  cases stored : source f duty with
  | none => simp [stored] at found
  | some d =>
    simp [stored] at found
    exact ⟨congrArg some found.1, found.2⟩

theorem eligibleOfSource {f : TimedFleet.State} {issue : IssueId} {duty : Duty} {debt : Debt}
    (stored : source f duty = some debt) (keys : debt.key.issue = issue)
    (current : f.current debt.key) (openDuty : NativeDuties.Open f debt.key duty) : eligible f issue duty = some debt := by
  unfold eligible
  rw [stored]
  simp [keys, current, openDuty]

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
  proposals : Table Address Disposition := fun _ => none
  dispositions : Table Address Disposition := fun _ => none
  inherited : Table Address (NativeDrain.Addr × Debt) := fun _ => none
  successors : Table Address Successor := fun _ => none
  growingCuts : Table (IssueId × Nat) Unit := fun _ => none

noncomputable def State.fence (s : State) (f : TimedFleet.State) (issue : IssueId) (old : Mode) (epoch : Nat)
    (grow : Bool := false) : State :=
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
        else s.readers (id, stamp, duty)
      growingCuts := if grow then put s.growingCuts (issue, epoch) (some ()) else s.growingCuts }

/-- The old decider's coverage is fixed at the fence. Late work stays in
its original source table for the installed decider. The selected control
restores the late-arrival fallback only at marked fences. -/
noncomputable def State.cut (s : State) (f : TimedFleet.State) (issue : IssueId) (old : Mode)
    (epoch : Nat) (duty : Duty) : Option Debt :=
  match old with
  | .a1 => none
  | .a2 => (s.snapshots (issue, epoch, duty)).orElse fun _ =>
      if (s.growingCuts (issue, epoch)).isSome then
        (eligible f issue duty).filter fun current =>
          !(s.inherited (issue, epoch, duty)).any (fun prior => decide (prior.2 = current))
      else none

/-- A successor created by an already-recorded opaque transfer belongs to
the target. It is not a late arrival for the old decider to transfer again. -/
def State.inherit (s : State) (f : TimedFleet.State) (issue epoch id : Nat) (old : NativeDrain.Addr) : State :=
  { s with inherited := put s.inherited (issue, epoch, .work id) ((source f (.work id)).map (old, ·)) }

theorem State.inheritedExcluded {s : State} {f : TimedFleet.State} {i epoch : Nat} {duty : Duty}
    {prior : NativeDrain.Addr} {debt : Debt}
    (missing : s.snapshots (i, epoch, duty) = none)
    (inherited : s.inherited (i, epoch, duty) = some (prior, debt))
    (stored : source f duty = some debt) : s.cut f i .a2 epoch duty = none := by
  simp only [State.cut, missing]
  change (if (s.growingCuts (i, epoch)).isSome then _ else none) = none
  split
  · rw [inherited]
    cases found : eligible f i duty with
    | none => rfl
    | some actual =>
      have equal := Option.some.inj ((eligibleSource found).1.symm.trans stored)
      subst actual
      simp
  · rfl

theorem State.frozenCut {s : State} {f : TimedFleet.State} {i epoch : Nat} {duty : Duty}
    (frozen : s.growingCuts (i, epoch) = none) :
    s.cut f i .a2 epoch duty = s.snapshots (i, epoch, duty) := by
  simp [State.cut, frozen]

private def sameClock (old now : Debt) : Prop :=
  old.key = now.key ∧ old.since = now.since ∧ old.deadline = now.deadline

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
  let address := (issue, epoch, duty)
  match disposition.conclusion with
  | .carry => { s with proposals := put s.proposals address (some disposition) }
  | .handled | .cancelled => { s with dispositions := put s.dispositions address (some disposition) }

/-- A carry is an intent until conclusion. If real handling or cancellation
has since cleared the duty, the conclusion records that instead of installing
a dead successor. Losing the source or changing mode is not clearance. -/
noncomputable def State.resolve (s : State) (f : TimedFleet.State) (issue epoch : Nat) (duty : Duty) :
    Option Disposition := by
  classical
  exact (s.dispositions (issue, epoch, duty)).orElse fun _ =>
    (s.proposals (issue, epoch, duty)).bind fun proposed =>
      if handled f duty then some { proposed with conclusion := .handled }
      else if cancelled f duty proposed.debt then some { proposed with conclusion := .cancelled }
      else match proposed.conclusion with
        | .carry => ((eligible f issue duty).filter fun current => decide (sameClock proposed.debt current)).map
            fun current => ⟨current, .carry⟩
        | _ => none

theorem State.resolveCarry {s : State} {f : TimedFleet.State} {i epoch : Nat} {duty : Duty} {debt : Debt}
    (fresh : s.dispositions (i, epoch, duty) = none)
    (proposal : s.proposals (i, epoch, duty) = some ⟨debt, .carry⟩)
    (unhandled : ¬ handled f duty) (uncancelled : ¬ cancelled f duty debt)
    (current : eligible f i duty = some debt) :
    s.resolve f i epoch duty = some ⟨debt, .carry⟩ := by
  have same : sameClock debt debt := ⟨rfl, rfl, rfl⟩
  simp [State.resolve, fresh, proposal, unhandled, uncancelled, current, same]

theorem State.resolveCancelled {s : State} {f : TimedFleet.State} {i epoch : Nat} {duty : Duty} {debt : Debt}
    (fresh : s.dispositions (i, epoch, duty) = none)
    (proposal : s.proposals (i, epoch, duty) = some ⟨debt, .carry⟩)
    (unhandled : ¬ handled f duty) (cancelled : NativeDutyDrain.cancelled f duty debt) :
    s.resolve f i epoch duty = some ⟨debt, .cancelled⟩ := by
  simp [State.resolve, fresh, proposal, unhandled, cancelled]

theorem State.resolveWithoutProposal {s : State} {f : TimedFleet.State} {i epoch : Nat} {duty : Duty}
    (fresh : s.dispositions (i, epoch, duty) = none) (noProposal : s.proposals (i, epoch, duty) = none) :
    s.resolve f i epoch duty = none := by simp [State.resolve, fresh, noProposal]

def State.covered (s : State) (f : TimedFleet.State) (issue : IssueId) (old : Mode) (epoch : Nat) : Prop :=
  match old with
  | .a1 => True
  | .a2 =>
    (∀ duty debt, s.cut f issue old epoch duty = some debt → (s.resolve f issue epoch duty).isSome) ∧
    (∀ duty record, s.proposals (issue, epoch, duty) = some record → (s.resolve f issue epoch duty).isSome)

noncomputable def State.conclude (s : State) (f : TimedFleet.State) (issue : IssueId) (old : Mode) (epoch : Nat)
    (target : Mode) (installed : Nat) : State :=
  let resolution := fun id stamp duty => match old with
    | .a1 => none
    | .a2 => s.resolve f id stamp duty
  { s with
    dispositions := fun (id, stamp, duty) =>
      if id = issue ∧ stamp = epoch then
        (s.dispositions (id, stamp, duty)).orElse fun _ => resolution id stamp duty
      else s.dispositions (id, stamp, duty)
    successors := fun (id, stamp, duty) =>
      if id = issue ∧ stamp = epoch then
        (s.successors (id, stamp, duty)).orElse fun _ =>
          (resolution id stamp duty).bind fun d => match d.conclusion with
            | .carry => some ⟨d.debt, target, installed⟩
            | _ => none
      else s.successors (id, stamp, duty) }

theorem State.concludesTypedDuty {s : State} {f : TimedFleet.State} {issue epoch installed : Nat}
    {owner : Mode} {duty : Duty} {record : Disposition}
    (noPrior : s.dispositions (issue, epoch, duty) = none)
    (noSuccessor : s.successors (issue, epoch, duty) = none)
    (resolution : s.resolve f issue epoch duty = some record) :
    let t := s.conclude f issue .a2 epoch owner installed
    t.dispositions (issue, epoch, duty) = some record ∧
    t.successors (issue, epoch, duty) = match record.conclusion with
      | .carry => some ⟨record.debt, owner, installed⟩
      | _ => none := by
  simp [State.conclude, noPrior, noSuccessor, resolution]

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
#print axioms State.frozenCut
#print axioms State.carriedClock
#print axioms State.resolveCarry
#print axioms State.resolveCancelled
#print axioms State.resolveWithoutProposal
#print axioms State.concludesTypedDuty

/-- R55 and EngineModelAudit finding 8: a refused request's duty enters the
drain with the owed time recorded at the reply, not a synthetic zero, and a
carried disposition of it keeps exactly that time and no deadline. -/
theorem refusalCarryKeepsOwedTime {s : State} {f : TimedFleet.State} {issue epoch : Nat} {old : Mode}
    {id : TimedFleet.RefusalAddress} {d : TimedFleet.RefusalDuty} {record : Disposition}
    (stored : f.refusalDuties id = some d)
    (valid : CanRecord s f issue old epoch (.refusal id) record) (carry : record.conclusion = .carry) :
    record.debt = ⟨d.key, d.since, none⟩ := by
  cases valid with
  | handled _ _ _ => cases carry
  | cancelled _ _ _ => cases carry
  | carry _ current _ openNow _ =>
    have found := (eligibleSource openNow).1
    simp [source, stored] at found
    subst found
    rfl

#print axioms refusalCarryKeepsOwedTime

end Engine.V7.NativeDutyDrain
