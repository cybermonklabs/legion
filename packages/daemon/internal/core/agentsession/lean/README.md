# Agent-session Lean copy

This Lake project contains the model of the Go `agentsession` core and its wire codec.
It does not use the daemon's workflow models.
`entries/step-agentsession.json` names the comparison, its theorems and the planted faults their witnesses cover.

The pinned `llvm-ar` finds LLVM's shared libraries relative to its own executable.
Keep that layout in the Bazel archive action's inputs so the action also works on a worker with no Lean installation.

The Go comparison links the model archive with the pinned Lean distribution's `libInit.a`, `libleanrt.a`, `libc++.a`, `libc++abi.a`, `libunwind.a`, `libgmp.a` and `libuv.a`.
The unwinder follows `libc++abi.a` so the link resolves its exception-handling symbols without the toolchain's default C++ runtime.
The linker search directory declares the same distribution's `libpthread.so`, `libdl.so` and `librt.so` as sandbox inputs for the runtime archives' dependent-library metadata.

From the repository root:

```sh
bazel test //packages/daemon/internal/core/agentsession/lean:step_agentsession_test
bazel test //packages/daemon/internal/core/agentsession/lean:step_agentsession_fixed_seed_test
bazel test //packages/daemon/internal/core/agentsession/lean/leancores:leancores_test
```

The first target builds the registered modules, checks their axioms and compares the linked Go and Lean steps.
The second compares 600 additional seeds and requires the comparison to catch a planted difference.
Both replay the checked-in fuzz corpus.
The registry tool test rejects forbidden Lean imports and stale module graphs.

After changing a Lean module or the entry, regenerate the declared Bazel imports from `packages/daemon`:

```sh
go run ./internal/core/agentsession/lean/leancores generate
```

Run a fresh seed range or fuzz the model with `bazel run` on `:step_agentsession_seeded_compare` or `:step_agentsession_fuzz_compare` in the same Bazel package.
The runners accept `LEANCOPY_SEED` and `LEANCOPY_COUNT` for a fixed range, or `LEANCOMPARE_FUZZTIME` for a fuzz run.

For a native build with the pinned Lean toolchain, run `lake build` here, or `lake build Cores.AgentSession.Link:archive` to build only the archive used by the Go comparison.
