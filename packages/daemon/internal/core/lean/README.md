# The Lean copies of the daemon's pure cores

Each pure core of the daemon (`internal/core/<core>`) has an exact Lean copy here, in the library `Cores`.
The Go test binary of the core links the copy, and `TestStepAgreesWithLean` in the core's package compares the Go step and the copy after each event.
Go runs in production; only a build with the tags `leancopy` and `cgo` links Lean.
Lean proves the core's theorems over the copy.

## Layout

- `lakefile.lean`: one library, `Cores`, whose modules are every file under `Cores/`, so a core adds files and no line here.
  The module facet `archive` writes `.lake/build/lib/<module>.a`, the static archive of one module and every module it imports.
- `Cores/Core.lean`: the copy of `internal/core` (`Time`, `EffectID`, `Bound`, `Outcome`, `validOutcome`, `Withdrawal`, `Open`, `Close`, `Moot`, and the producer-qualified notice subjects).
- `Cores/Core/OutcomeTests.lean`: the allowed and refused outcome matrix, including notice and unknown kinds.
- `Cores/Codec.lean`: the byte encoding Go's `internal/core/leancodec` shares, the proof that its reader undoes its writer (`Codec.Wire`), and the marks of the round trip (`Codec.Mark`).
- `Cores/Core/Link.lean`: the round trip of the leaf's types. The `step-daemon` entry runs the `leancodec` round trips and `leancopy` theorem checks.
- `Cores/<Core>/`: one core's copy: its types, their `Wire` and `Mark` instances, its step, its `Link` module, its theorems and its planted faults.
  The notice core's (`Cores/Notice`) is a model whose ids, roles and times are `Nat`: `Cores/Notice/Wire.lean` encodes each as a count, and Go's `internal/core/notice/leancopy` numbers each id and role string in the order it first meets them, so the model's numbers are Go's strings one to one.
  Some of the notice core's statements hold under a contract the core cannot enforce, which each names as a premise (`Cores/Notice/Spec.lean`). `notice_reaches_someone` clauses 6 and 7 carry the executor's answer bound `AnswersWithin R`: every publish the step asks is answered within `R`. The Go publish times out at `requestTimeout`, 10 s (`internal/notify/notify.go:25`, the HTTP clients' `Timeout` at `:217` and `:228-229` on `origin/infra-3570/notice-core` `32d4468b`; `:25`, `:197` and `:209` on this branch), a timeout is the answer `failed`, and after a daemon restart the runner reads a lost answer as `held`. Their deadlines are the bound plus `R`, so they are weaker than the clauses they replace, which assumed that answer silently (LEGION accepted them on 2026-12-18). `exactly_one_on_expiry` carries Envoy's contract `EnvoyKeeps`: a session takes a kept copy, and the daemon hears of it, only before the copy ends, its dead letter comes no earlier, and it ends by the publish's time plus the keep plus the lag.
  A notice its recipient cannot take goes on its issue page with one alert, and no agent carries it, the controller included (the owner's answer of 2026-12-19, dispatch://INFRA-3570/ask/fb707f6b-8ac2-4358-a1b5-74b32d43ce39; `controller_never_carries`, `moved_on_once`). That the issue message is posted is the runner's: an outbox row of its own, retried until Dispatch takes it. The runner carries a publish out after its step and recomputes the keep then (`runnerKeep`, `runner_keep_within`).
  The notice core's bound is Envoy's keep plus its longest expiry lag (`Limits.bound`). The code sets no hard bound on that lag (`State.lean`), so `Limits.lag` is a parameter and every statement holds for every lag. The deployed value is one hour, the age Envoy's `keptCopySweepWarnAge` names (`packages/envoy/cmd/listener/role_keep_sweep.go:38-46` on #10289's head `2d385593`), and the sweep's WARN at that age is the production signal that a kept copy outlived the bound.
- `entries/<id>.json`: one file per step entry, which `cores.bzl` makes the targets `<id>_archive`, `<id>_link`, `<id>_test`, `<id>_seeded_test` and `<id>_fuzz_test` of (`step-workflow` gives `step_workflow_test`); `BUILD.bazel`'s `go_tests` names the Go test targets of each entry's `go.packages`.
- `entries/models/<id>.json`: one file per Lean model that has no Go copy to compare, the issue tree's (`Cores/Tree`): its `id` and its `lean.modules`. `models_test` holds every model's modules built, so a broken proof or `#guard_msgs` line fails it; no model entry at all fails it as UNKNOWN.
- `entries/harness/harness.json`: the harness every copy links: its `lean.modules`, its `lean.archive` and its `go.packages`, which `harness_test` runs.
- `modules.bzl`: every module and what it imports, and each entry's modules, which `leancores` writes from the Lean files' imports and the entry files (`go run ./internal/core/lean/leancores generate`, in `packages/daemon`); `leancores_test` fails while it is stale, so no BUILD line names a module.
- `cores.bzl`, `lean-module.sh` and `entry-test.sh`: the Bazel targets, below.

## The pattern a core follows

- Its Lean module `Cores.<Core>.Link` exports three functions over bytes: `cores_<core>_load` (a state, as `Option State`), `cores_<core>_step` (a state and an event, as `Option (State × ByteArray)`, the bytes being the next state and the effects), and `cores_<core>_roundtrip` (a value of a type number, decoded, marked and encoded again).
- Its Go package `internal/core/<core>/leancopy` names those symbols for `internal/core/leanlink` in `link.go` (tags `leancopy && cgo`), and `stub.go` names none.
  Its encoders, readers and marks of the core's types are in the same package, untagged.
- Its comparison `TestStepAgreesWithLean` and its round trip are in the core's package, in files with the tag `leancopy`, so an untagged binary holds no comparison and reports none. Where the run expects a copy (`leanlink.Expected`: the tag `leancopy`, or `LEGION_LEAN_EXPECTED=1`, which `entry-test.sh` sets for each binary it runs) and `leanlink.Available` is false (a build without cgo or without the entry's archive), each fails instead of skipping.
- Each theorem has a Go test `TestLean_<theorem>` in `leancopy` (tags `leancopy && cgo`), which requires `#print axioms` to name only `propext`, `Classical.choice` and `Quot.sound`.
  Declare each module's theorems with `leanlink.NewTheorems(project, module, names...)`: every module so declared in the test binary is built by one `lake build` and printed by one Lean process.
