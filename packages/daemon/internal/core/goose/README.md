# Go-to-Cores equivalence proofs

Goose translates the Go bodies in `internal/core`, `internal/core/daemon`, and `internal/core/workflow` to Perennial's model of Go.
The Lean proofs compare the translation with the handwritten Cores definitions in [`../lean/Cores`](../lean/Cores).
Each is a weakest-precondition theorem: for a call satisfying its premises, the modeled Go code does not get stuck or panic, and if it returns, its result agrees with Cores.
These theorems do not prove termination.

[`functions.tsv`](functions.tsv) lists every top-level Go function and method declaration in the three packages.
A `proved` row names the theorem and its committed statement in [`Legion/Statements`](Legion/Statements).
The theorem name is relative to the row's Go package namespace, such as `wp_stepping_open` in `daemon`; the statement name is fully qualified.
A `not-yet` row uses `-` in those two columns.
Go file locations are relative to `internal/core`; `*` marks a pointer receiver.
A code owner reviews changes to the list, including any demotion from `proved`.

## Check the proofs

From the repository root, run:

```sh
bazel test //packages/daemon/internal/core/goose:gate_test
```

The gate regenerates both `Legion/Code` and `Legion/GeneratedProof`, compares both trees with the committed files, and builds the proofs.
After changing Go, regenerate the committed trees with:

```sh
bazel run //packages/daemon/internal/core/goose:update
```

If a pinned archive input changes, publish fresh archives from the branch:

```sh
gh workflow run image-publish.yaml --ref <branch> -f goose-archive=true
```

Pin the two published archive SHA-256 digests and the input-manifest SHA-256 digest in `archive.lock`.

With the proof and statement modules built, run `lake exe goosecheck functions.tsv` from this directory.
The checker enumerates all theorems defined in `Legion/Proof`, including helper theorems.
It checks their transitive axioms, compares each listed proof's full type with its committed statement, and checks coverage in both directions between the generated functions and the list.
The generated-function inventory includes children such as `workflow.chunk6`, where Goose puts function bodies; the gate separately compares the complete generated trees byte for byte.
Exit `0` means pass; exit `1` names a failure; exit `2` means unknown because module discovery failed or no theorems or rows were enumerated.
Both nonzero exits fail the gate.

## Inputs and results

The statements use Perennial's `GooseExts`, `GooseSemantics`, `GooseInterp`, `GoGlobalContext`, `go.Semantics`, and generated package `Assumptions`, plus Iris's `HeapGS` heap context.
The six table triples require the daemon package to be initialized; `prName` requires the workflow and `fmt` packages to be initialized.
The decimal and time fields use the same signed 64-bit representation on either side.
The proof of `LimitsHolds.total` gives a Cores `Limits` for every Go `Limits`.
Where strings occur, the relation uses the UTF-8 bytes of a Lean string.
Go strings containing invalid UTF-8 are outside this relation; these proofs do not establish that the daemon's input boundaries always supply valid UTF-8 or that they establish all other preconditions.

| Go function | Additional precondition | Result checked |
| --- | --- | --- |
| `Limits.Budget` | The Go receiver has the same five fields as the Cores `Limits`. | The 64-bit result of `Daemon.Limits.budget`. |
| `Limits.Work` | The same `Limits` relation, with the UTF-8 encoding of any Lean string as the bound, recognized or not. | The 64-bit time and Boolean flag from `Daemon.Limits.work`. |
| `(*stepping).above` | An ID related to the Cores ID and the same read permission on `Highest` and its slice elements, which represent the Cores highest rows. | The Boolean from `Daemon.above`; both permissions are returned. |
| `(*stepping).raise` | A related ID, write permission for `Highest`, and a readable old slice that represents the Cores highest rows. | The field holds the elements from `Daemon.setHighest`; the old slice contents remain available. |
| `(*stepping).emit` | A related input effect, a `LastEffect` field holding the Cores counter, and an effects slice holding the prior Cores effects, with ownership of both fields and the effects slice's elements and spare capacity. | The last effect number and effects from `Daemon.emit`, including the assigned ID on the appended effect. |
| `(*stepping).open` | Related limits, time and open event; owned fields and slice elements representing the Cores entries, highest rows, last effect number and prior effects; and ownership of the effects slice's spare capacity. | `Daemon.stepOpen`'s entries, highest rows, last effect number and effects appended to the prior effects, including the ignored old episode and the refusal of an unknown bound when `Until` is zero. |
| `prName` | The repository string uses the UTF-8 relation and the number can be any signed 64-bit integer. | The UTF-8 bytes of `Workflow.prName`, through Perennial's proved `fmt.Sprintf` specification. |

The Cores list observes a Go slice's elements in order, not whether an empty slice is nil, its capacity or its backing-array identity.
The heap permissions in the triples still describe which fields and elements the call may read or write.
Owning spare capacity permits an append; it does not make capacity part of the Cores result.
`stepping.open` does not observe fields it neither reads nor writes, such as `Outage` and `LastOutage`.

## What the result trusts

- Goose's translation and proofgen's generated package facts, including the correspondence of the translated Go to the program built by Go's `gc` compiler on Linux (amd64 and arm64).

- Perennial's pinned Go semantics, library translations, and the local [`perennial.patch`](perennial.patch).
  The translation of the core packages uses Go 1.27.3.
  The modeled standard library comes from Go 1.26.11; matching it to Go 1.27.3 for library calls remains a premise.
  The opaque `time.Time.Format` model is also part of that library boundary, although none of the seven listed theorems specifies a call to it.

- The package semantics and initialization premises above, the value relations, and the Lean kernel.
  The checker permits only `propext`, `Classical.choice`, and `Quot.sound`.
  An axiom check does not discharge the premises or replace review of the statement.

This Lake project pins Lean 4.37.0.
The separate Cores project in `../lean` remains on Lean 4.35.0.
The Cores definition modules imported here come from that one source tree and must build on both versions; this project does not build the separate Cores proofs with Lean 4.37.0.
