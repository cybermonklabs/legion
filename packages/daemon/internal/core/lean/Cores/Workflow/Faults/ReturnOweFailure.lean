import Cores.Workflow.ProofsReturn

namespace Workflow.Faults.ReturnOweFailure

open Workflow

def failedWhy : FailedInput := { (default : FailedInput) with input := "a" }

def omitFailure (effects : List Effect) (_ : Nat) (_ : String) (_ : Int64) (_ : FailedInput) : List Effect := effects

def firstOwe (start : Nat) (id : String) (place : Int64) : List Effect → Nat → Option Nat
  | [], _ => none
  | e :: es, i =>
    if i ≥ start && e.kind == EffectOweTask && e.owe.task == id && e.owe.place == place then some i
    else firstOwe start id place es (i + 1)

def markFirst (effects : List Effect) (start : Nat) (id : String) (place : Int64) (why : FailedInput) :
    List Effect :=
  match firstOwe start id place effects 0 with
  | none => effects
  | some i => effects.set i { effects.getD i default with owe.failed := why }

def ignoreFrom (effects : List Effect) (_ : Nat) (id : String) (place : Int64) (why : FailedInput) : List Effect :=
  oweFailedFrom effects 0 id place why

/-- The planted fault, the copy's placement before Go's 977ea3c3: the failure goes on the last start of `id` from `from`
on, at any place, so where the entry starts a group of joined steps it goes on the last member's start. -/
def markLast (effects : List Effect) («from» : Nat) (id : String) (_ : Int64) (why : FailedInput) : List Effect :=
  Id.run do
  let mut found : Option Nat := none
  let mut i := 0
  for e in effects do
    if i >= «from» && (e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id then
      found := some i
    i := i + 1
  match found with
  | none => return effects
  | some at_ => return effects.set at_ { effects.getD at_ default with owe.failed := why }

/-- The entry of a group of joined steps at places 1 and 2, the implementation at 1: a start of `a` at each. -/
def owe1 : Effect := { returnedOwe "a" with owe.place := 1 }
def owe2 : Effect := { returnedOwe "a" with owe.place := 2 }
def groupOwes : List Effect := [owe1, owe2]

theorem witness :
    oweFailedFrom [returnedOwe "a"] 0 "a" 0 failedWhy =
      [returnedOwe "a"].set 0 { returnedOwe "a" with owe.failed := failedWhy } ∧
    oweFailedFrom [returnedOwe "a", returnedOwe "a"] 0 "a" 0 failedWhy =
      [returnedOwe "a", returnedOwe "a"].set 1 { returnedOwe "a" with owe.failed := failedWhy } ∧
    oweFailedFrom [returnedOwe "a"] 1 "a" 0 failedWhy = [returnedOwe "a"] ∧
    oweFailedFrom groupOwes 0 "a" 1 failedWhy = groupOwes.set 0 { owe1 with owe.failed := failedWhy } := by
  decide +kernel

theorem omits : omitFailure [returnedOwe "a"] 0 "a" 0 failedWhy ≠
    [returnedOwe "a"].set 0 { returnedOwe "a" with owe.failed := failedWhy } := by
  decide +kernel

theorem refutes : ¬ LastReturnedOwe omitFailure := fun h =>
  omits ((h [returnedOwe "a"] 0 "a" 0 failedWhy).2 0 (returnedOwe "a") (Nat.le_refl 0) rfl (Or.inl rfl) rfl rfl
    fun j hj ho => by
    have hlt := ho.lt
    simp only [List.length_singleton] at hlt
    omega)

theorem marks_first : markFirst [returnedOwe "a", returnedOwe "a"] 0 "a" 0 failedWhy ≠
    [returnedOwe "a", returnedOwe "a"].set 1 { returnedOwe "a" with owe.failed := failedWhy } := by
  decide +kernel

theorem refutes_first : ¬ LastReturnedOwe markFirst := fun h =>
  marks_first ((h [returnedOwe "a", returnedOwe "a"] 0 "a" 0 failedWhy).2 1 (returnedOwe "a") (Nat.zero_le 1)
    rfl (Or.inl rfl) rfl rfl fun j hj ho => by
      have hlt := ho.lt
      simp only [List.length_cons, List.length_nil] at hlt
      omega)

theorem ignores_from : ignoreFrom [returnedOwe "a"] 1 "a" 0 failedWhy ≠ [returnedOwe "a"] := by
  decide +kernel

theorem refutes_from : ¬ LastReturnedOwe ignoreFrom := fun h =>
  ignores_from ((h [returnedOwe "a"] 1 "a" 0 failedWhy).1 fun i ho => by
    have hge := ho.1
    have hlt := ho.lt
    simp only [List.length_singleton] at hlt
    omega)

/-- The old placement puts the failure on the checker's start at 2, the entry's last, not the implementer's at 1. -/
theorem marks_last : markLast groupOwes 0 "a" 1 failedWhy ≠ groupOwes.set 0 { owe1 with owe.failed := failedWhy } := by
  decide +kernel

/-- **The planted fault is refuted**: the placement before Go's 977ea3c3 is no `LastReturnedOwe`. The start of `a` at
1 is the last at 1, since the one at 2 is at another place, yet the old placement marks the one at 2. -/
theorem refutes_last : ¬ LastReturnedOwe markLast := fun h =>
  marks_last ((h groupOwes 0 "a" 1 failedWhy).2 0 owe1 (Nat.le_refl 0) rfl (Or.inl rfl) rfl rfl
    fun j hj ho => by
      have hlt := ho.lt
      simp only [groupOwes, List.length_cons, List.length_nil] at hlt
      obtain ⟨-, e, he, -, -, hp⟩ := ho
      have hj1 : j = 1 := by omega
      subst hj1
      rw [show groupOwes[1]? = some owe2 from rfl] at he
      obtain rfl := Option.some.inj he
      exact absurd hp (by decide))

/-- info: 'Workflow.Faults.ReturnOweFailure.witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms witness

/-- info: 'Workflow.Faults.ReturnOweFailure.refutes' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms refutes

/-- info: 'Workflow.Faults.ReturnOweFailure.refutes_first' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_first

/-- info: 'Workflow.Faults.ReturnOweFailure.refutes_from' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_from

/-- info: 'Workflow.Faults.ReturnOweFailure.refutes_last' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms refutes_last

end Workflow.Faults.ReturnOweFailure
