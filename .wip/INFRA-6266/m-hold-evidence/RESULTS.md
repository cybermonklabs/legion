# m-hold delivery result

The final acceptance batch completed successfully after the last workspace edit.
The model has 22 hold properties, 22 reached witnesses, 24 caught model faults and 28 declared named tests.
The real-code negative control failed for the intended share-order discrepancy.
No runtime Go file, CI workflow or other model was changed.
No commit, bookmark, push, GitHub write or Dispatch write was made.

Authoring family: **OpenAI GPT-6.1** wrote the Quint implementation and replay draft.
Preparatory source research in the same session used Anthropic Claude Opus 5.5 before the provider fallback.
The different-family second reading, exhaustive proof and evidence-branch publication remain the integration owner's work, as assigned.

## Changed files

`changed-paths.txt` lists every one of the 35 repository-relative changed paths.

| Files | Change |
| --- | --- |
| `holdmodel/protocol.qnt` | Whole limiter/pacer/place decisions, per-launch report deduplication, report window and hold, admission predicate/count, restart, observable effects and independent monitors. |
| `holdmodel/hold.qnt` | Unrestricted scheduler, 22 holds and witnesses, and 28 named tests including no-op and boundary traces. |
| `holdmodel/scenarios.qnt` | Reproducible cases, each also reachable through unrestricted row zero; at least half of samples use row zero. |
| `holdmodel/ci.qnt`, `deep.qnt` | Explicit property exports at nine and twenty-four events. Both stages use the same effective entry at each depth. |
| `holdmodel/faults/*.patch` | 24 model faults and one production share fault for the Go replay. |
| `holdmodel/README.md` | Source and requirement maps, every property/witness/fault, per-case smallest sizes, scope gaps, adjacent protocols, baseline findings and second-reader section. |
| `tests/models/manifest.json` | Only the m-hold entry added; existing entries kept. |
| `tests/models/reads.txt` | Regenerated from the complete manifest. |
| `.dispatch/spec/m-hold.yaml` | One requirement and 44 plain-language checks, whose selectors equal the manifest's properties. |
| `packages/daemon/.changes/unreleased/INFRA-6266-m-hold-Added-20261206-183158.yaml` | One daemon changelog fragment with an observed UTC timestamp. |

## Final commands and observed output

Working directory: `/legion/scratch/tmp/infra-6266-mhold`.
The exact exported environment is in `environment.log`:

```text
GOCACHE=/legion/scratch/tmp/m-claim-go-build
GOMODCACHE=/legion/scratch/tmp/m-claim-go-mod
MODELS_TOOLS_DIR=/legion/scratch/tmp/legion-models-tools
QUINT_HOME=/legion/scratch/tmp/legion-models-tools/quint-home
GOMEMLIMIT=2GiB
GOGC=35
GOMAXPROCS=1
GOFLAGS=-p=1
```

The check slot was granted by Main.
Each Go compile and replay had the required cgroup memory read, below 5368709120 bytes.
Every command ran serially.

### Specification tree

```sh
go -C packages/envoy run ./cmd/spec-check tree --dir ../../.dispatch/spec --allow-empty
```

```text
spec-check: /legion/scratch/tmp/infra-6266-mhold/.dispatch/spec: no --retired list, so no id is checked against the ids the approved spec removed
spec-check: /legion/scratch/tmp/infra-6266-mhold/.dispatch/spec: 1 statement, 44 checks, 0 components, 0 interfaces, 0 terms; the tree is valid
spec-check-tree exit status: 0
```

### Specification checks and selector equality

```sh
go -C packages/envoy run ./cmd/spec-check checks --dir ../../.dispatch/spec --job formal-models
node /legion/scratch/tmp/b3-models.dl3Gje/m-hold-evidence/check-selectors.mjs /legion/scratch/tmp/infra-6266-mhold
```

The full 44-row JSON output is `spec-check-checks.log`.

```text
spec-check-checks exit status: 0
Selectors match exactly: 44 properties, no missing or extra checks.
selectors exit status: 0
```

### Manifest validation

```sh
go -C tools run ./models/cmd/models validate
```

```text
manifest: valid (3 models)
validate exit status: 0
```

### CI typecheck and all named tests

```sh
go -C tools run ./models/cmd/models run m-hold --depth ci --property aThirdReportFromASecondClaimTrips --stage typecheck --stage test --jobs 1 --report /legion/scratch/tmp/b3-models.dl3Gje/m-hold-evidence/ci.jsonl --summary /legion/scratch/tmp/b3-models.dl3Gje/m-hold-evidence/ci-summary.md
```

```text
PASS m-hold typecheck: Quint checked types and effects [backend=quint 0.35.0; bounds=main=ci.qnt; seed=none; completed=yes; time=7.6s]
PASS m-hold test: Quint tests passed [backend=quint 0.35.0 / rust-evaluator 0.8.0; bounds=file=packages/daemon/internal/wakepace/holdmodel/ci.qnt samples=1000; seed=0x626605; completed=yes; time=14.5s]
ci exit status: 0
```

