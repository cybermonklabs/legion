/-!
# Open task heads at the automatic close gate

This is the added term of `record.CloseWaitOf`, not a model of how the engine counts its
other checks, selects pull requests, ends tasks or writes an issue's status. Here all other
close terms are already satisfied. There is no manual close or next-change policy in this model.

At this boundary Go has selected each current-plan task's own pull request; only open pull
requests enter `openTaskHeads`. Go parses repositories, maps configured renames to their
targets and lowercases them before constructing the tuples. A lookup failure supplies no
positive evidence. The model compares normalized repository strings, heads and branches
exactly; it does not model repository parsing or the remote ancestry query.
-/

namespace Close.TaskHeads

structure Head where
  task : String
  repo : String
  number : Int
  head : String
  defaultBranch : String
  deriving BEq, DecidableEq, Repr

/-- A successfully decoded check read. Failure, missing data and invalid JSON are absent reads.
The list represents only successful, positive ancestry results, not generic tester passes. -/
structure PositiveRead where
  issue : String
  generation : Nat
  readAt : Int
  headsOnDefault : List Head

structure Facts where
  issue : String
  generation : Nat
  entered : Int
  openTaskHeads : List Head
  read : Option PositiveRead

def Head.complete (h : Head) : Bool :=
  h.task != "" && h.repo != "" && decide (h.number > 0) && h.head != "" && h.defaultBranch != ""

/-- A current read must carry positive ancestry for the exact selected open head. -/
def headOnDefault (f : Facts) (h : Head) : Bool :=
  match f.read with
  | none => false
  | some r =>
    h.complete && f.issue != "" && r.issue == f.issue &&
      f.generation != 0 && r.generation == f.generation && decide (r.readAt > f.entered) &&
      r.headsOnDefault.contains h

def unmergedTaskHeads (f : Facts) : List Head :=
  f.openTaskHeads.filter fun h => !(headOnDefault f h)

/-- Whether this term permits closing, assuming the other close terms permit it. -/
def closeOnChecks (f : Facts) : Bool := (unmergedTaskHeads f).isEmpty

def NoCloseOverUnproved (judge : Facts → Bool) : Prop :=
  ∀ f h, h ∈ f.openTaskHeads → headOnDefault f h = false → judge f = false

private theorem isEmpty_false_of_mem {h : Head} {hs : List Head} (member : h ∈ hs) :
    hs.isEmpty = false := by
  cases member <;> rfl

theorem no_close_over_unproved : NoCloseOverUnproved closeOnChecks := by
  intro f h opened missing
  have held : h ∈ unmergedTaskHeads f :=
    List.mem_filter.mpr ⟨opened, congrArg Bool.not missing⟩
  exact isEmpty_false_of_mem held

/-- info: 'Close.TaskHeads.no_close_over_unproved' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms no_close_over_unproved

end Close.TaskHeads
