import Lean.Elab.BuiltinEvalCommand
import Lean.Util.CollectAxioms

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
  deriving DecidableEq, Repr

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

private def sameText (a b : String) : Bool :=
  @decide (a = b) (String.decEq a b)

-- The derived Boolean equality for Int selects a linear-order package with classical
-- proofs. Head identity needs only its constructive equality decision.
private def Head.matches (a b : Head) : Bool :=
  sameText a.task b.task && sameText a.repo b.repo &&
    @decide (a.number = b.number) (Int.decEq a.number b.number) &&
    sameText a.head b.head && sameText a.defaultBranch b.defaultBranch

/-- A current read must carry positive ancestry for the exact selected open head. -/
def headOnDefault (f : Facts) (h : Head) : Bool :=
  match f.read with
  | none => false
  | some r =>
    h.complete && !sameText f.issue "" && sameText r.issue f.issue &&
      !Nat.beq f.generation 0 && Nat.beq r.generation f.generation && decide (r.readAt > f.entered) &&
      r.headsOnDefault.any (Head.matches h)

def unmergedTaskHeads (f : Facts) : List Head :=
  f.openTaskHeads.filter fun h => !(headOnDefault f h)

/-- Whether this term permits closing, assuming the other close terms permit it. -/
def closeOnChecks (f : Facts) : Bool := (unmergedTaskHeads f).isEmpty

def NoCloseOverUnproved (judge : Facts → Bool) : Prop :=
  ∀ f h, h ∈ f.openTaskHeads → headOnDefault f h = false → judge f = false

private theorem filter_not_empty_of_mem {p : Head → Bool} {h : Head} {hs : List Head}
    (member : h ∈ hs) (kept : p h = true) : (hs.filter p).isEmpty = false := by
  induction member with
  | head _ => rw [List.filter, kept]; rfl
  | tail x _ ih =>
    cases hx : p x with
    | false => simpa only [List.filter, hx] using ih
    | true => rw [List.filter, hx]; rfl

theorem no_close_over_unproved : NoCloseOverUnproved closeOnChecks := by
  intro f h opened missing
  exact filter_not_empty_of_mem (p := fun x => !(headOnDefault f x))
    opened (congrArg Bool.not missing)

-- Lean's test allows the standard axioms. This proof additionally excludes classical choice.
open Lean in
run_cmd do
  for used in ← collectAxioms ``no_close_over_unproved do
    unless used == ``propext || used == ``Quot.sound do
      throwError "the close guard uses an unexpected axiom: {used}"

end Close.TaskHeads
