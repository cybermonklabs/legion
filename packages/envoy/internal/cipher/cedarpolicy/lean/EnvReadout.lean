/-
Write one line for each constant that cedar-spec declares: what it says and what it rests on.

This file has no `module` header on purpose. A module sees another module's public names only, and a
patched lemma can be private to its file.

`READOUT_FILE` names the output. A definition's line carries a hash of its body, so a changed
definition changes its line. A theorem's line does not, because a repaired proof has another term.
-/
import Lean
import Cedar.Thm.PolicySlice

open Lean

namespace EnvReadout

def value? : ConstantInfo → Option Expr
  | .defnInfo v => some v.value
  | .thmInfo v => some v.value
  | .opaqueInfo v => some v.value
  | _ => none

def kind : ConstantInfo → String
  | .axiomInfo _ => "axiom"
  | .defnInfo _ => "def"
  | .thmInfo _ => "theorem"
  | .opaqueInfo _ => "opaque"
  | .quotInfo _ => "quot"
  | .inductInfo _ => "inductive"
  | .ctorInfo _ => "constructor"
  | .recInfo _ => "recursor"

/-- What the kernel checks. An unsafe or partial definition may call itself, no theorem can rest on
it, and it has no axioms in the logic's sense. -/
def isLogical (info : ConstantInfo) : Bool :=
  !info.isUnsafe && !info.isPartial

/-- The constants that one constant uses. A mutual inductive block is one node. -/
def uses (env : Environment) (n : Name) (info : ConstantInfo) : List Name × Array Name :=
  match info with
  | .inductInfo v =>
    let types : List Expr := v.all.flatMap fun t => match env.find? t with
      | some (.inductInfo w) => w.type :: w.ctors.filterMap fun c => (env.find? c).map ConstantInfo.type
      | _ => []
    (v.all, types.foldl (fun (acc : Array Name) (e : Expr) => acc ++ e.getUsedConstants) #[])
  | .ctorInfo v => ([n], #[v.induct])
  | _ =>
    let body : Array Name := match value? info with
      | some e => e.getUsedConstants
      | none => #[]
    ([n], info.type.getUsedConstants ++ body)

/-- The axioms each root rests on. The stack is explicit because a proof's dependencies nest deeper
than the interpreter's own stack. A constant is answered after everything it uses. -/
def axiomTable (env : Environment) (roots : Array Name) : Except String (Std.HashMap Name NameSet) := do
  let mut done : Std.HashMap Name NameSet := {}
  let mut opened : NameSet := {}
  let mut stack : Array Name := roots
  while !stack.isEmpty do
    let n := stack.back!
    if done.contains n then
      stack := stack.pop
      continue
    let some info := env.find? n | throw s!"{n} has no declaration"
    let (block, used) := uses env n info
    let next := used.filter fun u => !block.contains u && !done.contains u
    if next.isEmpty then
      let mut axioms : NameSet := match info with
        | .axiomInfo _ => NameSet.empty.insert n
        | _ => NameSet.empty
      for u in used do
        for a in ((done[u]?).getD {}).toList do
          axioms := axioms.insert a
      for b in block do
        done := done.insert b axioms
      stack := stack.pop
    else if opened.contains n then
      throw s!"{n} uses itself through {next.toList}"
    else
      opened := opened.insert n
      stack := stack ++ next
  return done

run_cmd
  let env ← getEnv
  let some path ← IO.getEnv "READOUT_FILE" | throwError "READOUT_FILE is not set"
  let mut names := #[]
  for (n, _) in env.constants.map₁.toList do
    if let some i := env.getModuleIdxFor? n then
      if (env.header.moduleNames[i.toNat]!).getRoot == `Cedar then
        names := names.push n
  if names.isEmpty then throwError "cedar-spec declares no constant in this environment"
  let logical := names.filter fun n => (env.find? n).any isLogical
  let table ← match axiomTable env logical with
    | .ok table => pure table
    | .error e => throwError "{e}"
  let mut lines : Array String := #[]
  for n in names do
    let some info := env.find? n | throwError "{n} has no declaration"
    let body := match info with
      | .defnInfo v => s!" body={v.value.hash}"
      | .opaqueInfo v => s!" body={v.value.hash}"
      | _ => ""
    let rests := if isLogical info then
        let axioms := (((table[n]?).getD {}).toList.map toString).toArray.qsort (· < ·)
        s!"axioms={axioms.toList}"
      else "not checked by the kernel's logic"
    lines := lines.push s!"{kind info} {n} says={info.type.hash}{body} {rests}"
  IO.FS.writeFile path ("\n".intercalate (lines.qsort (· < ·)).toList ++ "\n")

end EnvReadout
