import Lake
open Lake DSL System

/-!
`lake build` builds the copy of the airlock and checks its proofs, builds `airlock-model`, the
program the untagged comparison talks to over a pipe, and lays out `.lake/build/cgo`, which the
`leanlink` build of the Go tests links (`link.go` in this directory):

* `.lake/build/cgo/include/lean`: the toolchain's C headers;
* `.lake/build/cgo/libairlocklink.a`: a GNU ld linker script, not an archive, that names the
  library archives of `Airlock` and `LeanWire` and the toolchain's static runtime (`libInit`,
  `libleanrt`, `libc++`, `libc++abi`, `libunwind`, `libgmp`, `libuv`) by their absolute paths in
  one group. `libunwind` is there because the Zig C compiler of CI's Bazel tests links no unwinder.

The copy imports `Init` alone, so neither `libLean` nor `libleancpp` is linked.
-/

package airlock

/-- The JSON wire every copy of `packages/envoy` speaks, built from its own directory. -/
lean_lib LeanWire where
  srcDir := "../../../../leanwire"

lean_lib CipherBytes where
  srcDir := "../../modelbytes"

/-- The copy (`Airlock.Model` and what it imports), its wire (`Airlock.Link`) and its proofs
(`Airlock.Proofs`). Its archive holds the proofs' modules too, and the Go link takes from it only
what `Airlock.Link` reaches. -/
@[default_target]
lean_lib Airlock where
  defaultFacets := #[LeanLib.staticFacet]

@[default_target]
lean_exe «airlock-model» where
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
  let bytes ← (← CipherBytes.get).static.fetch
  let copy ← (← Airlock.get).static.fetch
  let sysroot ← getLeanSysroot
  let leanLib ← getLeanLibDir
  let leanInclude ← getLeanIncludeDir
  let dir := pkg.buildDir / "cgo"
  wire.bindM fun wireArchive => bytes.bindM fun bytesArchive => copy.mapM fun copyArchive => do
    copyTree (leanInclude / "lean") (dir / "include" / "lean")
    let archives := #[copyArchive, wireArchive, bytesArchive, leanLib / "libInit.a", leanLib / "libleanrt.a",
      sysroot / "lib" / "libc++.a", sysroot / "lib" / "libc++abi.a", sysroot / "lib" / "libunwind.a",
      sysroot / "lib" / "libgmp.a", sysroot / "lib" / "libuv.a"]
    let paths := " ".intercalate (archives.map (·.toString)).toList
    IO.FS.writeFile (dir / "libairlocklink.a") s!"GROUP ( {paths} )\n"
    return dir
