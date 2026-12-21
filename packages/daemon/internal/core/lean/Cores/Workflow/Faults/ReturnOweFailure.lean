import Cores.Workflow.ProofsReturn

namespace Workflow.Faults.ReturnOweFailure

open Workflow

def failedWhy : FailedInput := { (default : FailedInput) with input := "a" }

def omitFailure (effects : List Effect) (_ : Nat) (_ : String) (_ : FailedInput) : List Effect := effects

def firstOwe (start : Nat) (id : String) : List Effect → Nat → Option Nat
  | [], _ => none
  | e :: es, i =>
    if i ≥ start && e.kind == EffectOweTask && e.owe.task == id then some i else firstOwe start id es (i + 1)

def markFirst (effects : List Effect) (start : Nat) (id : String) (why : FailedInput) : List Effect :=
  match firstOwe start id effects 0 with
  | none => effects
  | some i => effects.set i { effects.getD i default with owe.failed := why }

def ignoreFrom (effects : List Effect) (_ : Nat) (id : String) (why : FailedInput) : List Effect :=
  oweFailedFrom effects 0 id why

theorem witness :
    oweFailedFrom [returnedOwe "a"] 0 "a" failedWhy =
      [returnedOwe "a"].set 0 { returnedOwe "a" with owe.failed := failedWhy } ∧
    oweFailedFrom [returnedOwe "a", returnedOwe "a"] 0 "a" failedWhy =
      [returnedOwe "a", returnedOwe "a"].set 1 { returnedOwe "a" with owe.failed := failedWhy } ∧
    oweFailedFrom [returnedOwe "a"] 1 "a" failedWhy = [returnedOwe "a"] := by
  decide +kernel

theorem omits : omitFailure [returnedOwe "a"] 0 "a" failedWhy ≠
    [returnedOwe "a"].set 0 { returnedOwe "a" with owe.failed := failedWhy } := by
  decide +kernel

theorem refutes : ¬ LastReturnedOwe omitFailure := fun h =>
  omits ((h [returnedOwe "a"] 0 "a" failedWhy).2 0 (returnedOwe "a") (Nat.le_refl 0) rfl (Or.inl rfl) rfl
    fun j hj ho => by
    have hlt := ho.lt
    simp only [List.length_singleton] at hlt
    omega)

theorem marks_first : markFirst [returnedOwe "a", returnedOwe "a"] 0 "a" failedWhy ≠
    [returnedOwe "a", returnedOwe "a"].set 1 { returnedOwe "a" with owe.failed := failedWhy } := by
  decide +kernel

theorem refutes_first : ¬ LastReturnedOwe markFirst := fun h =>
  marks_first ((h [returnedOwe "a", returnedOwe "a"] 0 "a" failedWhy).2 1 (returnedOwe "a") (Nat.zero_le 1)
    rfl (Or.inl rfl) rfl fun j hj ho => by
      have hlt := ho.lt
      simp only [List.length_cons, List.length_nil] at hlt
      omega)

theorem ignores_from : ignoreFrom [returnedOwe "a"] 1 "a" failedWhy ≠ [returnedOwe "a"] := by
  decide +kernel

theorem refutes_from : ¬ LastReturnedOwe ignoreFrom := fun h =>
  ignores_from ((h [returnedOwe "a"] 1 "a" failedWhy).1 fun i ho => by
    have hge := ho.1
    have hlt := ho.lt
    simp only [List.length_singleton] at hlt
    omega)

/-- info: 'Workflow.Faults.ReturnOweFailure.witness' depends on axioms: [propext] -/
#guard_msgs in #print axioms witness

/-- info: 'Workflow.Faults.ReturnOweFailure.refutes' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms refutes

/-- info: 'Workflow.Faults.ReturnOweFailure.refutes_first' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms refutes_first

/-- info: 'Workflow.Faults.ReturnOweFailure.refutes_from' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms refutes_from

end Workflow.Faults.ReturnOweFailure
