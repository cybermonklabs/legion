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

/-- The axioms a constant rests on. A mutual inductive block is one node, so the graph has no cycle
and a memoized answer is complete. -/
partial def axiomsOf (env : Environment) (n : Name) : StateM (NameMap NameSet) NameSet := do
  if let some known := (← get).find? n then
    return known
  let some info := env.find? n | return NameSet.empty.insert (`unresolved ++ n)
  let (block, used) := match info with
    | .inductInfo v =>
      let ctorTypes := v.all.flatMap fun t => match env.find? t with
        | some (.inductInfo w) => w.type :: w.ctors.filterMap fun c => (env.find? c).map (·.type)
        | _ => []
      (v.all, ctorTypes.foldl (fun acc e => acc ++ e.getUsedConstants) #[])
    | .ctorInfo v => ([n], #[v.induct])
    | _ => ([n], info.type.getUsedConstants ++ ((value? info).map (·.getUsedConstants)).getD #[])
  let mut axioms := match info with
    | .axiomInfo _ => NameSet.empty.insert n
    | _ => NameSet.empty
  for u in used do
    unless block.contains u do
      for a in (← axiomsOf env u) do
        axioms := axioms.insert a
  for b in block do
    modify (·.insert b axioms)
  return axioms

run_cmd
  let env ← getEnv
  let some path ← IO.getEnv "READOUT_FILE" | throwError "READOUT_FILE is not set"
  let mut names := #[]
  for (n, _) in env.constants.map₁.toList do
    if let some i := env.getModuleIdxFor? n then
      if (env.header.moduleNames[i.toNat]!).getRoot == `Cedar then
        names := names.push n
  if names.isEmpty then throwError "cedar-spec declares no constant in this environment"
  let mut memo : NameMap NameSet := {}
  let mut lines := #[]
  for n in names do
    let some info := env.find? n | throwError "{n} has no declaration"
    let (axioms, next) := (axiomsOf env n).run memo
    memo := next
    let body := match info with
      | .defnInfo v => s!" body={v.value.hash}"
      | .opaqueInfo v => s!" body={v.value.hash}"
      | _ => ""
    let rests := (axioms.toList.map toString).toArray.qsort (· < ·)
    lines := lines.push s!"{kind info} {n} says={info.type.hash}{body} axioms={rests.toList}"
  IO.FS.writeFile path ("\n".intercalate (lines.qsort (· < ·)).toList ++ "\n")

end EnvReadout
