# m-claim evidence at 5dd96109

This directory is evidence for the m-claim model part, not part of its Go package.
The permanent replay test is committed by p11, after the daemon changes it needs.
Nothing here was committed, pushed or published by the worker that made it.

## Layout

| Path | Contents |
| --- | --- |
| `claim_model_replay_test.go` | The draft `TestClaimModelAgreesWithTheCode` for `packages/daemon/internal/supervise` at 5dd96109. |
| `replay.qnt` | Fourteen fixed sequences of the model's events: the original nine, an intermediate-failed-launch note case and four paced refresh cases. |
| `interfaces.md` | Reused source, event-to-rig mapping and exact missing interfaces, including private API phase-retry methods. |
| `replay-baseline.sh` | Rebuilds the historical archive and runs the draft by name, writing into `v4/` or the optional output directory. |
| `repair/` | Version 2's validation, named tests, simulator, deployment-size sample and replay. |
| `repair/baseline-overlay.tar.gz` | The archived tree version 2's replay ran in, with its overlay. |
| `v3/` | Version 3's hand traces; its final batch was not run. |
| `v4/` | Current check script, hand-trace/disposition evidence and short Quint development outputs. Final batch/replay not run by the worker. |
| `v1/` | The runs and overlay of version 1 (working copy `35f95ed3`), which the second reading found defects in. |
| `parent-spec-checks.json` | The parent's spec-check listing; not written here. |

## Version-2 replay

The tree is `git archive 5dd96109c02aa298ac93eeeeada36be58cadc953`, with `tools/go.mod`, `tools/go.sum`, `tools/go.work`, `tools/models/`, `tests/models/`, `packages/envoy/modelreplay/`, `.github/ci-tools.yaml` and `packages/daemon/internal/supervise/claimmodel/` copied from the workspace, and the two draft files beside them.
No runtime Go source is replaced.

```sh
bash replay-baseline.sh /legion/workspaces/cybermonklabs/legion/infra-6266
```

The run recorded in `repair/baseline-replay.log` was made in `/legion/scratch/tmp/claim-at-5dd96109.fMlWmM` with the same overlay:

```sh
GOMEMLIMIT=2GiB GOGC=35 GOMAXPROCS=1 GOFLAGS=-p=1 go -C packages/daemon test -count=1 -v -run '^TestClaimModelAgreesWithTheCode$' ./internal/supervise
```

```text
--- FAIL: TestClaimModelAgreesWithTheCode (70.95s)
    --- PASS: TestClaimModelAgreesWithTheCode/reopen (10.57s)
    --- FAIL: TestClaimModelAgreesWithTheCode/infra (7.68s)
    --- FAIL: TestClaimModelAgreesWithTheCode/permanent (7.55s)
    --- FAIL: TestClaimModelAgreesWithTheCode/like_exits (7.48s)
    --- PASS: TestClaimModelAgreesWithTheCode/agent_charge (7.50s)
    --- FAIL: TestClaimModelAgreesWithTheCode/memory_load (7.43s)
    --- FAIL: TestClaimModelAgreesWithTheCode/oom_note (7.48s)
    --- PASS: TestClaimModelAgreesWithTheCode/connected_deadline (7.58s)
    --- FAIL: TestClaimModelAgreesWithTheCode/unconnected_deadline (7.34s)
```

The first difference of each failing case:

```text
infra: state 2 (step): input infra-launch: launch failures Go=1 model=0
permanent: state 2 (step): input permanent-start: generation Go=3 model=1; launch failures Go=3 model=0
like_exits: state 14 (step): input pulse: recorded session Go="model-session-2" model=""; runtime start Go=Resume model=Spawn
memory_load: state 11 (step): input pulse: recorded session Go="model-session-2" model=""; runtime start Go=Resume model=Spawn
oom_note: state 15 (step): input turn: OOM note Go lacks the death's pod uid pod-1; the model's note names pod 1, generation 1
unconnected_deadline: state 2 (step): input deadline: launch failures Go=1 model=0
```

