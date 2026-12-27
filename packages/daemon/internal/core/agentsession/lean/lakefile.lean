import Lake
open System Lake DSL

-- Preserve the package name used in the link module's C initializer symbol.
package cores

/-- The agent-session model and its wire primitives. -/
@[default_target]
lean_lib Cores where
  globs := #[.submodules `Cores]

/--
The static archive of one module and every module it imports, at `.lake/build/lib/<module>.a`.
The Go comparison links the archive of `Cores.AgentSession.Link` in a native build.
-/
module_facet archive (mod : Module) : FilePath := do
  let imports ← (← mod.transImports.fetch).await
  let objects ← (imports.push mod).mapM fun m => m.o.fetch
  let file := mod.pkg.staticLibDir / s!"{mod.name}.a"
  (Job.collectArray objects "objects").mapM fun paths => do
    compileStaticLib file paths (← getLeanAr)
    IO.FS.writeFile (file.addExtension "built") ""
    return file
