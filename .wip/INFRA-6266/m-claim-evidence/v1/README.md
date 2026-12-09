# m-claim evidence at 5dd96109

This directory is evidence, not part of the model pull request's Go package.
The permanent replay is committed by p11, after the required daemon changes.
No commit, bookmark move, push, GitHub write or Dispatch write was made by this worker.

## Inputs and adapter

- Archived baseline: `5dd96109c02aa298ac93eeeeada36be58cadc953`.
- Prepared checkout: `/legion/scratch/tmp/claim-at-5dd96109.fMlWmM`.
- `claim_model_replay_test.go`: the real supervise test, copied only into that archive.
- `replay.qnt`: deterministic ITF inputs that invoke the shared `protocol.qnt` transitions; it is overlaid beside that model, not committed to the model PR.
- `interfaces.md`: source-backed missing-interface inventory and reused symbols/tests.
- `trace-cache/`: actual generated ITF traces retained by the public modelreplay cache.
- `baseline-overlay.tar.gz`: the baseline checkout with the pipeline/model overlays and draft test, without a Git repository or Go caches.
- `replay-baseline.sh`: reconstructs the checkout from the parent's workspace and runs the draft by name; it deliberately returns the failing Go status.

The test drives `NewMachine`/`Handle` through the existing real supervise rig.
All observed budgets, sessions, start methods and prompt bodies come from that rig.
The adapter owns no actual-side budget, project-run or recovery counters.
It uses public `modelreplay.Quint` and `modelreplay.Replay`; it has no second runner or ITF reader.
Quint-qualified state names are resolved uniquely, and ambiguity is an adapter error.

## Observed behavioral differences

The final named baseline replay compiled, generated seven traces of 19 states each, and failed in five cases.
All five differences correspond to approved later requirements; no new unassigned daemon defect was observed.

| Case | First mismatching state and input | Actual output | Owner |
| --- | --- | --- | --- |
| infra | 1, `refused-spawn` | `launch failures Go=1 model=0` | R2, p1b. |
| permanent | 1, `permanent-spawn` | `generation Go=3 model=1; launch failures Go=3 model=0` | R2, p1b. |
| like_exits | 8, `exit-relaunch` | `recorded session Go="model-session-2" model=""; runtime start Go=Resume model=Spawn` | R7(b), INFRA-3651 R3, p11. |
| memory_load | 7, `memory-relaunch` | `recorded session Go="model-session-2" model=""; runtime start Go=Resume model=Spawn` | R7(c), INFRA-3651 R5, p11. |
| oom_note | 11, `turn` | `OOM note Go lacks death pod uid pod-1; model note identifies pod, generation and death time` | INFRA-4576 R1/R2, p6. |

The `reopen` and `agent_charge` cases passed as controls.
Missing future interfaces were logged as gaps and were not counted as behavioral failures or passing comparisons.
Their exact available fields and missing operations are in `interfaces.md`.
The initial adapter run failed at state zero because it assumed an unqualified state name; that output is retained in `baseline-adapter-initial.log` and is not a daemon defect finding.

## Commands and retained output

All Go commands used `GOMEMLIMIT=2GiB GOGC=35 GOMAXPROCS=1 GOFLAGS=-p=1`.
The pinned tools were installed once with:

```sh
MODELS_TOOLS_DIR=/legion/scratch/tmp/legion-models-tools go -C tools run ./models/cmd/models tools
```

It printed:

```text
QUINT=/legion/scratch/tmp/legion-models-tools/quint-0.35.0/quint
QUINT_VERSION=0.35.0
QUINT_HOME=/legion/scratch/tmp/legion-models-tools/quint-home
QUINT_EVALUATOR_VERSION=0.8.0
```

Final manifest check (`validate.log`):

```sh
go -C tools run ./models/cmd/models validate
```

```text
manifest: valid (3 models)
```

Named Quint scripted tests (`scripted-tests.log`):

```sh
MODELS_TOOLS_DIR=/legion/scratch/tmp/legion-models-tools go -C tools run ./models/cmd/models run m-claim --depth ci --property aRegisterIsRetried --stage typecheck --stage test --jobs 1
```

```text
PASS m-claim typecheck: Quint checked types and effects [backend=quint 0.35.0; bounds=main=ci.qnt; seed=none; completed=yes; time=13.5s]
PASS m-claim typecheck: Quint checked types and effects [backend=quint 0.35.0; bounds=main=sim.qnt; seed=none; completed=yes; time=11.7s]
PASS m-claim test: Quint tests passed [backend=quint 0.35.0 / rust-evaluator 0.8.0; bounds=file=packages/daemon/internal/supervise/claimmodel/ci.qnt samples=1000; seed=0x626601; completed=yes; time=13.8s]
```

Simulator (`sim.log`, `sim.jsonl`, `sim-summary.md`):

