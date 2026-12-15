import Cores.Sessions.Faults.Common

/-!
# Planted fault L8: a suspension holds the slot with nobody told

Today's rule (`SuspendSource.Holds`, `supervise/machine.go`): a suspension by the controller or the
operator holds until a resume, and the claim keeps its slot. `stepL8` puts it back: an issue moved
to backlog keeps its admission and opens no park, so nothing saves its work and its allocation is
never given back. The sequence refutes `slot_holders_justified`; the unchanged step on the same
sequence keeps it.
-/

namespace Sessions.Faults.L8

def suspend (s : State) (e : Event) (r : State × List Effect) : State × List Effect :=
  match s.issue? e.issueFacts.issue with
  | some before =>
    if e.kind == EventIssueFacts && e.issueFacts.status == Backlog && before.status == Workflow then
      ({ r.1 with issues := r.1.issues.map fun i =>
          if i.key == before.key then { i with admission := before.admission, op := {} } else i }, r.2)
    else r
  | none => r

def stepL8 : StepFn := fun l s e => suspend s e (step l s e)

def prefix_ : List Event := [issueIn 1 "I" Workflow 1, admit 2 "I" 7, want 3 "w" "I" stepWant]

def suspended : Event := issueIn 4 "I" Backlog 1

theorem refutes : ¬ SlotHoldersJustified stepL8 := by
  intro h
  have h1 := (h.2 lf _ suspended (reach_of_events stepL8 lf prefix_)).1
  revert h1
  decide +kernel

/-- The unchanged step on the same sequence: the backlog issue keeps only its park's allocation. -/
theorem valid : ((step lf (runState step lf {} prefix_) suspended).1.issues.all fun i =>
    i.status != Backlog || backlogSlotJustified i) = true := by
  decide +kernel

/-- info: 'Sessions.Faults.L8.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

/-- info: 'Sessions.Faults.L8.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end Sessions.Faults.L8
