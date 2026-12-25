# #13157 grouped repair: parent verification before formatting

Tree: `/legion/scratch/tmp/infra9352.r17/wfix13157` over `d15801bf3c374723883798f7838a9fa13ab2c202`, with the grouped repair. Parent read all new production and test diffs.

Run: `flock -o /legion/scratch/tmp/infra9352.build.lock bash /legion/scratch/tmp/infra9352-joint.CBBnv5/check-pi.sh`. Full commands and output are in each named log.

## focused-extension

```text
bun test v1.4.4 (38afee6c8)

 19 pass
 95 filtered out
 0 fail
 28 expect() calls
Ran 19 tests across 1 file. [9.79s]
```

## focused-role

```text
bun test v1.4.4 (38afee6c8)

 3 pass
 24 filtered out
 0 fail
 3 expect() calls
Ran 3 tests across 1 file. [1247.00ms]
```

## focused-comparator

```text
bun test v1.4.4 (38afee6c8)

 5 pass
 113 filtered out
 0 fail
 14 expect() calls
Ran 5 tests across 1 file. [12.51s]
```

## reached

```text
bun test v1.4.4 (38afee6c8)

 208 pass
 22 filtered out
 0 fail
 519 expect() calls
Ran 208 tests across 3 files. [45.08s]
```

## comparator

```text
bun test v1.4.4 (38afee6c8)

 113 pass
 5 filtered out
 0 fail
 152 expect() calls
Ran 113 tests across 1 file. [58.89s]
```

## envoy

```text
bun test v1.4.4 (38afee6c8)

 1263 pass
 6 skip
 0 fail
 9267 expect() calls
Ran 1269 tests across 1 file. [176.10s]
```

Typecheck exited 0. Biome reported formatting-only changes in envoy.ts, registration-retry.test.ts and the scratch comparator; the parent ran a narrow `biome check --write` on those three paths, which fixed all three. No behavior changed in that formatting step.

No overall seeded pass is claimed. Envoy has six existing skipped cases; the run is not an unqualified full-suite pass. The real Pi UI was not driven; the production extension and tools run against the existing stand-in host/listener.
