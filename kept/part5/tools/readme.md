# Way A: fan-out writes each session's mail into its mailbox

Fan-out reads the log, decides which sessions each message is for, and writes one copy for each into that session's mailbox.
The slices of the log each have one owner among fan-out's processes, and another process takes over when the owner stops.
These modules hold that protocol: the writes and their order, the takeover, the losses, the ages, the rights, and the moves of a session.
Numbers of points and rules in the comments are those of the design that the model was written from.

The form writes each copy, each session's row and the slice's place in a write of its own.
A row is written on the condition of its own key's last revision (`MODE` is `"single-own"`).

## Files

`way_a.qnt` holds the core: two fan-out processes, two sessions, two topics, the log, the mailbox stream, fan-out's store, the read service and the project's right to be read.
`way_a_searches.qnt` holds the starts of its searches by hand: Quint works through every module of a file, so the core has a file of its own.
Each other part leaves most of that out and goes deeper into one rule; the comment at its head says what it models and what it leaves out.
`way_a_fault.qnt` holds one constant, `FAULT`, which says which planted fault a copy of the model carries.
Files that end in `_test.qnt` hold scripted runs, and files that end in `_checks.qnt` hold the start, the steps and the properties of one search.
`way_a_private_wait_tlc.qnt` holds what TLC searches for `way-a-private-wait`.

@parts@

All of them come from one source file, cut by the names of its modules.
[`parts.json`](parts.json) records the SHA-256 of that source and of each file that came from it.

## Models

[`tests/models/manifest.json`](../manifest.json) registers each search as a model of its own, so that each has its own properties and its own time.
Each search runs on the form and must hold.
A model whose name ends in a number has one part of its family's scripted runs, and all models of a family share the search's start and properties.
Quint loads the whole core for each file and each fault, and hands it to its evaluator again for each run, so each part holds few of both.
For the same reason a model of the core has a target `types` for the typecheck beside the one for its runs and its search.

@models@

A search takes random orders of steps, so what it does not find is not proved absent.
A search with planted faults of its own starts where those faults show soonest, and its seed is fixed, so that each run of the target finds them again.
Where it names few properties, another model asks the form for the others from the same start.
The `way-a-row-loss` models leave out two properties of the core: `NumberCurrent`, which some of their start states break, and `ChainIntact`, which also counts the copies that have ended.
Their search leaves out the start `rowRestored`, where the first owner's memory lacks the copy that it stored: the scripted run from there begins with a takeover, which does not use that memory.
TLC searches `way-a-stays` and `way-a-recovery` whole.
It also searches `way-a-private-wait` whole, with time that moves only to the moments at which a timer ends; the random search beside it moves time by single seconds too.
Longer random searches run at the `deep` depth, on demand.

The other searches by TLC are started by hand.
`//tests/models:way_a_tlc_mains_compile` compiles each module with a start and a step to TLA+, since TLA+ refuses names that Quint takes.
The target names the modules that only simulations start from, and fails when one of them compiles too.

## Planted faults

Each fault changes one rule of the form.
Its patch in [`faults/`](faults) sets `FAULT`.
The manifest names the scripted runs that end with the broken property, or leaves the fault to the model's search.
So each run and search passes on the form, and at least one property breaks on the fault's copy.
The runs `restoreKeepsMemoryTest`, `lookOnlyAtStartTest` and `listBeforePlaceTest` are not from the source file: a random search meets the traces of their faults too seldom.
Where the form refuses a step that the fault takes, the run goes on only on the fault's copy.

The faults of the `way-a-privacy` models belong to an earlier rule for a project that becomes private: a fixed wait that covers every late copy.
`way-a-written` holds the rule that replaced it.
The faults of `way-a-loss` need a server that loses confirmed writes and keeps the store's identity, which `sync_interval: always` rules out.

@faults@

These faults have no target:

@untargeted@

## Run it

```bash
bazel test //tests/models:formal_model_way_a_marks
go -C tools run ./models/cmd/models run way-a-marks --depth ci
```
