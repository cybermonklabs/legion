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

structure InheritedWorkerNudge where
  attempt : SessionId
  source : NativeDrain.CommittedWorker
  fence : Nat
  installed : Option Nat
  deriving DecidableEq, Repr

private def InheritedWorkerNudge.debt (worker : InheritedWorkerNudge) : Debt :=
  ⟨worker.source.clock.key, worker.source.clock.since, worker.source.clock.deadline, none⟩

private def workerStillOpen (f : TimedFleet.State) (issue owed : Nat) (worker : InheritedWorkerNudge) : Bool :=
  let w := world f
  decide (worker.debt.key.issue = issue ∧ source f (.work owed) = some worker.debt ∧
    w.dispatch.decided owed = none) &&
    (w.dispatch.issues issue).any (fun (row : Issue) =>
      letI : Decidable row.active := by unfold Issue.active; infer_instance
      decide (row.key issue = worker.debt.key ∧ row.active))

structure State where
  snapshots : Table Address Debt := fun _ => none
  readers : Table Address SessionId := fun _ => none
  proposals : Table Address Disposition := fun _ => none
  dispositions : Table Address Disposition := fun _ => none
  inherited : Table Address (NativeDrain.Addr × Debt) := fun _ => none
  successors : Table Address Successor := fun _ => none
  growingCuts : Table (IssueId × Nat) Unit := fun _ => none
  workerNudges : Table (IssueId × Nat) InheritedWorkerNudge := fun _ => none
  legacyWorkerCuts : Table Address InheritedWorkerNudge := fun _ => none

noncomputable def State.fence (s : State) (f : TimedFleet.State) (issue : IssueId) (old : Mode) (epoch : Nat)
    (grow : Bool := false) : State :=
  match old with
  | .a1 => { s with legacyWorkerCuts := fun (id, stamp, duty) =>
      if id = issue ∧ stamp = epoch then
        (s.legacyWorkerCuts (id, stamp, duty)).orElse fun _ =>
          match duty with
          | .work owed => (s.workerNudges (id, owed)).filter fun entry =>
            decide (entry.installed = some epoch) && workerStillOpen f id owed entry
          | _ => none
      else s.legacyWorkerCuts (id, stamp, duty) }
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
  have same : sameClock debt debt := ⟨rfl, rfl, rfl, fun _ eq => eq⟩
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


/-- No new legacy duty is in scope. This only returns the exact native debt
that an earlier compare-and-set installed under the legacy decider. -/
private def State.legacyWorkerResolution (s : State) (f : TimedFleet.State) (issue epoch : Nat)
    (duty : Duty) : Option Disposition :=
  match duty with
  | .work owed => (s.legacyWorkerCuts (issue, epoch, duty)).bind fun entry =>
    if s.workerNudges (issue, owed) = some entry then
      if ((world f).dispatch.decided owed).isSome then some ⟨entry.debt, .handled⟩
      else if ((world f).dispatch.issues issue).any (fun row =>
        decide (row.key issue ≠ entry.debt.key ∨ row.closed = some entry.debt.key) ||
        row.stopped.any (fun stop => decide (stop.stopped = entry.debt.key))) then
        some ⟨entry.debt, .cancelled⟩
      else if workerStillOpen f issue owed entry then some ⟨entry.debt, .carry⟩ else none
    else none
  | _ => none

def State.covered (s : State) (f : TimedFleet.State) (issue : IssueId) (old : Mode) (epoch : Nat) : Prop :=
  match old with
  | .a1 => ∀ duty entry, s.legacyWorkerCuts (issue, epoch, duty) = some entry →
      (s.legacyWorkerResolution f issue epoch duty).isSome
  | .a2 =>
    (∀ duty debt, s.cut f issue old epoch duty = some debt → (s.resolve f issue epoch duty).isSome) ∧
    (∀ duty record, s.proposals (issue, epoch, duty) = some record → (s.resolve f issue epoch duty).isSome)

noncomputable def State.conclude (s : State) (f : TimedFleet.State) (issue : IssueId) (old : Mode) (epoch : Nat)
    (target : Mode) (installed : Nat) : State :=
  let resolution := fun id stamp duty => match old with
    | .a1 => s.legacyWorkerResolution f id stamp duty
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

def State.seedWorkerNudge (s : State) (issue attempt owed fence : Nat)
    (worker : NativeDrain.CommittedWorker) : State :=
  match worker.nudge with
  | none => s
  | some _ => { s with workerNudges := put s.workerNudges (issue, owed) (some ⟨attempt, worker, fence, none⟩) }

/-- Called only by an installing compare-and-set. The first installation
uses the originating fence. A later installation requires the actual typed
carry in the just-written successor ledger. -/
def State.installWorkerNudges (before after : State) (f : TimedFleet.State)
    (issue fence installed : Nat) : State :=
  { after with workerNudges := fun (i, owed) =>
    if i ≠ issue then before.workerNudges (i, owed) else
    (before.workerNudges (i, owed)).bind fun entry =>
      let duty := Duty.work owed
      let key := entry.source.clock.key
      let address := (i, fence - 1, duty)
      let exactDebt : Debt := ⟨key, entry.source.clock.since, entry.source.clock.deadline, none⟩
      let ended := (after.dispositions address).any fun d => decide (d.conclusion = .cancelled)
      let carried := (after.successors address).any fun d => decide (d.debt = exactDebt ∧ d.epoch = installed)
      let spent := ((world f).daemon.nudged owed).isSome || ((world f).dispatch.decided owed).isSome || ended
      let original := decide (entry.installed = none ∧ entry.fence = fence)
      let onward := decide (entry.installed = some (fence - 1)) && carried && (before.successors address).isNone
      let sameClock := decide (source f duty = some exactDebt ∧ key.issue = issue)
      if spent then none
      else if sameClock && (original || onward) then
        Option.some { entry with installed := some installed }
      else some entry }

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

end Engine.V7.NativeDutyDrain
