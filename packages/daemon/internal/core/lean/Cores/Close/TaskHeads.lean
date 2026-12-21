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

#print axioms no_close_over_unproved
#print axioms NoCloseOverUnproved
#print axioms closeOnChecks
#print axioms unmergedTaskHeads
#print axioms headOnDefault
#print axioms Head.complete
#print axioms instBEqHead
#print axioms filter_not_empty_of_mem
#print axioms List.filter
#print axioms List.mem_filter
#print axioms String.decEq
#print axioms Array.instDecidableEq
#print axioms Array.instDecidableEqImpl
#print axioms Int.decLt

private def bytesEqual (a b : String) : Bool :=
  a.toUTF8.data.toList == b.toUTF8.data.toList

#print axioms bytesEqual
#print axioms String.utf8ByteSize

open Lean in
run_cmd do
  let env := (← getEnv).setExporting false
  let mut here := ``no_close_over_unproved
  let mut seen := #[here]
  for _ in [:40] do
    if here == ``Classical.choice then break
    let some info := env.find? here | break
    let mut next := none
    for used in info.getUsedConstantsAsSet.toArray do
      if !seen.contains used && (← collectAxioms used).contains ``Classical.choice then
        next := some used
        break
    let some n := next | break
    here := n
    seen := seen.push n
  logInfo m!"Choice dependency: {seen}"

-- Lean's test allows the standard axioms. This proof additionally excludes classical choice.
open Lean in
run_cmd do
  for used in ← collectAxioms ``no_close_over_unproved do
    unless used == ``propext || used == ``Quot.sound do
      throwError "the close guard uses an unexpected axiom: {used}"

end Close.TaskHeads
