# Authoring checks before the final batch

These runs are not the final acceptance evidence.
All commands ran from `/legion/scratch/tmp/infra-6266-mhold`, except the read-only comparisons against the batch's main workspace.
Go commands used the environment in `environment.log` and the memory guard in the common brief.

## Quint syntax and named tests

The direct tool prefix was:

```sh
QUINT_HOME=/legion/scratch/tmp/legion-models-tools/quint-home /legion/scratch/tmp/legion-models-tools/quint-0.35.0/quint
```

Commands during authoring:

```sh
quint typecheck packages/daemon/internal/wakepace/holdmodel/protocol.qnt
quint test packages/daemon/internal/wakepace/holdmodel/ci.qnt --main=hold_ci --backend=rust --seed=0x626605 --max-samples=1 --verbosity=3
quint run packages/daemon/internal/wakepace/holdmodel/ci.qnt --main=hold_ci --backend=rust --seed=0x626605 --max-samples=1000 --max-steps=12 --invariant=allRules --verbosity=1
quint run packages/daemon/internal/wakepace/holdmodel/ci.qnt --main=hold_ci --backend=rust --seed=0x626605 --max-samples=1000 --max-steps=12 --invariant=allRules --verbosity=3
```

The protocol typechecks first rejected reserved field name `run`, unsupported list `toSet`, list `exists`, and list `map`; those were replaced by `firstRun` and supported list folds.
The first combined module also rejected a duplicate imported `HORIZON`; the unused protocol constant was removed.
The named tests then produced:

```text
23 passing (2341ms)
```

The first fixed-seed simulation found a monitor error when a count jump first tripped at its second refusal and then extended the cause with its third: the start line must retain the prefix that first tripped, not the final cause window.
The trace's failure was:

```text
hold_ci::hold_model::broken: Set("oneLineAtItsStartAndOneAtItsEnd")
[violation] Found an issue (229ms at 223 traces/second).
  ❌ allRules
```

The independent expected-hold monitor was corrected to retain `startCause`, and `aCountJumpLogsOnlyItsFirstTripTest` now exercises this case.
The corrected preliminary run produced:

```text
[ok] No violation found (4412ms at 227 traces/second).
```

The final CI entry adds the count-jump regression and the no-accumulated-credit test to the original 23 named tests.

## Manifest and runner integration

```sh
go -C tools run ./models/cmd/models validate
```

The first entry used wildcard-imported property definitions; validation reported:

```text
manifest: models[2] (m-hold).properties[0].name: no such definition in the main module
exit status 2
```

CI and deep now explicitly export every manifest property.
The first generated patches had no context; validation reported:

```text
manifest: models[2] (m-hold).faults[0].patch: patch does not apply: error: patch failed: packages/daemon/internal/wakepace/holdmodel/protocol.qnt:5 error: packages/daemon/internal/wakepace/holdmodel/protocol.qnt: patch does not apply
exit status 2
```

Every patch now has context before and after the fault selector.

The common brief's unfiltered command was also run:

```sh
go -C tools run ./models/cmd/models run m-hold --depth ci --stage typecheck --stage test --jobs 1
```

Its actual result included:

```text
PASS m-hold typecheck: Quint checked types and effects
PASS m-hold test: Quint tests passed
NOTRUN m-hold threeFromTwoStartsAHold fault two-reports-trip exhaustive: fault requires exhaustive
exit status 3
```

Every other unstaged fault had the same NOTRUN row.
The parent explicitly directed use of `--property aThirdReportFromASecondClaimTrips` for this stage-only command rather than changing the fault stages.
All faults retain their original CI and deep selection.
The final simulation command has no property filter.

A later typecheck of the new reservation-budget monitor rejected a local variable named `next`:

```text
[QNT101] Built-in name 'next' is redefined in module 'hold_protocol'
```

Both local variables were renamed `recent` before the final passing run.

## Historical replay development

```sh
bash /legion/scratch/tmp/b3-models.dl3Gje/m-hold-evidence/replay-baseline.sh /legion/scratch/tmp/infra-6266-mhold
```

The preliminary real-rig replay ran at `/legion/scratch/tmp/hold-at-5dd96109.RDzPYW` and produced:

```text
--- PASS: TestCapacityHoldModelAgreesWithTheCode (95.86s)
PASS
ok  	github.com/sjawhar/legion/daemon/internal/wakepace	95.866s
go test exit status: 0
```

All eleven pacer cases and six direct-limiter cases passed.
The test printed the future hold/report/admission interfaces as gaps, not passes.
The final batch repeats this named historical replay on the final model files and runs its production code fault as a negative control.

## The sampled fault that needed a real refill case

The first complete 1,000-sample fault search at twelve steps returned:

```text
- `m-hold` / `noBurstAtTheEnd` / fault `refill-at-end` (simulate): **NOTRUN** — sampling found no deciding trace; samples=1000; time=7.9s
exit status 3
```

All 22 baseline holds, all 22 witnesses and the other 23 model faults passed that run.
The old script had spent enough tokens before its trip that the historical arrival time still left only one token at the hold's end.
It did not expose the planted refill, so the row was replaced by a hold over a fresh idle limiter, followed by two held Joins and the end.
That counterexample needs six events.
`noBurstAfterAnIdleHoldTest` fixes the corresponding eight-event positive case.
The pending-turn witness was also made to require a real observed reserved turn, not merely two waiting places.
The fourth-share sequence uses the two initial burst tokens, reducing its shortest trace from the burst-one script's eleven events to nine.
The final CI horizon is nine, set by that share case and callback-after-Leave reentrancy.

## Specification prose

The next fixed-seed run passed every hold, witness and planted fault and ended:

```text
All selected checks passed.
sim exit status: 0
```

The subsequent specification check refused generated claims that merely repeated camel-case selector names:

```sh
go -C packages/envoy run ./cmd/spec-check tree --dir ../../.dispatch/spec --allow-empty
```

```text
code-in-text: claim names code: threeFromTwoStartsAHold
1 statement, 44 checks, 0 components, 0 interfaces, 0 terms; the tree is refused
exit status 1
```

All 44 claims were rewritten as plain-language behavioral statements; no selector or model behavior changed.
The final batch runs the specification check first and reruns every required check after that final edit.
