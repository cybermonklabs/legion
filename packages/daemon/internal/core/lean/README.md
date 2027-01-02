# Tools of the Lean copies

A Lean copy of a core is a Lake project, in the `lean` directory of the core, with proofs of what the core promises.
Go tests in the `leancopy` directory beside it link the copy and compare it with the Go.
This package holds what each copy uses, and depends on no copy.

- `cores.bzl` builds each Lean module with the pinned toolchain and declares the tests of a copy's entry, `entries/<id>.json`.

- `entry-test.sh` runs the comparison and holds it to the entry, and `compare.sh` runs it from `bazel run`.

- `leancores` writes and checks each copy's `modules.bzl`.
  It refuses a module that the copy's entry names in `lean.forbidden`.

- `leanlink` calls the linked copy from Go, and `leancodec` writes and reads the bytes that the two exchange.

After changing a Lean module's imports or the entry, regenerate the copy's `modules.bzl` from `packages/daemon`:

```sh
go run ./internal/core/lean/leancores generate internal/core/<core>/lean
```

The copy's `modules_test` fails while that file is not current.

## The link

The pinned `llvm-ar` finds LLVM's shared libraries relative to its own executable.
Keep that layout in the Bazel archive action's inputs so the action also works on a worker with no Lean installation.

The Go comparison links the model archive with the pinned Lean distribution's `libInit.a`, `libleanrt.a`, `libc++.a`, `libc++abi.a`, `libunwind.a`, `libgmp.a` and `libuv.a`.
The unwinder follows `libc++abi.a` so the link resolves its exception-handling symbols without the toolchain's default C++ runtime.
The linker search directory declares the same distribution's `libpthread.so`, `libdl.so` and `librt.so` as sandbox inputs for the runtime archives' dependent-library metadata.
