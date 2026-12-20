import Lake
open System Lake DSL

package cores

/-- Every module under `Cores/`: a core adds its files and no line here. -/
@[default_target]
lean_lib Cores where
  globs := #[.submodules `Cores]

/--
The static archive of one module and every module it imports, at `.lake/build/lib/<module>.a`.
A core's Go test links the archive of its `Link` module, so a leg compiles no other core's code.
Once the archive is written, an empty `<module>.a.built` beside it says so: CI's leg starts its
comparison on it while the same `lake build` goes on with the entry's proofs.
-/
module_facet archive (mod : Module) : FilePath := do
  let imports ← (← mod.transImports.fetch).await
  let objects ← (imports.push mod).mapM fun m => m.o.fetch
  let file := mod.pkg.staticLibDir / s!"{mod.name}.a"
  (Job.collectArray objects "objects").mapM fun paths => do
    compileStaticLib file paths (← getLeanAr)
    IO.FS.writeFile (file.addExtension "built") ""
    return file