```sh
MODELS_TOOLS_DIR=/legion/scratch/tmp/legion-models-tools go -C tools run ./models/cmd/models run m-claim --depth sim --seed 0x626601 --samples 1000 --steps 64 --jobs 1 --report /legion/scratch/tmp/b3-models.dl3Gje/m-claim-evidence/sim.jsonl --summary /legion/scratch/tmp/b3-models.dl3Gje/m-claim-evidence/sim-summary.md
```

```text
All selected checks passed.
```

The run checked all 28 holds, reached all 32 witnesses and caught all 29 selected Quint faults.
Its reported wall time was 279.4 seconds against the sim limit of five minutes.
The step bound was not raised.
ci/deep exhaustive, Java/TLC and the separate code fault were NOTRUN.
The complete ci job's exhaustive completion and five-minute wall budget remain unmeasured, not passed.

The read list was generated with:

```sh
go -C tools run ./models/cmd/models reads | tee tests/models/reads.txt
```

The command succeeded and printed the 16 globs now in that file.

Final baseline Go command, run from the archived checkout (`baseline-replay.log`):

```sh
PATH=/legion/scratch/tmp/legion-models-tools/quint-0.35.0:$PATH QUINT_HOME=/legion/scratch/tmp/legion-models-tools/quint-home LEGION_TEST_MODEL_TRACE_CACHE=/legion/scratch/tmp/b3-models.dl3Gje/m-claim-evidence/trace-cache GOCACHE=/legion/scratch/tmp/m-claim-go-build GOMODCACHE=/legion/scratch/tmp/m-claim-go-mod GOPROXY=file:///legion/go/mod/cache/download,https://proxy.golang.org GOMEMLIMIT=2GiB GOGC=35 GOMAXPROCS=1 GOFLAGS=-p=1 go -C packages/daemon test -count=1 -v -run '^TestClaimModelAgreesWithTheCode$' ./internal/supervise
```

```text
--- FAIL: TestClaimModelAgreesWithTheCode (31.01s)
    --- PASS: TestClaimModelAgreesWithTheCode/reopen (6.16s)
    --- FAIL: TestClaimModelAgreesWithTheCode/infra (4.13s)
    --- FAIL: TestClaimModelAgreesWithTheCode/permanent (4.03s)
    --- FAIL: TestClaimModelAgreesWithTheCode/like_exits (4.11s)
    --- PASS: TestClaimModelAgreesWithTheCode/agent_charge (4.04s)
    --- FAIL: TestClaimModelAgreesWithTheCode/memory_load (4.10s)
    --- FAIL: TestClaimModelAgreesWithTheCode/oom_note (4.13s)
FAIL
FAIL	github.com/sjawhar/legion/daemon/internal/supervise	31.022s
FAIL
```

That exit status is the intended red baseline, not a compiler failure.
The full log includes every first mismatching state and input.
The parent owns evidence-branch publication and its commit id.

## Earlier development checks and departures

Before the final checks above, manifest validation caught missing local instance declarations, then the unsupported `depths.sim.simulate` field.
The exact diagnostic lines were:

```text
manifest: models[2] (m-claim).properties[0].name: no such definition in the main module
manifest: models[2] (m-claim).depths.sim.simulate: unknown field
```

The unfiltered typecheck/test command was:

```sh
go -C tools run ./models/cmd/models run m-claim --depth ci --stage typecheck --stage test --jobs 1
```

It found reserved `enabled`/`next` names.
Subsequent runs of the filtered scripted-test command above found the action-local value's scope, then list indexing through `get` rather than `nth`.
These were model-authoring errors, corrected before the passing typecheck and full simulator runs.
The diagnostic lines were:

```text
[QNT101] Built-in name 'enabled' is redefined in module 'claim_protocol'
[QNT101] Built-in name 'next' is redefined in module 'claim_protocol'
[QNT404] Name 'after' not found
[QNT000] Couldn't unify fun and list
```

Pinned tools, baseline checkout, replay cache, archives and the baseline Go build/module caches are all under `$TMPDIR`.
Earlier model-runner Go commands inherited the launcher's `/legion/go/build` and `/legion/go/mod` caches rather than overriding them under `$TMPDIR`; this is a departure from the assignment's cache-location instruction.
No file in home or `/tmp` was deliberately created, and no database, whole-package test, race build, Java installation or exhaustive checker was run.
The reporter dependency is the parent's frozen #7284 stack; this worker added only its model check nodes with `test.job: formal-models` and ran no pre-stack CI-shape check.

Authorship: OpenAI GPT-6.1 family after initial source reads under Anthropic models.
No independent second-reader review was performed by this worker.
The inline reuse/quality/efficiency review applied no behavior-changing simplification; the shared transition module and public replay adapter were retained.
