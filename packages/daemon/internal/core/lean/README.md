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
- `Cores/Close/`: the copy of the close's judge, `record.CloseWaitOf` and `CloseWait.Done` (`Close.Rules`, over the check rules of `Close.Wait`, which also holds the judge before the five rules), with the string rules of Go's standard library and of `ghrepo` it reads (`Close.Strings`) over Go's Unicode tables (`Close.UnicodeTables`), guarantee 7b's statements over it (`Close.RulesGuarantee`, on the lemmas of `Close.Guarantee`), the table of its five rules (`Close.RuleCases`), and the decision of each door to the close of a merged issue, with the statement that only the close on its checks of a done wait or a person's close writes done (`Close.Doors`): see the close core, below.
- `entries/<id>.json`: one file per step entry, which `cores.bzl` makes the targets `<id>_archive`, `<id>_link`, `<id>_test`, `<id>_seeded_test` and `<id>_fuzz_test` of (`step-workflow` gives `step_workflow_test`); `BUILD.bazel`'s `go_tests` names the Go test targets of each entry's `go.packages`.
- `entries/models/<id>.json`: one file per Lean model that has no Go copy to compare, such as the issue tree's (`Cores/Tree`): its `id` and its `lean.modules`. `models_test` holds every model's modules built, so a broken proof or `#guard_msgs` line fails it; no model entry at all fails it as UNKNOWN.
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

## The close core

The close's judge keeps no state, so `Cores.Close.Link` exports no load and no step: `cores_close_roundtrip` is the codec's round trip, and `cores_close_judge` answers, by its kind, the wait of encoded facts, whether that wait is done, and Go's `unicode.ToLower`, `unicode.ToUpper`, `unicode.SimpleFold` and `unicode.IsSpace` of a span of runes.
Its Go package is `internal/record/leancopy`, which names both for `leanlink` through `leanlink.Module`'s round trip.
Its comparison `TestCloseWaitAgreesWithLean` runs named cases and generated facts against `record.CloseWaitOf`, which the judge `Close.Rules.closeWaitOf` is; `TestRunesAgreeWithLean` holds the copy's case functions to Go's on every rune, and `TestUnicodeTablesCurrent` holds `Cores/Close/UnicodeTables.lean` to Go's `unicode` package (`-update` writes it again).

The proofs rest on one thing nothing here proves: Go's decode of the stored read.
The judge reads a read's answer as `record.DecodeCheckAnswer` reads `record.CheckRead.Answer` (`leancopy.AnswerOf`): absent where it is empty or does not decode, `null` where it is JSON null, and decoded otherwise.
Dispatch's reader contract is not assumed: an approved check the answer does not list holds the close (`Close.Rules.ruled_every_agreed_check_passed` has no hypothesis).
The loader contract (`Close.Rules.Loaded`) is a hypothesis of the statements that a read counts, not of the three statements of guarantee 7b: an issue in verifying or on a next change is loaded with an entry of its current generation.
The store migration `20261218183712_close_entry_generation` writes that entry once for each row an earlier release stored (`Close.Rules.Migrated`, which meets the contract by `migrated_loaded`); the engine stamps no entry at its boot.

The judge also holds the close on each task of the plan in force whose passed head no merged head of the issue holds (`Rules.Facts.unmerged`, LEGION 2026-12-18 15:49Z): no close happens over such a head (`Close.Unmerged.ruled_no_close_unmerged`, and over every door but a person's close, `no_close_over_unmerged`), and where no run of the issue is open, its tree does not linger and no next change of it is open, the engine starts the next change with those heads as its input (`judged`, `unmerged_starts_change`).
This fact is a loader contract with no Go behind it yet: the loader reads each plan task's passed head against the merged heads of the issue's set.
Until `record.CloseFacts` carries it, the codec's new trailing fields make `TestCloseWaitAgreesWithLean` fail to decode.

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
A theorem or fault whose `module` the entry's `lean.modules` and `lean.archive` do not reach is refused by `leancores`: add that module to `lean.modules`.
It fuzzes the entry's fuzz target for 60 s beside them, then holds each test the entry names to a pass, the targets' packages to `go.packages`, and the run to the entry's `limit`, the target's deadline.
`harness_test` does the same for the harness every copy links.
Every fuzz run runs `<id>_fuzz_binary`: the fuzz package's test built with `-d=libfuzzer` on every package (rules_go's `gc_goopts` setting), the compiler flag `go test -fuzz` adds. Built without it, as rules_go builds a test, the binary warns that it "was not built with coverage instrumentation" and fuzzes blind.
Each fuzz run names its workers: two beside the entry's tests, and as many as `nproc` grants for `<id>_fuzz_test`. Left to itself, the engine starts a worker for every CPU Go counts, which on a machine whose cgroup grants fewer CPUs than it has is far too many: 288 workers into 8 CPUs filled 24 GiB and stalled a 30-minute run.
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
A count, a string's byte length or a list's length, is an unsigned LEB128 varint.
A string is its count and its UTF-8 bytes; both readers refuse bytes that are not UTF-8, since a Lean `String` holds only UTF-8, so a comparison's generator writes only UTF-8.
A list is its count and its elements in the order the Go keeps them, so nil and empty encode the same.
A struct is its fields in the order Go declares them.
