import Lake
open Lake DSL

-- Preserve the package name used in the link module's C initializer symbol.
package cores

/-- The model of `taskgraph.Decide`. -/
@[default_target]
lean_lib Cores where
  globs := #[.submodules `Cores]
