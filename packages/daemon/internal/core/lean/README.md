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
- `Cores/Close/`: the close judge (`Rules`), guarantee 7b (`RulesGuarantee`), decisions for merge and status writes (`Doors`), and the rule that an unmerged passed head holds the close (`Unmerged`). `entries/models/close.json` builds its proofs and planted faults in `models_test` without relying on the Go comparison.
- `entries/<id>.json`: one file per step entry, which `cores.bzl` makes the tests `<id>_test` and `<id>_fixed_seed_test`, the run targets `<id>_seeded_compare` and `<id>_fuzz_compare`, and `<id>_archive` and `<id>_link` of (`step-workflow` gives `step_workflow_test`); `BUILD.bazel`'s `go_tests` names the Go test targets of each entry's `go.packages`.
- `entries/models/<id>.json`: one file per model checked without a Go comparison, such as the issue tree's (`Cores/Tree`): its `id` and its `lean.modules`. `models_test` holds every model's modules built, so a broken proof or `#guard_msgs` line fails it; no model entry at all fails it as UNKNOWN.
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
It runs the comparisons with fixed seeds and replays the entry's checked-in Go fuzz corpus without generating new inputs.
The corpus lives in the Go test's `testdata/fuzz/<target>` or this package's `replay/<entry-id>`; the runner requires a passing replay for every file.
If both directories contain a file with the same name, the runner fails rather than overwriting either input.
It also requires each test the entry names to pass, the targets' packages to match `go.packages`, and the run to finish within the entry's `limit`.
`harness_test` runs the harness's Go test packages and checks their verdicts; it has no fuzz target.
`leancores` refuses a theorem name registered twice, whether the two registrations are in one step entry or in different step entries.
A theorem or fault whose `module` the entry's `lean.modules` and `lean.archive` do not reach is refused by `leancores`: add that module to `lean.modules`.
So is a module of `Cores` that no step entry, model entry or the harness reaches through its `lean.modules`, its `lean.archive` and their imports: a module's target builds only for a test that reaches it, and CI builds only the tests it selects, so CI would never check that module's proofs. Add it to the `lean.modules` of the entry, model entry or harness whose proofs it holds.

`<id>_fuzz_compare` uses `<id>_fuzz_binary`, built with Go's coverage instrumentation (`-d=libfuzzer`), and four workers on every machine.

The take-in and takeover rules (`workflow.Acquire`, `workflow.AcknowledgeTakeover` and `workflow.TakenInMayStart`, `Cores/Workflow/Acquire.lean`) are compared as functions, not as event steps.
Running workers keep their steps through a takeover. `AcknowledgeTakeover` returns `stale` for a revision mismatch before checking the session. At the current revision it returns `record` for the nonempty session of a live, started manager and `not_manager` otherwise. That manager's claim blocks the takeover until its session acknowledges the exact operation, issue, destination tree, parent and management revision. A fresh take-in needs a named parent; a takeover can keep its parent.
`models_test` checks the proofs and refutes the planted rules (`Cores/Workflow/Faults/Acquire.lean`) through `entries/models/acquire.json`.
`bazel test //packages/daemon/internal/core/workflow:acquire_compare_test` links `Cores.Workflow.Acquire.Link` and compares the functions with Go on table cases, a finite domain, and seeded random requests. It fails if any planted rule agrees with the copy on every input.
`bazel run //packages/daemon/internal/core/workflow:acquire_compare` prints the comparison result; with `LEANCOMPARE_PLANT=1` it counts the planted differences too, so it fails.

### The fixed-seed test and the comparisons over fresh seeds

`<id>_fixed_seed_test` compares a fixed range of seeds after the entry test's own (`cores.bzl`'s `_FIXED_SEEDS`), with every fuzz target's corpus, and then plants one difference in the core's seed comparison (`LEANCOMPARE_PLANT=1`) and fails unless the comparison reports it. It is a Bazel test whose result can be cached.

`<id>_seeded_compare` (the comparison over seeds from the run's clock for `LEANCOPY_DURATION`, default `20m`) and `<id>_fuzz_compare` (the fuzz target for `LEANCOMPARE_FUZZTIME`, default `30m`), both Go durations, are run targets, not tests: their seeds are new each run, so no cached result could stand for one. With neither variable set they keep the duration of the 20- and 30-minute deep tests they replace; `LEANCOPY_COUNT`, where set, runs that many seeds instead, and the run target then drops any `LEANCOPY_DURATION` (the Go tests refuse the two together). Run these comparisons explicitly; CI does not schedule them.

#### Before a pull request that changes a core merges

A pull request that changes a core, its Go comparison or its Lean copy runs both run targets of each core it changes, at its head, with the defaults, and merges only when each exits 0. Run them off-box: on a machine of the build cluster, as a build Job (each run holds the cores' four test binaries and a fuzzer of four workers for up to 35 minutes, more than a shared box should carry), from a checkout of the head. INFRA-6532's off-box kit runs them that way and reads each one's exit status and its last line; by hand, the commands are:

```sh
bazel run --config=ci //packages/daemon/internal/core/lean:step_workflow_seeded_compare
bazel run --config=ci //packages/daemon/internal/core/lean:step_workflow_fuzz_compare
bazel run --config=ci //packages/daemon/internal/core/lean:step_daemon_seeded_compare
bazel run --config=ci //packages/daemon/internal/core/lean:step_daemon_fuzz_compare
LEANCOMPARE_OUTPUTS=$PWD/out bazel run --config=ci //packages/daemon/internal/core/lean:step_daemon_seeded_compare   # keep the findings in ./out
LEANCOPY_SEED=1797747887 LEANCOPY_COUNT=19601 bazel run --config=ci //packages/daemon/internal/core/lean:step_workflow_seeded_compare   # one run's range again
```

Each exits non-zero on a difference between Go and the copy, on a run of no seed or no fuzz execution, and on any other failure, and ends with one line, the last on stdout:

```text
leancompare: target=<name> seeds=<n> differences=<k> first_seed=<s> last_seed=<e> seconds=<t>
```

For a fresh-seed run, `first_seed` to `last_seed` is the range it compared, which `LEANCOPY_SEED=<s> LEANCOPY_COUNT=<n>` runs again; for a fuzz run, `seeds` counts the engine's executions and `first_seed` and `last_seed` are the failing seed, or `none`. Each failing seed is printed (`difference at seed <n>`) and kept in the outputs directory (`LEANCOMPARE_OUTPUTS`, or a new directory the run names): `failures.txt`, or the fuzz run's failing input. `LEANCOMPARE_PLANT=1` plants one difference, so a run that sets it must fail. `LEANCOPY_DURATION` and `LEANCOMPARE_FUZZTIME` shorten a run for a quick look.

A failing seed becomes a fixed seed when you add a file named `seed-<n>` to either corpus directory above. The file holds `go test fuzz v1` and `uint64(<n>)` on separate lines, as in `replay/step-daemon/seed-6580`. The fixed-seed test and the entry test then compare it on every run.

### With Lake and go, without Bazel

From the repository root, with the toolchain `lean-toolchain` names on PATH:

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
A count, a string's byte length or a list's length, is an unsigned LEB128 varint.
A string is its count and its UTF-8 bytes; both readers refuse bytes that are not UTF-8, since a Lean `String` holds only UTF-8, so a comparison's generator writes only UTF-8.
A list is its count and its elements in the order the Go keeps them, so nil and empty encode the same.
A struct is its fields in the order Go declares them.
