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
- `entries/<id>.json`: one file per step entry, which `ci-job-lean-cores` reads as its matrix.
- `entries/models/<id>.json`: one file per Lean model that has no Go copy to compare, such as the issue tree's (`Cores/Tree`): its `id` and its `lean.modules`. `ci-job-lean-cores`'s `lean-cores-models` job builds every model's modules beside the legs, so a broken proof or `#guard_msgs` line fails CI; no model entry at all fails it as UNKNOWN.

## The pattern a core follows

- Its Lean module `Cores.<Core>.Link` exports three functions over bytes: `cores_<core>_load` (a state, as `Option State`), `cores_<core>_step` (a state and an event, as `Option (State × ByteArray)`, the bytes being the next state and the effects), and `cores_<core>_roundtrip` (a value of a type number, decoded, marked and encoded again).
- Its Go package `internal/core/<core>/leancopy` names those symbols for `internal/core/leanlink` in `link.go` (tags `leancopy && cgo`), and `stub.go` names none.
  Its encoders, readers and marks of the core's types are in the same package, untagged.
- Its comparison `TestStepAgreesWithLean` and its round trip are in the core's package; both skip when `leanlink.Available` is false.
- Each theorem has a Go test `TestLean_<theorem>` in `leancopy` (tags `leancopy && cgo`), which requires `#print axioms` to name only `propext`, `Classical.choice` and `Quot.sound`.
  Declare each module's theorems with `leanlink.NewTheorems(project, module, names...)`: every module so declared in the test binary is built by one `lake build` and printed by one Lean process.
- Each module of theorems also ends with `#guard_msgs in #print axioms` of each theorem, so `lake build` fails on any other axiom.
- A planted fault in a rule is a module under `Cores/<Core>/Faults/` holding the faulted definition and a theorem `¬ <theorem>`, proved by a concrete sequence with `decide` or an explicit proof, never `native_decide`.
  A planted fault in Go is a subtest of the comparison that runs it against a faulted step and asserts the first event that differs.
- The copy is written by structural recursion, so `decide` can evaluate a concrete sequence.

## Build and run it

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