- Each module of theorems also ends with `#guard_msgs in #print axioms` of each theorem, so `lake build` fails on any other axiom.
- A planted fault in a rule is a module under `Cores/<Core>/Faults/` holding the faulted definition and a theorem `¬ <theorem>`, proved by a concrete sequence with `decide` or an explicit proof, never `native_decide`.
  A planted fault in Go is a subtest of the comparison that runs it against a faulted step and asserts the first event that differs.
- The copy is written by structural recursion, so `decide` can evaluate a concrete sequence.

## Build and run it

Bazel builds and tests each entry with the Lean toolchain `MODULE.bazel` declares, so no elan and no network are needed:

```sh
bazel test //packages/daemon/internal/core/lean:all   # every entry, the harness and the models
bazel test //packages/daemon/internal/core/lean:step_workflow_test
bazel build //packages/daemon/internal/core/lean:Cores.Workflow.Step   # one module and its imports
```

Each module is a target of its own, named after it: `lake build <module>` in a project that holds its source, its imports' sources and their builds, so Lake builds that module alone, and Bazel's caches rebuild a changed module and its importers and nothing else.
A broken proof or a `#guard_msgs` axioms line fails the module's build.
An entry's `<id>_test` runs each Go test target `go_tests` names for it, built with the tag `leancopy` and linked with the archive of its `lean.archive` (`<id>_link`, through the label_flag `:link` every Go package that links Lean takes as `cdeps`), in a writable copy of their runfiles beside the project with the source and the build of each of the entry's modules and nothing else, so each `TestLean_` test's own `lake build` finds every module it names built and no test builds Lean.
It fuzzes the entry's fuzz target for 60 s beside them, then holds each test the entry names to a pass, the targets' packages to `go.packages`, and the run to the entry's `limit`, the target's deadline.
`harness_test` does the same for the harness every copy links.
A theorem or fault whose `module` the entry's `lean.modules` and `lean.archive` do not reach is refused by `leancores`: add that module to `lean.modules`.
So is a module of `Cores` that no step entry, model entry or the harness reaches through its `lean.modules`, its `lean.archive` and their imports: a module's target builds only for a test that reaches it, and CI builds only the tests it selects, so CI would never check that module's proofs. Add it to the `lean.modules` of the entry, model entry or harness whose proofs it holds.
Every fuzz run runs `<id>_fuzz_binary`: the fuzz package's test built with `-d=libfuzzer` on every package (rules_go's `gc_goopts` setting), the compiler flag `go test -fuzz` adds. Built without it, as rules_go builds a test, the binary warns that it "was not built with coverage instrumentation" and fuzzes blind.
Each fuzz run names its workers: two beside the entry's tests, and four for `<id>_fuzz_test` on any machine, the CPUs of the hosted runner the scheduled run takes. Left to itself, the engine starts a worker for every CPU Go counts, each a process with the Lean runtime, which on a large machine is far too many: 288 workers filled 24 GiB and stalled a 30-minute run. `nproc` is no bound either: it reads 288 on a dev box with no CPU limit.
The deep runs, `<id>_seeded_test` (the comparison over seeds of its own for 20 minutes) and `<id>_fuzz_test` (30 minutes of the fuzz target), run on CI's scheduled run alone; by hand, `bazel test` them by name.

By hand, from the repository root, with the toolchain `lean-toolchain` names on PATH:

```sh
cd packages/daemon/internal/core/lean
lake build                                  # every module, theorem and axioms check
lake build Cores.<Core>.Link:archive        # the archive a core's test links
prefix=$(lean --print-prefix)
export CGO_ENABLED=1 CGO_CFLAGS="-I$prefix/include"
export CGO_LDFLAGS="$PWD/.lake/build/lib/Cores.<Core>.Link.a -L$prefix/lib/lean -L$prefix/lib \
  -Wl,--start-group -lInit -lleanrt -Wl,--end-group -l:libc++.a -l:libc++abi.a -l:libgmp.a -l:libuv.a \
  -lpthread -ldl -lm -lrt"
cd ../../.. && go test -tags leancopy ./internal/core/<core>/...
```

The link flags come from the environment, never from `#cgo` lines, so the packages build wherever the Lake project was built.
The static forms (`-l:libc++.a` and the others) matter: with `-lc++` the linker takes the toolchain's `libc++.so`, and the binary does not start.
The copies import `Init` only, so no `libLean` is linked.

## The encoding

An `Int64` is 8 bytes, little-endian two's complement.
A `Bool` is one byte, 0 or 1.
A count, a string's byte length or a list's length, is an unsigned LEB128 varint, and so is a model's `Nat`, which Go's `leancodec` reads up to the largest `int64`.
A string is its count and its UTF-8 bytes; both readers refuse bytes that are not UTF-8, since a Lean `String` holds only UTF-8, so a comparison's generator writes only UTF-8.
A list is its count and its elements in the order the Go keeps them, so nil and empty encode the same.
A struct is its fields in the order Go declares them.
A model's constructor is its index, as a count, then its fields in the order the model declares them.
