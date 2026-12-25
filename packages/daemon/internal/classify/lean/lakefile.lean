import Lake
open Lake DSL System

/-!
`lake build` builds the copy of the fold and checks its proofs, builds `classify-model`, the
program the untagged comparison talks to over a pipe, and lays out `.lake/build/cgo`, which the
`leanlink` build of the Go tests links (`link.go` in this directory):

* `.lake/build/cgo/include/lean`: the toolchain's C headers;
* `.lake/build/cgo/libclassifylink.a`: a GNU ld linker script, not an archive, that names the
  library archives of `Classify` and `LeanWire` and the toolchain's static runtime (`libInit`,
  `libleanrt`, `libc++`, `libc++abi`, `libunwind`, `libgmp`, `libuv`) by their absolute paths in
  one group. `libunwind` is there because the Zig C compiler of CI's Bazel tests links no unwinder.

The copy imports `Init` alone, so neither `libLean` nor `libleancpp` is linked.
-/

package classify

/-- The JSON wire every Lean copy of the repository speaks (`packages/envoy/leanwire`), built
here from its own directory, so no two projects share a build directory. -/
lean_lib LeanWire where
  srcDir := "../../../../envoy/leanwire"

/-- The copy (`Classify.Model` and the workflow's use of it, `Classify.Glue`), its wire
(`Classify.Link`) and its proofs (`Classify.Proofs`). Its archive
holds the proofs' modules too, and the Go link takes from it only what `Classify.Link` reaches. -/
@[default_target]
lean_lib Classify where
  defaultFacets := #[LeanLib.staticFacet]

@[default_target]
lean_exe «classify-model» where
  root := `Main

/-- Copies the regular files under `src` to `dst`, keeping the tree. -/
partial def copyTree (src dst : FilePath) : IO Unit := do
  IO.FS.createDirAll dst
  for entry in ← src.readDir do
    if ← entry.path.isDir then copyTree entry.path (dst / entry.fileName)
    else IO.FS.writeBinFile (dst / entry.fileName) (← IO.FS.readBinFile entry.path)

@[default_target]
target cgo pkg : FilePath := do
  let wire ← (← LeanWire.get).static.fetch
  let copy ← (← Classify.get).static.fetch
  let sysroot ← getLeanSysroot
  let leanLib ← getLeanLibDir
  let leanInclude ← getLeanIncludeDir
  let dir := pkg.buildDir / "cgo"
  wire.bindM fun wireArchive => copy.mapM fun copyArchive => do
    copyTree (leanInclude / "lean") (dir / "include" / "lean")
    let archives := #[copyArchive, wireArchive, leanLib / "libInit.a", leanLib / "libleanrt.a",
      sysroot / "lib" / "libc++.a", sysroot / "lib" / "libc++abi.a", sysroot / "lib" / "libunwind.a",
      sysroot / "lib" / "libgmp.a", sysroot / "lib" / "libuv.a"]
    let paths := " ".intercalate (archives.map (·.toString)).toList
    IO.FS.writeFile (dir / "libclassifylink.a") s!"GROUP ( {paths} )\n"
    return dir