R2 in p1b owns `infra`, `permanent` and `unconnected_deadline`; R7 with INFRA-3651 R3/R5 in p11 owns the two session cases; INFRA-4576 R1/R2 in p6 owns the note.
The model README's "Findings at 5dd96109" names each fixing test.
No difference outside a named requirement was found.

The first run of this adapter stopped before any trace: its replay module defined a list whose name the protocol already uses (`reopened`), and Quint refused it.
That run is `repair/baseline-adapter-name-clash.log`; it is an adapter error and no finding.

## Version-2 model runs

| File | Command | Result |
| --- | --- | --- |
| `repair/validate.log` | `go -C tools run ./models/cmd/models validate` | `manifest: valid (3 models)` |
| `repair/scripted-tests.log` | `go -C tools run ./models/cmd/models run m-claim --depth ci --property aRegisterIsRetried --stage typecheck --stage test --jobs 1` | Typecheck passed; the 17 named tests passed. |
| `repair/sim.log`, `repair/sim.jsonl`, `repair/sim-summary.md` | `go -C tools run ./models/cmd/models run m-claim --depth sim --seed 0x626601 --samples 1000 --steps 64 --jobs 1 --report repair/sim.jsonl --summary repair/sim-summary.md` | `All selected checks passed.`: 33 holds, 43 witnesses, 51 faults caught; 480.1 s wall time. |
| `repair/sim-holds-10000x128.log` | `quint run sim.qnt --main claim_sim --backend rust --seed 0x626601 --max-samples 10000 --max-steps 128 --invariant <the 33 holds>` | `[ok] No violation found`. |

The parent's five `quint test` modules (`/legion/scratch/tmp/m-claim-parent-smoke.1hil4U`, six tests) were run unchanged against a copy of this `protocol.qnt`, each with `--seed 0x626601 --max-samples 1`, and each passed; `repair/parent-red-tests.log` holds the run.
`repair/workspace-files.sha256` holds the hash of each changed workspace file these runs read.
The exhaustive stages (TLC) were not run in the pod.

## Version-4 status

The model declares 44 holds, 84 witnesses, 91 model mutations and 54 named runs.
The final batch is `v4/run-checks.sh`; it preserves all twenty immutable parent tests, regenerates reads before validation and retains each command's output.
It adds an exact spec-selector/manifest comparison, formats the external Go draft and runs the fourteen-case baseline replay by name.
The named Go replay uses `-trimpath -count=1`, the archive's own `GOWORK`, and no added build tags; no `-c` fill is prepared.
The worker ran no Go compile or final batch.
The `deep` depth's simulation and exhaustive search now share `deep.qnt`/`claim_deep`, so witnesses and faults the simulator finds need no separate TLC search.
The batch then runs `sim.qnt`/`claim_sim` at 64 generations and 128 events as a separate, supplemental sample over every hold the manifest names, after the runner's simulation and the twenty immutable tests.

Short Quint development outputs are in `v4/development-*.log`.
The first four selected runs failed before execution at the Rust evaluator's JSON recursion limit.
After splitting the two long event dispatchers, four deferred-end/timer/intake/note tests passed, then nine other branch tests passed.
Three task/capacity tests, the corrected-minima test and the held-deadline-priority test passed too.
These are development traces, not the full model/fault sweep or the twenty immutable external tests.
`v4/hand-traces.md` records their exact commands and the source reading for each accepted finding.

## Two named-run corrections after the parent batch

The parent reported validation/typecheck and all twenty immutable external tests passing, followed by 52 passing and two failing named runs.
That red output is preserved as `v4/scripted-tests-before-two-run-repair.log`; it was not rerun merely to confirm the report.
The relaunch-sentence test drops only the incidental strict elapsed-clock inequality, retaining the expected process/cause and exact sent/recorded-time equality.
The R6 test now checks both dead shim and dead launching waits before the pulse that consumes each wake, then checks the single fresh launch.
No transition, scenario row, property, fault or external test was weakened or changed.
The focused selection of those two runs passed, `2 passing (727ms)`, in `v4/focused-two-run-repair.log`.
Simulation, Go replay and a rerun of the complete named-test stage remain unrun after this repair.