The witness-only property filter is the parent's explicit correction to the common brief's stage-only command.
Without it, typecheck and tests pass but unselected exhaustive faults produce NOTRUN and exit three.
The filter does not filter named tests; no fault's stage or depth was weakened.

### Fixed-seed simulation and faults

```sh
go -C tools run ./models/cmd/models run m-hold --depth sim --seed 0x626605 --samples 1000 --steps 9 --jobs 1 --report /legion/scratch/tmp/b3-models.dl3Gje/m-hold-evidence/sim.jsonl --summary /legion/scratch/tmp/b3-models.dl3Gje/m-hold-evidence/sim-summary.md
```

All 22 holds passed, all 22 witnesses were reached and all 24 patches produced their named counterexample.
Every result row and fault trace is in `sim.log` and `sim.jsonl`; `sim-summary.md` is the complete 100-line result table.

```text
- `m-hold`: 171.7s total checker time, 208.9s checker CPU (172.4s wall time, sim limit 5m).
All selected checks passed.
sim exit status: 0
```

This is simulation, not a TLC proof or a measurement of the exhaustive CI job.

### Biome

```sh
/legion/scratch/tmp/m-claim-biome-2.5.15/node_modules/.bin/biome check tests/models/manifest.json --colors=off --max-diagnostics=none
```

```text
Checked 1 file in 9s. No fixes applied.
biome exit status: 0
```

### Read-list equality

```sh
go -C tools run ./models/cmd/models reads | diff - tests/models/reads.txt
```

The diff printed nothing.

```text
reads exit status: 0
```

### Historical real-code replay

```sh
bash /legion/scratch/tmp/b3-models.dl3Gje/m-hold-evidence/replay-baseline.sh /legion/scratch/tmp/infra-6266-mhold
```

Archive: `/legion/scratch/tmp/hold-at-5dd96109.YfcaFd`.
It ran exactly:

```sh
go -C packages/daemon test -count=1 -v -run '^TestCapacityHoldModelAgreesWithTheCode$' ./internal/wakepace
```

```text
--- PASS: TestCapacityHoldModelAgreesWithTheCode (100.88s)
PASS
ok  	github.com/sjawhar/legion/daemon/internal/wakepace	100.888s
go test exit status: 0
baseline replay exit status: 0
```

All eleven pacer and six direct-limiter cases passed, comparing real state after each event.
No unexpected behavior difference was found through those baseline interfaces.
The missing future hold, report, admission, state and logging APIs were printed as interface gaps, not counted as agreement.
They all belong to p8 and its tests in `interfaces.md`.

### Production fault negative control

```sh
bash /legion/scratch/tmp/b3-models.dl3Gje/m-hold-evidence/replay-baseline.sh /legion/scratch/tmp/infra-6266-mhold negative
```

Archive: `/legion/scratch/tmp/hold-at-5dd96109.piZNrR`.
It applied `code-strict-priority.patch` and ran exactly:

```sh
go -C packages/daemon test -count=1 -v -run '^TestCapacityHoldModelAgreesWithTheCode$/^share$' ./internal/wakepace
```

```text
state 7 (step): input first Estimate(0) Go=5 model=7
--- FAIL: TestCapacityHoldModelAgreesWithTheCode (0.76s)
    --- FAIL: TestCapacityHoldModelAgreesWithTheCode/share (0.43s)
FAIL	github.com/sjawhar/legion/daemon/internal/wakepace	0.765s
go test exit status: 1
negative replay exit status (expected 1): 1
```

The discrepancy is the removed Second share, visible in the ordering estimate before the fourth turn.
It is the planted control, not an unfixed defect in baseline code.

## Property and size records

The README's `Properties, witnesses and planted faults` table lists every one of the 22 property/witness pairs and all 24 model faults.
Its `Smallest sizes` table records each case and its shortest grid trace.
Two places, two claims, two launch generations, burst up to two and nine events suffice.
The fourth share and callback-after-Leave reentrancy require nine events and set the CI horizon.
Deep keeps every property and extends the event horizon to twenty-four.

## Limits and integration work

No Java/TLC, whole-package test, race build, Python port or state enumeration was run.
No API gap was called a failing behavioral trace or a pass.
The baseline supplies no way to install a capacity hold or deliver a capacity report, so p8 must extend the permanent replay once those APIs exist.
The model's minute boundary is explicitly inclusive; report count jumps carry the report's last-refusal timestamp for each newly observed refusal.
Other scope gaps and their owners are recorded in the README and `interfaces.md`.

`authoring-checks.md` records the earlier failures and their fixes, including the common-command correction, real refill scenario and specification prose.
`statuses.log` retains those earlier attempts as well as the final statuses; the final command logs above are the last successful batch.
`SHA256SUMS` hashes the evidence files, and `changed-inputs.sha256` hashes all 35 delivered paths.
