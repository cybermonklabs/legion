import Lean

elab "iintro " "#" ident : tactic => pure ()

syntax "#made_up" : command
macro_rules | `(#made_up) => `(#check Unit)

initialize Lean.Elab.registerDerivingHandler `Repr (fun _ => pure false)
