import Cores.Workflow.ProofsReturn

namespace Workflow.Faults.ReturnOweFailure

open Workflow

def omitFailure (effects : List Effect) (_ : Nat) (_ : String) (_ : FailedInput) : List Effect :=
  effects

theorem witness :
    oweFailedFrom [returnedOwe "a", returnedOwe "a"] 0 "a" { (default : FailedInput) with input := "a" } ≠
      omitFailure [returnedOwe "a", returnedOwe "a"] 0 "a" { (default : FailedInput) with input := "a" } := by
  decide +kernel

theorem refutes : ¬ LastReturnedOwe omitFailure := by
  intro h
  have h' := h "a" { (default : FailedInput) with input := "a" }
  have good := oweFailedFrom_last_returned_owe "a" { (default : FailedInput) with input := "a" }
  exact witness (good.trans h'.symm)

end Workflow.Faults.ReturnOweFailure
